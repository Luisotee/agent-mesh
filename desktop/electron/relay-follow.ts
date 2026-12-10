import type { BridgeEvent, BridgeRequest } from '../shared/api.js'
import type { Hosts, StoredHost } from './hosts.js'

/**
 * A paired host that moved its relay says so in `Hello` (docs/relay.md, "Moving the relay"): this follows it, so the
 * app keeps its pairing instead of asking for a new link. It asks each host that has a relay route, now and every ten
 * minutes, over the route the app already has (the old relay stays registered with the host during a move), and keeps
 * the address the host names together with the caller's own relay client token for the new relay, in one stored write.
 * An empty token (a host older than per-move tokens) keeps the stored one and never clears it. The pin and the device
 * token are unchanged, and the relay never sees the token (MESH2), so a wrong address costs reach, not secrecy.
 */
export type Send = (host: StoredHost | undefined, req: BridgeRequest, emit: (e: BridgeEvent) => void) => () => void

const HELLO: BridgeRequest = {
  method: 'POST',
  path: '/agentmesh.v1.MeshService/Hello',
  headers: { 'content-type': 'application/json' },
  body: new TextEncoder().encode('{}'),
}

const HOST_PORT = /^(\[[0-9a-f:.]+\]|[A-Za-z0-9.-]+):(\d{1,5})$/i

/** The relay `host:port` a `Hello` answer names, with the caller's own relay client token for it (empty when the host names none). Undefined when it names none or something unusable. */
export function relayOf(body: string): { host: string; port: number; token: string } | undefined {
  let tcp: unknown
  let token: unknown
  try {
    const parsed = JSON.parse(body) as { relayTcp?: unknown; relayClientToken?: unknown }
    tcp = parsed.relayTcp
    token = parsed.relayClientToken
  } catch {
    return undefined
  }
  if (typeof tcp !== 'string') return undefined
  const m = HOST_PORT.exec(tcp.trim())
  const port = m ? Number(m[2]) : 0
  if (!m || port < 1 || port > 65535) return undefined
  const t = typeof token === 'string' && token !== '' && !/\s/.test(token) ? token : ''
  return { host: m[1]!.replace(/^\[(.*)\]$/, '$1'), port, token: t }
}

function hello(send: Send, host: StoredHost, timeoutMs = 20_000): Promise<string | undefined> {
  return new Promise((resolve) => {
    let status = 0
    const chunks: Uint8Array[] = []
    let abort = () => {}
    const timer = setTimeout(() => {
      abort()
      resolve(undefined)
    }, timeoutMs)
    timer.unref?.()
    const finish = (v: string | undefined) => {
      clearTimeout(timer)
      resolve(v)
    }
    abort = send(host, HELLO, (e) => {
      if (e.type === 'head') status = e.status
      else if (e.type === 'data') chunks.push(e.chunk)
      else if (e.type === 'end') finish(status === 200 ? Buffer.concat(chunks).toString('utf8') : undefined)
      else if (e.type === 'error') finish(undefined)
    })
  })
}

/** Asks every paired host with a relay route where its relay is now, and follows a host that moved it. */
export async function followRelays(hosts: Hosts, send: Send): Promise<void> {
  for (const h of hosts.all()) {
    if (h.kind !== 'paired' || !h.route.relay) continue
    const body = await hello(send, h)
    const now = body === undefined ? undefined : relayOf(body)
    const have = h.route.relay
    if (!now) continue
    if (now.host === have.host && now.port === have.port && (now.token === '' || now.token === have.token)) continue
    // The host may have been removed or changed while it was asked.
    if (hosts.get(h.id) !== h) continue
    await hosts.setRelay(h.id, now)
  }
}
