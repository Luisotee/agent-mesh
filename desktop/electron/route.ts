import { createHash, createHmac } from 'node:crypto'
import http from 'node:http'
import net from 'node:net'
import type { Duplex } from 'node:stream'
import tls from 'node:tls'
import type { BridgeErrorCode } from '../shared/api.js'

/**
 * How main reaches a paired host (docs/relay.md): straight over TLS, or through the relay's raw TCP listener, and
 * either way end to end over TLS that is pinned to the host's certificate, the one fingerprint in the pairing link.
 * The relay sees only bytes it can't read. A pin that doesn't match is a hard failure: no fallback, no prompt.
 */

/** Where a host listens, and the certificate that proves it is the host. */
export interface Route {
  hostId: string
  /** `sha256:<64 lower hex>` of the host's leaf certificate. */
  fingerprint: string
  direct?: { host: string; port: number }
  relay?: { host: string; port: number; token: string }
}

const plain = (v: unknown): v is string => typeof v === 'string' && v !== '' && !HAS_SPACE.test(v)
const portOk = (v: unknown): v is number => typeof v === 'number' && Number.isInteger(v) && v >= 1 && v <= 65535

/** Whether `v` (read back from the saved host list) is a route this build can dial: every field there and of its type. */
export function isRoute(v: unknown): v is Route {
  if (typeof v !== 'object' || v === null) return false
  const r = v as Record<string, unknown>
  if (!plain(r.hostId) || typeof r.fingerprint !== 'string' || !/^sha256:[0-9a-f]{64}$/.test(r.fingerprint)) return false
  const d = r.direct
  if (d !== undefined && !(typeof d === 'object' && d !== null && plain((d as Record<string, unknown>).host) && portOk((d as Record<string, unknown>).port))) return false
  const l = r.relay
  if (l !== undefined) {
    if (typeof l !== 'object' || l === null) return false
    const x = l as Record<string, unknown>
    if (!plain(x.host) || !portOk(x.port) || !plain(x.token)) return false
  }
  return d !== undefined || l !== undefined
}

/** What a pairing link says (`agentmesh://pair?...`, docs/relay.md). */
export interface PairingLink {
  route: Route
  /** The one-time `amp_` token. */
  token: string
  hostName: string
  deviceName: string
}

/** A failure to reach a host that says why, in the bridge's terms. */
export class RouteError extends Error {
  constructor(
    readonly code: BridgeErrorCode,
    message: string,
  ) {
    super(message)
  }
}

const FINGERPRINT = /^(?:sha256:)?([0-9a-f]{64})$/i
const HAS_SPACE = /\s/
const HOST_PORT = /^(\[[0-9a-f:.]+\]|[A-Za-z0-9.-]+):(\d{1,5})$/i

function hostPort(s: string, what: string): { host: string; port: number } {
  const m = HOST_PORT.exec(s.trim())
  const port = m ? Number(m[2]) : 0
  if (!m || port < 1 || port > 65535) throw new Error(`the pairing link's ${what} isn't host:port`)
  return { host: m[1]!.replace(/^\[(.*)\]$/, '$1'), port }
}

/** Reads and checks a pairing link. The link is text from the user, so every part is checked here. */
export function parsePairingLink(text: string): PairingLink {
  let u: URL
  try {
    u = new URL(text.trim())
  } catch {
    throw new Error("that isn't a pairing link (it starts with agentmesh://pair)")
  }
  if (u.protocol !== 'agentmesh:' || u.hostname !== 'pair') throw new Error("that isn't a pairing link (it starts with agentmesh://pair)")
  const q = u.searchParams
  if (q.get('v') !== '1') throw new Error(`this app doesn't know pairing links of version ${q.get('v') ?? '?'}`)
  const hostId = q.get('h') ?? ''
  const token = q.get('t') ?? ''
  const fp = FINGERPRINT.exec(q.get('fp') ?? '')
  if (!hostId || !token) throw new Error('the pairing link is missing its host or its token')
  // The host id and the relay token are written into the relay's one-line preamble: a space or a line break would corrupt it.
  if (HAS_SPACE.test(hostId)) throw new Error("the pairing link's host id has a space or a line break in it")
  if (!fp) throw new Error("the pairing link's certificate fingerprint isn't sha256:<64 hex digits>")
  const route: Route = { hostId, fingerprint: `sha256:${fp[1]!.toLowerCase()}` }
  const d = q.get('d')
  if (d) {
    let du: URL
    try {
      du = new URL(d)
    } catch {
      throw new Error("the pairing link's direct address isn't a URL")
    }
    if (du.protocol !== 'https:') throw new Error('the pairing link\'s direct address must be https')
    route.direct = { host: du.hostname.replace(/^\[(.*)\]$/, '$1'), port: du.port ? Number(du.port) : 443 }
  }
  const rtcp = q.get('rtcp')
  const rt = q.get('rt')
  if (rtcp && rt) {
    if (HAS_SPACE.test(rt)) throw new Error("the pairing link's relay token has a space or a line break in it")
    route.relay = { ...hostPort(rtcp, 'relay address'), token: rt }
  }
  if (!route.direct && !route.relay) throw new Error('the pairing link has no way to reach the host (no direct address and no relay)')
  return { route, token, hostName: q.get('hn') ?? '', deviceName: q.get('n') ?? '' }
}

/** The pin of a certificate: `sha256:` and the lower-case hex of its SHA-256 over the DER bytes. */
export function fingerprintOf(cert: Buffer): string {
  return `sha256:${createHash('sha256').update(cert).digest('hex')}`
}

const DIRECT_TIMEOUT_MS = 4_000
const RELAY_TIMEOUT_MS = 15_000

function fail(e: NodeJS.ErrnoException, what: string): RouteError {
  const unreachable = ['ECONNREFUSED', 'ECONNRESET', 'ETIMEDOUT', 'EHOSTUNREACH', 'ENETUNREACH', 'ENOTFOUND', 'EAI_AGAIN']
  return new RouteError(e.code && unreachable.includes(e.code) ? 'unreachable' : 'failed', `${what}: ${e.message}`)
}

/**
 * TLS over `socket` (or a new connection to host:port) that must present the pinned certificate. The host's
 * certificate is self-signed, so the usual chain check is off and the pin is the whole check; the socket is handed
 * on only once it has matched.
 */
function pinned(pin: string, to: { host?: string; port?: number; socket?: net.Socket }, timeoutMs: number): Promise<tls.TLSSocket> {
  return new Promise((resolve, reject) => {
    const opts: tls.ConnectionOptions = { rejectUnauthorized: false, ALPNProtocols: ['http/1.1'], minVersion: 'TLSv1.2' }
    if (to.socket) opts.socket = to.socket
    else {
      opts.host = to.host
      opts.port = to.port
      // A name is the SNI; an address has none.
      if (to.host && !net.isIP(to.host)) opts.servername = to.host
    }
    const s = tls.connect(opts)
    const timer = setTimeout(() => s.destroy(new RouteError('unreachable', 'timed out connecting to the host')), timeoutMs)
    s.once('secureConnect', () => {
      clearTimeout(timer)
      const cert = s.getPeerCertificate()
      if (!cert?.raw || fingerprintOf(cert.raw) !== pin) {
        s.destroy()
        reject(new RouteError('refused', "the host's certificate isn't the one it was paired with: not connecting"))
        return
      }
      s.setNoDelay(true)
      resolve(s)
    })
    s.once('error', (e: Error) => {
      clearTimeout(timer)
      reject(e instanceof RouteError ? e : fail(e, 'TLS to the host'))
    })
  })
}

/**
 * The relay's MESH2 preamble (docs/relay.md): `MESH2 <host>\n`, the relay's `CHAL <nonce>\n`, our `AUTH <mac>\n` (an
 * HMAC over the nonce keyed by the SHA-256 of the relay token, so the token itself never crosses the wire), then
 * `OK\n`, after which the socket is the host's. There is no fallback to the old MESH1 line, which sends the token in
 * the clear.
 */
export function relayMac(token: string, hostId: string, nonce: Buffer): string {
  const key = createHash('sha256').update(token).digest()
  return createHmac('sha256', key).update(`agentmesh-relay-v2\0${hostId}\0`).update(nonce).digest('base64url')
}

function throughRelay(route: Route): Promise<net.Socket> {
  const r = route.relay!
  return new Promise((resolve, reject) => {
    const raw = net.connect({ host: r.host, port: r.port })
    raw.setNoDelay(true)
    const timer = setTimeout(() => raw.destroy(new RouteError('unreachable', 'the relay did not answer in time')), RELAY_TIMEOUT_MS)
    let buf = Buffer.alloc(0)
    let sentAuth = false
    const done = (err?: Error) => {
      clearTimeout(timer)
      raw.off('data', onData)
      raw.off('error', onError)
      if (err) {
        raw.destroy()
        reject(err)
      }
    }
    const onError = (e: Error) => done(e instanceof RouteError ? e : fail(e, 'the relay'))
    const refuse = (line: string) => {
      const [, code = '', ...msg] = /^ERR\s/.test(line) ? line.split(' ') : ['', '']
      const text = msg.join(' ') || line
      if (code === 'bad_request' && /expected MESH1/.test(text)) {
        done(new RouteError('failed', 'the relay is older than this app (it does not speak MESH2): update mesh-relay'))
        return
      }
      done(new RouteError(code === 'offline' || code === 'timeout' || code === 'unavailable' || code === 'busy' ? 'unreachable' : code === 'auth' ? 'refused' : 'failed', `the relay says: ${text}`))
    }
    const onData = (chunk: Buffer) => {
      buf = Buffer.concat([buf, chunk])
      const nl = buf.indexOf(0x0a)
      if (nl < 0) {
        if (buf.length > 512) done(new RouteError('failed', 'the relay answered with something that is not a line'))
        return
      }
      const line = buf.subarray(0, nl).toString('latin1').trim()
      const rest = buf.subarray(nl + 1)
      if (!sentAuth) {
        // The relay's challenge, and nothing may follow it until our answer.
        const m = /^CHAL ([A-Za-z0-9_-]{22,86})$/.exec(line)
        if (!m || rest.length) {
          refuse(line)
          return
        }
        sentAuth = true
        buf = Buffer.alloc(0)
        raw.write(`AUTH ${relayMac(r.token, route.hostId, Buffer.from(m[1]!, 'base64url'))}\n`)
        return
      }
      if (line !== 'OK') {
        refuse(line)
        return
      }
      done()
      // Paused until the TLS layer takes it over; anything the relay sent behind its line belongs to that stream.
      raw.pause()
      if (rest.length) raw.unshift(rest)
      resolve(raw)
    }
    raw.once('connect', () => raw.write(`MESH2 ${route.hostId}\n`))
    raw.on('data', onData)
    raw.on('error', onError)
  })
}

/** Remembers, per host, that the direct address failed, so the next connections go to the relay for a while. */
const DIRECT_RETRY_MS = 60_000

/**
 * The connections of plain requests to one paired host, kept open between them: every action, list and refresh would
 * otherwise be a new TLS handshake, and over the relay a new dial-back (the relay queues only so many of those per host).
 * Streams (events, terminals) hold their own socket for as long as they run.
 */
class DialAgent extends http.Agent {
  constructor(private readonly dialer: Dialer) {
    // A socket idle for 15 s is closed, before a host's own idle timeout can close it under a request.
    super({ keepAlive: true, maxFreeSockets: 4, timeout: 15_000 })
  }

  override createConnection(_options: unknown, cb?: (err: Error | null, socket: Duplex) => void): Duplex | null | undefined {
    this.dialer.connect().then(
      (s) => cb?.(null, s),
      (e: unknown) => cb?.(e instanceof Error ? e : new Error(String(e)), undefined as never),
    )
    return undefined
  }
}

export class Dialer {
  private directFailedAt = 0
  /**
   * The direct attempt of the `connect` that is running, shared with the calls that overlap it: it settles to `null` when
   * direct worked and to its error when not. Cleared when that `connect` ends, so a later call tries direct again.
   */
  private directVerdict: Promise<unknown> | undefined
  /** For `http.request`: connections made by this dialer, reused. */
  readonly agent: http.Agent = new DialAgent(this)

  constructor(readonly route: Route) {}

  /**
   * A pinned TLS connection to the host: the direct address first, the relay when that can't be reached. Every call gets
   * its own socket, but calls that overlap share one direct attempt: while it runs they wait for its verdict rather than
   * each waiting out the direct timeout, and go straight to the relay once it failed.
   */
  async connect(now = Date.now()): Promise<tls.TLSSocket> {
    const { route } = this
    const tryDirect = !!route.direct && !(route.relay && now - this.directFailedAt < DIRECT_RETRY_MS)
    let direct: unknown
    let owner: ((verdict: unknown) => void) | undefined
    if (tryDirect) {
      if (this.directVerdict) direct = await this.directVerdict
      else this.directVerdict = new Promise((resolve) => (owner = resolve))
    }
    try {
      // The owner dials direct, and so does a call whose wait ended with direct up (each needs a socket of its own).
      if (tryDirect && (owner || direct === null)) {
        direct = undefined
        try {
          const s = await pinned(route.fingerprint, route.direct!, DIRECT_TIMEOUT_MS)
          owner?.(null)
          return s
        } catch (e) {
          direct = e
          owner?.(e)
        }
      }
      // A wrong certificate is the host not being who it was paired as: the relay can't fix that.
      if (direct instanceof RouteError && direct.code === 'refused') throw direct
      if (!route.relay) throw direct ?? new RouteError('failed', 'no route to the host')
      const raw = await throughRelay(route)
      try {
        const s = await pinned(route.fingerprint, { socket: raw }, RELAY_TIMEOUT_MS)
        // Skip direct for a while only now the relay has worked: a relay that is down too must not shut direct out.
        if (direct) this.directFailedAt = now
        return s
      } catch (e) {
        raw.destroy()
        throw e
      }
    } finally {
      // Held until the owner's whole connect ends, so calls that overlap its relay dial skip direct as well.
      if (owner) this.directVerdict = undefined
    }
  }
}

const dialers = new WeakMap<object, Dialer>()

/** The dialer of a stored host, kept with it so what it learned about its routes lasts. */
export function dialerFor(owner: object, route: Route): Dialer {
  let d = dialers.get(owner)
  if (!d) {
    d = new Dialer(route)
    dialers.set(owner, d)
  }
  return d
}
