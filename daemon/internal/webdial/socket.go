package webdial

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // G505: RFC 6455 fixes SHA-1 for Sec-WebSocket-Accept; it proves nothing secret
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// A terminal's WebSocket (/v1/term/{agent}, /v1/shell/{id}) goes through its own relay stream over pinned TLS with
// HTTP/1.1, as a native client's does. A browser's own WebSocket can't run inside our TLS, and x/net/websocket always
// sends an Origin, which meshd refuses from anywhere but its own page (auth.BrowserPolicy), so this is the small part
// of RFC 6455 a client needs: masked frames out; text, binary, continuation, ping, pong and close in.

// Socket is an open terminal WebSocket.
type Socket struct {
	conn    net.Conn
	r       *bufio.Reader
	writeMu sync.Mutex
	closed  sync.Once
}

const maxSocketMessage = 16 << 20

// OpenSocket opens the WebSocket at path (a ticket path from OpenTerminal or OpenShell) on the host.
func OpenSocket(ctx context.Context, h Host, path string) (*Socket, error) {
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\r\n ") {
		return nil, fmt.Errorf("bad socket path %q", path)
	}
	conn, err := Dial(ctx, h, "http/1.1")
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = conn.Close()
		}
	}()
	var k [16]byte
	_, _ = rand.Read(k[:])
	key := base64.StdEncoding.EncodeToString(k[:])
	if dl, has := ctx.Deadline(); has {
		_ = conn.SetDeadline(dl)
	}
	req := "GET " + path + " HTTP/1.1\r\nHost: meshd\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return nil, fmt.Errorf("terminal upgrade: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("terminal upgrade: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) //nolint:gosec // G401: RFC 6455's accept hash
	if resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		return nil, errors.New("terminal upgrade: bad Sec-WebSocket-Accept")
	}
	_ = conn.SetDeadline(time.Time{})
	ok = true
	return &Socket{conn: conn, r: br}, nil
}

func (s *Socket) writeFrame(op byte, payload []byte) error {
	var hdr [14]byte
	hdr[0] = 0x80 | op
	n := 2
	switch l := len(payload); {
	case l < 126:
		hdr[1] = 0x80 | byte(l)
	case l <= 0xFFFF:
		hdr[1] = 0x80 | 126
		binary.BigEndian.PutUint16(hdr[2:], uint16(l))
		n = 4
	default:
		hdr[1] = 0x80 | 127
		binary.BigEndian.PutUint64(hdr[2:], uint64(l))
		n = 10
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	copy(hdr[n:], mask[:])
	n += 4
	buf := make([]byte, n+len(payload))
	copy(buf, hdr[:n])
	for i, b := range payload {
		buf[n+i] = b ^ mask[i&3]
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.conn.Write(buf)
	return err
}

// Send writes one binary message.
func (s *Socket) Send(b []byte) error { return s.writeFrame(0x2, b) }

// Close closes the socket (a close frame first, as a polite client does).
func (s *Socket) Close() {
	s.closed.Do(func() {
		_ = s.writeFrame(0x8, []byte{0x03, 0xE8})
		_ = s.conn.Close()
	})
}

// CloseError is the peer's close frame.
type CloseError struct {
	Code   int
	Reason string
}

func (e *CloseError) Error() string { return fmt.Sprintf("closed: %d %s", e.Code, e.Reason) }

// Read returns the next text or binary message; a close from the peer is a *CloseError.
func (s *Socket) Read() ([]byte, error) {
	var msg []byte
	for {
		var h [2]byte
		if _, err := io.ReadFull(s.r, h[:]); err != nil {
			return nil, err
		}
		fin, op := h[0]&0x80 != 0, h[0]&0x0F
		if h[1]&0x80 != 0 {
			return nil, errors.New("websocket: a masked frame from the server")
		}
		l := uint64(h[1] & 0x7F)
		switch l {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(s.r, b[:]); err != nil {
				return nil, err
			}
			l = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(s.r, b[:]); err != nil {
				return nil, err
			}
			l = binary.BigEndian.Uint64(b[:])
		}
		if l > maxSocketMessage || uint64(len(msg))+l > maxSocketMessage {
			return nil, errors.New("websocket: message too large")
		}
		payload := make([]byte, l)
		if _, err := io.ReadFull(s.r, payload); err != nil {
			return nil, err
		}
		switch op {
		case 0x0, 0x1, 0x2:
			msg = append(msg, payload...)
			if fin {
				if msg == nil {
					msg = []byte{}
				}
				return msg, nil
			}
		case 0x8:
			ce := &CloseError{Code: 1005}
			if len(payload) >= 2 {
				ce.Code = int(binary.BigEndian.Uint16(payload))
				ce.Reason = string(payload[2:])
			}
			s.closed.Do(func() {
				_ = s.writeFrame(0x8, payload[:min(len(payload), 2)])
				_ = s.conn.Close()
			})
			return nil, ce
		case 0x9:
			if err := s.writeFrame(0xA, payload); err != nil {
				return nil, err
			}
		case 0xA:
		default:
			return nil, fmt.Errorf("websocket: unknown opcode %d", op)
		}
	}
}
