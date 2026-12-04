import { createHmac, randomBytes } from 'node:crypto'
import { readFile, writeFile } from 'node:fs/promises'
import http from 'node:http'
import { connectWith } from './bridge.js'
import type { Redeemed } from './hosts.js'
import { Dialer, RouteError, type PairingLink } from './route.js'

/**
 * Redeems a pairing link's one-time token: `PairingService/RedeemPairing`, as Connect's JSON, over the link's
 * route (pinned TLS, through the relay when the direct address can't be reached). The call has no bearer token:
 * the one-time token is the credential, and it is spent by the first call that reaches the host; the redeem id
 * (`redeemId`) lets a retry of this link from this app, whose reply was lost, get a fresh device token instead of
 * "already used". Main's own call, not the renderer's: the bridge forwards only `MeshService` actions.
 */
export async function redeemPairing(link: PairingLink, deviceName: string, redeemKeyFile?: string): Promise<Redeemed> {
  let rid = ''
  if (redeemKeyFile) {
    try {
      rid = redeemId(await redeemKey(redeemKeyFile), link.token)
    } catch {
      // No key: the link is spent by the first call that reaches the host, as before.
    }
  }
  const body = Buffer.from(JSON.stringify({ token: link.token, deviceName, redeemId: rid }))
  const dialer = new Dialer(link.route)
  const res = await new Promise<{ status: number; text: string }>((resolve, reject) => {
    const req = http.request({
      method: 'POST',
      path: '/agentmesh.v1.PairingService/RedeemPairing',
      headers: { host: 'meshd', 'content-type': 'application/json', 'content-length': String(body.byteLength) },
      createConnection: connectWith(dialer),
    })
    req.on('response', (r) => {
      const chunks: Buffer[] = []
      r.on('data', (c: Buffer) => chunks.push(c))
      r.on('end', () => resolve({ status: r.statusCode ?? 0, text: Buffer.concat(chunks).toString('utf8') }))
      r.on('error', reject)
    })
    req.on('error', reject)
    req.setTimeout(30_000, () => req.destroy(new RouteError('unreachable', 'the host did not answer')))
    req.end(body)
  }).catch((e: unknown) => {
    throw new Error(`couldn't reach the host to pair: ${e instanceof Error ? e.message : String(e)}`)
  })

  let json: Record<string, unknown> = {}
  try {
    json = JSON.parse(res.text) as Record<string, unknown>
  } catch {
    // Not JSON: the status says what happened.
  }
  if (res.status !== 200) {
    const why = typeof json.message === 'string' && json.message ? json.message : `the host answered ${res.status}`
    throw new Error(`the host refused the pairing: ${why}`)
  }
  const str = (k: string) => (typeof json[k] === 'string' ? (json[k] as string) : '')
  const token = str('deviceToken')
  if (!token || !str('deviceId')) throw new Error('the host answered without a device token')
  return { deviceId: str('deviceId'), deviceName: str('deviceName'), token, hostId: str('hostId'), hostName: str('hostName'), fingerprint: str('certFingerprint') }
}

/**
 * This app's key for redeem ids: 32 random bytes in a 0600 file of its own, made once. Never logged or sent: only the
 * HMAC of a token under it is.
 */
export async function redeemKey(file: string): Promise<Buffer> {
  try {
    const key = await readFile(file)
    if (key.byteLength === 32) return key
    throw new Error(`${file} is ${key.byteLength} bytes, not 32`)
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code !== 'ENOENT') throw e
  }
  const key = randomBytes(32)
  try {
    await writeFile(file, key, { mode: 0o600, flag: 'wx' })
    return key
  } catch (e) {
    // Another pairing made it first: use that one.
    if ((e as NodeJS.ErrnoException).code !== 'EEXIST') throw e
    const got = await readFile(file)
    if (got.byteLength !== 32) throw new Error(`${file} is ${got.byteLength} bytes, not 32`)
    return got
  }
}

/**
 * The redeem id sent with a pairing link: hex(HMAC-SHA256(key, "agentmesh-redeem-v1\0" + token)), as the daemon and
 * the Android app compute it. The same on every try of one link from this app; nobody holding the link alone can
 * make it.
 */
export function redeemId(key: Buffer, token: string): string {
  return createHmac('sha256', key).update('agentmesh-redeem-v1\0' + token).digest('hex')
}
