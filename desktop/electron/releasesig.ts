/**
 * Checks a downloaded update against the release's own root of trust before it may be installed (docs/releases.md,
 * "What is signed"): the minisign signature over SHA256SUMS, verified with the public key the app ships
 * (`release/minisign.pub`, copied in by electron-builder's extraResources), and the downloaded file's SHA-256 in that
 * list under the name of this version's installer. The sha512 in `latest.yml` that electron-updater checks sits in the
 * same GitHub release as the file, so it proves nothing about who made it; this does.
 */
import { createHash, createPublicKey, verify, type KeyObject } from 'node:crypto'
import { createReadStream, readFileSync } from 'node:fs'
import { blake2b } from '@noble/hashes/blake2.js'

/** Where the release files are, by tag (`v<version>`): electron-builder.json's github publish target. */
export const RELEASES_URL = 'https://github.com/Luisotee/agent-mesh/releases/download'

/** The most a signature or checksum file may be: both are a few KB. */
const MAX_META_BYTES = 1 << 20

/** The installer an update of this platform downloads, as `scripts/release.sh` names it in SHA256SUMS. */
export function artifactName(platform: string, version: string): string | undefined {
  if (platform === 'win32') return `agent-mesh-Setup-${version}.exe`
  if (platform === 'linux') return `agent-mesh-${version}.AppImage`
  return undefined
}

export interface MinisignKey {
  keyId: Buffer
  key: KeyObject
}

/** Ed25519's SPKI DER prefix: the 32-byte public key follows it. */
const ED25519_SPKI_PREFIX = Buffer.from('302a300506032b6570032100', 'hex')

/** Parses a minisign public key file (`untrusted comment: …` then base64 of `Ed` + key id + key). */
export function parseMinisignKey(text: string): MinisignKey {
  const line = text.split(/\r?\n/).map((l) => l.trim()).find((l) => l !== '' && !l.startsWith('untrusted comment:'))
  const raw = Buffer.from(line ?? '', 'base64')
  if (raw.length !== 42 || raw.subarray(0, 2).toString('latin1') !== 'Ed') throw new Error('not a minisign public key')
  const key = createPublicKey({ key: Buffer.concat([ED25519_SPKI_PREFIX, raw.subarray(10)]), format: 'der', type: 'spki' })
  return { keyId: raw.subarray(2, 10), key }
}

/**
 * Verifies a minisign signature file over data with key, or throws: the key id, the signature (over the BLAKE2b-512
 * of data for the prehashed `ED`, over data itself for the legacy `Ed`), and the global signature over the signature
 * and its trusted comment.
 */
export function verifyMinisign(data: Uint8Array, sigText: string, key: MinisignKey): void {
  const lines = sigText.split(/\r?\n/)
  const sig = Buffer.from(lines[1]?.trim() ?? '', 'base64')
  const trusted = lines[2] ?? ''
  const global = Buffer.from(lines[3]?.trim() ?? '', 'base64')
  if (sig.length !== 74 || global.length !== 64 || !trusted.startsWith('trusted comment: ')) throw new Error('malformed minisign signature')
  const alg = sig.subarray(0, 2).toString('latin1')
  if (!sig.subarray(2, 10).equals(key.keyId)) throw new Error('signed by another key')
  let msg: Uint8Array
  if (alg === 'ED') msg = blake2b(data, { dkLen: 64 })
  else if (alg === 'Ed') msg = data
  else throw new Error(`unknown minisign algorithm ${JSON.stringify(alg)}`)
  const sig64 = sig.subarray(10)
  if (!verify(null, msg, key.key, sig64)) throw new Error('the signature does not verify')
  const comment = Buffer.from(trusted.slice('trusted comment: '.length), 'utf8')
  if (!verify(null, Buffer.concat([sig64, comment]), key.key, global)) throw new Error('the trusted comment does not verify')
}

/** The SHA-256 a `sha256sum` listing gives name, lowercased, or undefined. */
export function sumFor(sums: string, name: string): string | undefined {
  for (const line of sums.split(/\r?\n/)) {
    const m = /^([0-9a-fA-F]{64}) [ *](.+)$/.exec(line.trim())
    if (m && m[2] === name) return m[1]!.toLowerCase()
  }
  return undefined
}

/** Whether the file at path has this SHA-256 (hex): read whole, synchronously (the app's quit handler can't wait). */
export function sha256FileIs(path: string, sha256: string): boolean {
  try {
    return createHash('sha256').update(readFileSync(path)).digest('hex') === sha256
  } catch {
    return false
  }
}

export function sha256File(path: string): Promise<string> {
  return new Promise((resolve, reject) => {
    const h = createHash('sha256')
    createReadStream(path)
      .on('data', (chunk) => h.update(chunk))
      .on('error', reject)
      .on('end', () => resolve(h.digest('hex')))
  })
}

/**
 * Throws unless files (what electron-updater downloaded: one installer) is this version's installer as the release's
 * signed SHA256SUMS lists it. fetchBytes reads a URL (redirects followed); pubkey is the minisign public key file's text.
 * The name carries the version, so an older release's signed list can't vouch for a file offered as a newer one.
 */
export async function verifyRelease(o: {
  version: string
  files: readonly string[]
  platform: string
  pubkey: string
  fetchBytes: (url: string, maxBytes: number) => Promise<Uint8Array>
}): Promise<string> {
  if (!/^\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$/.test(o.version)) throw new Error(`unexpected version ${JSON.stringify(o.version)}`)
  const name = artifactName(o.platform, o.version)
  if (!name) throw new Error(`no signed installer for ${o.platform}`)
  if (o.files.length !== 1) throw new Error(`expected one downloaded file, got ${o.files.length}`)
  const key = parseMinisignKey(o.pubkey)
  const base = `${RELEASES_URL}/v${o.version}`
  const [sums, sig] = await Promise.all([
    o.fetchBytes(`${base}/SHA256SUMS`, MAX_META_BYTES),
    o.fetchBytes(`${base}/SHA256SUMS.minisig`, MAX_META_BYTES),
  ])
  verifyMinisign(sums, Buffer.from(sig).toString('utf8'), key)
  const want = sumFor(Buffer.from(sums).toString('utf8'), name)
  if (!want) throw new Error(`SHA256SUMS of v${o.version} does not list ${name}`)
  const got = await sha256File(o.files[0]!)
  if (got !== want) throw new Error(`the downloaded ${name} is not the signed one`)
  return got
}

/** Reads url (redirects followed) into memory, refusing a body over maxBytes. f is Electron's `net.fetch` in the app. */
export async function fetchLimited(url: string, maxBytes: number, f: (url: string, init: RequestInit) => Promise<Response> = fetch): Promise<Uint8Array> {
  const res = await f(url, { redirect: 'follow' })
  if (!res.ok) throw new Error(`${url}: HTTP ${res.status}`)
  const body = res.body
  if (!body) throw new Error(`${url}: empty response`)
  const parts: Uint8Array[] = []
  let size = 0
  const reader = body.getReader()
  for (;;) {
    const { done, value } = await reader.read()
    if (done) break
    size += value.byteLength
    if (size > maxBytes) {
      await reader.cancel()
      throw new Error(`${url}: larger than ${maxBytes} bytes`)
    }
    parts.push(value)
  }
  return Buffer.concat(parts)
}
