//go:build js && wasm

// Command mesh-web is the hosted web client's way to a host, compiled to WebAssembly (GOOS=js GOARCH=wasm,
// web/scripts/build-hosted.sh): it runs internal/webdial in the page, so a browser reaches a host through its
// relay over TLS pinned end to end, which the relay can't read (docs/relay.md, "Browser clients"). It sets
// globalThis.agentMeshWasm (web/src/web/wasm.ts types it) and then waits forever.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"syscall/js"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/pairing"
	"github.com/Luisotee/agent-mesh/daemon/internal/webdial"
)

func main() {
	api := map[string]any{
		"newCode":    js.FuncOf(newCode),
		"browserURI": js.FuncOf(browserURI),
		"readDrop":   js.FuncOf(readDrop),
		"redeem":     js.FuncOf(redeem),
		"request":    js.FuncOf(request),
		"openSocket": js.FuncOf(openSocket),
		"forget":     js.FuncOf(forget),
	}
	js.Global().Set("agentMeshWasm", js.ValueOf(api))
	if ready := js.Global().Get("agentMeshWasmReady"); ready.Type() == js.TypeFunction {
		ready.Invoke()
	}
	select {}
}

// promise runs fn off the JS thread (a blocking call there would hold the event loop the network needs) and settles
// a Promise with its result: a JSON string, or an Error carrying `code` ("refused" for a failure retrying won't fix).
func promise(fn func() (any, error)) js.Value {
	// The executor runs inside the Promise constructor, once: its handle is released as soon as New returns.
	exec := js.FuncOf(func(_ js.Value, args []js.Value) any {
		resolve, reject := args[0], args[1]
		go func() {
			v, err := fn()
			if err != nil {
				reject.Invoke(jsError(err))
				return
			}
			resolve.Invoke(v)
		}()
		return nil
	})
	defer exec.Release()
	return js.Global().Get("Promise").New(exec)
}

func errCode(err error) string {
	if errors.Is(err, webdial.ErrRefused) {
		return "refused"
	}
	return "unreachable"
}

func jsError(err error) js.Value {
	e := js.Global().Get("Error").New(err.Error())
	e.Set("code", errCode(err))
	return e
}

func hostOf(v js.Value) (webdial.Host, error) {
	var h webdial.Host
	if v.Type() != js.TypeString {
		return h, errors.New("a host is passed as its JSON")
	}
	err := json.Unmarshal([]byte(v.String()), &h)
	return h, err
}

func bytesOf(v js.Value) []byte {
	if v.IsUndefined() || v.IsNull() {
		return nil
	}
	b := make([]byte, v.Get("length").Int())
	js.CopyBytesToGo(b, v)
	return b
}

func toJS(b []byte) js.Value {
	a := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(a, b)
	return a
}

// newCode() → "XXXX-XXXX-XXXX-XXXX": a fresh sign-in code this browser shows.
func newCode(js.Value, []js.Value) any { return pairing.FormatCode(pairing.NewCode()) }

// browserURI(code, relayURL) → the agentmesh://browser link a phone scans.
func browserURI(_ js.Value, a []js.Value) any {
	code, err := pairing.NormalizeCode(a[0].String())
	if err != nil {
		return ""
	}
	return pairing.EncodeBrowserURI(code, a[1].String())
}

// readDrop(relayURL, code, waitSeconds) → Promise<string>: the pairing link, or "" when none came in the wait.
func readDrop(_ js.Value, a []js.Value) any {
	relayURL, code, wait := a[0].String(), a[1].String(), a[2].Int()
	return promise(func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(wait+15)*time.Second)
		defer cancel()
		return webdial.ReadDrop(ctx, relayURL, code, wait)
	})
}

// redeem(link, deviceName) → Promise<string>: the JSON of the signed-in host (webdial.Redeemed).
func redeem(_ js.Value, a []js.Value) any {
	link, name := a[0].String(), a[1].String()
	return promise(func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		r, err := webdial.Redeem(ctx, link, name)
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(r)
		return string(b), err
	})
}

// forget(hostJSON): drop the host's connection (signed out).
func forget(_ js.Value, a []js.Value) any {
	if h, err := hostOf(a[0]); err == nil {
		// Off the event loop: closing the WebSocket waits for its close event, which a callback holding the loop never
		// gets (the whole client then exits with "all goroutines are asleep").
		go webdial.Forget(h)
	}
	return nil
}

// request(hostJSON, {method, path, headers, body}, onEvent) → cancel(): one call to the host, the events of web/shared/api.ts
// (`head`, `data`, `end`, or `error` with a code). The device token goes in its Authorization header.
func request(_ js.Value, a []js.Value) any {
	onEvent := a[2]
	emit := func(ev map[string]any) { onEvent.Invoke(js.ValueOf(ev)) }
	ctx, cancel := context.WithCancel(context.Background())
	// Released when the call ends: a later call of it throws in JS, which web/wasm.ts catches (nothing left to cancel).
	cancelFn := js.FuncOf(func(js.Value, []js.Value) any { cancel(); return nil })
	h, err := hostOf(a[0])
	req := a[1]
	method, path := req.Get("method").String(), req.Get("path").String()
	headers := map[string]string{}
	if hv := req.Get("headers"); hv.Truthy() {
		keys := js.Global().Get("Object").Call("keys", hv)
		for i := 0; i < keys.Length(); i++ {
			k := keys.Index(i).String()
			headers[k] = hv.Get(k).String()
		}
	}
	body := bytesOf(req.Get("body"))
	go func() {
		defer cancelFn.Release()
		defer cancel()
		if err != nil {
			emit(map[string]any{"type": "error", "code": "failed", "message": err.Error()})
			return
		}
		if !strings.HasPrefix(path, "/") {
			emit(map[string]any{"type": "error", "code": "failed", "message": "a request path starts with /"})
			return
		}
		r, err := http.NewRequestWithContext(ctx, method, webdial.BaseURL+path, bytes.NewReader(body))
		if err != nil {
			emit(map[string]any{"type": "error", "code": "failed", "message": err.Error()})
			return
		}
		for k, v := range headers {
			if strings.EqualFold(k, "authorization") || strings.EqualFold(k, "host") {
				continue
			}
			r.Header.Set(k, v)
		}
		if h.DeviceToken == "" {
			emit(map[string]any{"type": "error", "code": "no-token", "message": "this browser is not signed in to the host"})
			return
		}
		r.Header.Set("Authorization", "Bearer "+h.DeviceToken)
		resp, err := webdial.Client(h).Do(r)
		if err != nil {
			if ctx.Err() == nil {
				emit(map[string]any{"type": "error", "code": errCode(err), "message": err.Error()})
			}
			return
		}
		defer resp.Body.Close()
		hdr := map[string]any{}
		for k, v := range resp.Header {
			hdr[strings.ToLower(k)] = strings.Join(v, ", ")
		}
		emit(map[string]any{"type": "head", "status": resp.StatusCode, "headers": hdr})
		buf := make([]byte, 32<<10)
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				emit(map[string]any{"type": "data", "chunk": toJS(buf[:n])})
			}
			if rerr == io.EOF {
				emit(map[string]any{"type": "end"})
				return
			}
			if rerr != nil {
				if ctx.Err() == nil {
					emit(map[string]any{"type": "error", "code": "unreachable", "message": rerr.Error()})
				}
				return
			}
		}
	}()
	return cancelFn
}

// openSocket(hostJSON, path, onEvent) → {send(Uint8Array), close()}: a terminal's WebSocket, the events
// (`open`, `message`, `close`, `error`).
func openSocket(_ js.Value, a []js.Value) any {
	onEvent := a[2]
	emit := func(ev map[string]any) { onEvent.Invoke(js.ValueOf(ev)) }
	path := a[1].String()
	h, herr := hostOf(a[0])
	ctx, cancel := context.WithCancel(context.Background())
	sockCh := make(chan *webdial.Socket, 1)
	out := make(chan []byte, 256)
	var sock *webdial.Socket
	closed := false
	var sendFn, closeFn js.Func
	// Started once sendFn and closeFn exist: its end releases them.
	run := func() {
		// The socket's end, however it came (closed here, by the host, or the stream broke): the writer and the pinned
		// connection go, and so do the handles JS holds (a later call throws in JS, which web/wasm.ts catches).
		defer func() {
			cancel()
			sendFn.Release()
			closeFn.Release()
		}()
		if herr != nil {
			emit(map[string]any{"type": "error", "code": "failed", "message": herr.Error()})
			return
		}
		dctx, dcancel := context.WithTimeout(ctx, 30*time.Second)
		s, err := webdial.OpenSocket(dctx, h, path)
		dcancel()
		if err != nil {
			if ctx.Err() == nil {
				emit(map[string]any{"type": "error", "code": errCode(err), "message": err.Error()})
			}
			return
		}
		if ctx.Err() != nil {
			s.Close()
			return
		}
		defer s.Close()
		sockCh <- s
		// One writer, in order: a terminal's input must reach it in the order it was typed.
		go func() {
			for {
				select {
				case data := <-out:
					if err := s.Send(data); err != nil {
						return
					}
				case <-ctx.Done():
					return
				}
			}
		}()
		emit(map[string]any{"type": "open"})
		for {
			m, err := s.Read()
			if err != nil {
				var ce *webdial.CloseError
				if errors.As(err, &ce) {
					emit(map[string]any{"type": "close", "code": ce.Code, "reason": ce.Reason})
				} else if ctx.Err() == nil {
					emit(map[string]any{"type": "close", "code": 1006, "reason": err.Error()})
				}
				return
			}
			emit(map[string]any{"type": "message", "data": toJS(m)})
		}
	}
	current := func() *webdial.Socket {
		if sock == nil {
			select {
			case sock = <-sockCh:
			default:
			}
		}
		return sock
	}
	sendFn = js.FuncOf(func(_ js.Value, b []js.Value) any {
		if s := current(); s != nil && !closed {
			select {
			case out <- bytesOf(b[0]):
			default: // a terminal that stopped reading: drop rather than hold the page
			}
		}
		return nil
	})
	closeFn = js.FuncOf(func(js.Value, []js.Value) any {
		closed = true
		cancel()
		if s := current(); s != nil {
			go s.Close()
		}
		return nil
	})
	go run()
	return js.ValueOf(map[string]any{"send": sendFn, "close": closeFn})
}
