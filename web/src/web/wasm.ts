import type { BridgeEvent, BridgeRequest, SocketEvent, SocketHandle } from '../../shared/api'
// The build puts both files here (scripts/build-hosted.sh: the Go build of daemon/cmd/mesh-web and Go's own
// wasm_exec.js); Vite gives them content-hashed names under /assets/, which the service worker keeps.
import execUrl from './wasm/wasm_exec.js?url'
import wasmUrl from './wasm/mesh-web.wasm?url'

/**
 * The hosted web client's way to a host: daemon/cmd/mesh-web, Go compiled to WebAssembly, which dials the relay, runs
 * TLS pinned to the host's certificate inside the relay's WebSocket and HTTP/2 inside that (docs/relay.md, "Browser
 * clients"). The relay splices bytes it can't read. Loaded once, on first use.
 */
export interface MeshWasm {
  newCode(): string
  browserURI(code: string, relay: string): string
  readDrop(relay: string, code: string, wait: number): Promise<string>
  redeem(link: string, deviceName: string): Promise<string>
  request(host: string, req: BridgeRequest, onEvent: (e: BridgeEvent) => void): () => void
  openSocket(host: string, path: string, onEvent: (e: SocketEvent) => void): SocketHandle
  forget(host: string): void
}

declare global {
  // Set by wasm_exec.js and by mesh-web itself.
  var Go: new () => { importObject: WebAssembly.Imports; run(i: WebAssembly.Instance): Promise<void> }
  var agentMeshWasm: MeshWasm | undefined
  var agentMeshWasmReady: (() => void) | undefined
}

let loading: Promise<MeshWasm> | undefined

function script(src: string): Promise<void> {
  return new Promise((resolve, reject) => {
    const s = document.createElement('script')
    s.src = src
    s.onload = () => resolve()
    s.onerror = () => reject(new Error('could not load the relay client (wasm_exec.js)'))
    document.head.append(s)
  })
}

/** The WebAssembly client, loaded on first use. */
export function meshWasm(): Promise<MeshWasm> {
  loading ??= (async () => {
    if (!globalThis.Go) await script(execUrl)
    const ready = new Promise<void>((r) => (globalThis.agentMeshWasmReady = r))
    const go = new globalThis.Go()
    const res = await fetch(wasmUrl)
    if (!res.ok) throw new Error(`could not load the relay client (${res.status})`)
    // instantiateStreaming needs the server to say application/wasm; a host that doesn't still gets the bytes.
    const { instance } = await WebAssembly.instantiate(await res.arrayBuffer(), go.importObject)
    void go.run(instance)
    await ready
    if (!globalThis.agentMeshWasm) throw new Error('the relay client did not start')
    return globalThis.agentMeshWasm
  })()
  loading.catch(() => (loading = undefined))
  return loading
}
