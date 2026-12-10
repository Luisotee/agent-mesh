/**
 * Installing the daemon from the app, on a Linux or macOS machine that has none: it downloads the newest published
 * release's archive for this OS and CPU, checks the archive against the release's minisign signature (releasesig.ts,
 * the same root of trust as the self-update), unpacks it and runs its install.sh. Nothing here takes text from the
 * page: the only choices are this machine's OS and CPU. Windows gets its daemon from the app installer, so it is not
 * offered here.
 */
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import os from 'node:os'
import path from 'node:path'
import { RELEASES_API, newestRelease } from './macupdate.js'
import { RELEASES_URL, parseMinisignKey, sha256File, sumFor, verifyMinisign } from './releasesig.js'

/** The most a release archive may be: today's are tens of MB. */
const MAX_ARCHIVE = 256 << 20

/** What a program said, stderr included: install.sh and tar write their reasons there. */
const said = (r: { stdout: Buffer; stderr?: Buffer }) => `${r.stdout.toString('utf8')}${r.stderr?.toString('utf8') ?? ''}`.trim()

export interface InstallDeps {
  platform: NodeJS.Platform
  arch: string
  /** The minisign public key the app ships (electron-builder.json extraResources: `release/minisign.pub`). */
  pubkey: () => Promise<string>
  fetchBytes: (url: string, maxBytes: number) => Promise<Uint8Array>
  fetchJson: (url: string) => Promise<unknown>
  run: (file: string, args: string[], timeoutMs?: number) => Promise<{ code: number; stdout: Buffer; stderr?: Buffer }>
  log: (message: string) => void
  tempDir?: string
}

/** The release asset's OS and CPU part (`linux_amd64`), or none for a platform no archive is built for. */
export function releaseTarget(platform: NodeJS.Platform, arch: string): string | undefined {
  if (platform !== 'linux' && platform !== 'darwin') return undefined
  const cpu = arch === 'x64' ? 'amd64' : arch === 'arm64' ? 'arm64' : ''
  return cpu ? `${platform}_${cpu}` : undefined
}

/** Throws unless SHA256SUMS is authentic, and returns the archive's checksum; pubkey is the minisign key's text. */
async function signedSumOf(o: { d: InstallDeps; base: string; name: string }): Promise<string> {
  const [sumsBytes, sig] = await Promise.all([
    o.d.fetchBytes(`${o.base}/SHA256SUMS`, 1 << 20),
    o.d.fetchBytes(`${o.base}/SHA256SUMS.minisig`, 1 << 20),
  ])
  verifyMinisign(sumsBytes, Buffer.from(sig).toString('utf8'), parseMinisignKey(await o.d.pubkey()))
  const want = sumFor(Buffer.from(sumsBytes).toString('utf8'), o.name)
  if (!want) throw new Error(`SHA256SUMS does not list ${o.name}`)
  return want
}

/** Downloads, verifies and installs the newest release's daemon, then returns (the scan runs the service). */
export async function installDaemon(d: InstallDeps): Promise<void> {
  const target = releaseTarget(d.platform, d.arch)
  if (!target) throw new Error(`there is no agent-mesh daemon release for ${d.platform}/${d.arch}`)
  const latest = newestRelease(await d.fetchJson(RELEASES_API))
  if (!latest) throw new Error('GitHub lists no agent-mesh release to install')
  // The archive names carry the tag as published (`agent-mesh_v0.2.0_linux_amd64.tar.gz`), not the bare version.
  const name = `agent-mesh_${latest.tag}_${target}.tar.gz`
  const base = `${RELEASES_URL}/${latest.tag}`
  const want = await signedSumOf({ d, base, name })
  const stage = await mkdtemp(path.join(d.tempDir ?? os.tmpdir(), 'agent-mesh-install-'))
  try {
    const archive = path.join(stage, name)
    await writeFile(archive, await d.fetchBytes(`${base}/${name}`, MAX_ARCHIVE))
    if ((await sha256File(archive)) !== want) throw new Error(`the downloaded ${name} is not the signed one`)
    const untar = await d.run('tar', ['-xzf', archive, '-C', stage], 120_000)
    if (untar.code !== 0) throw new Error(`the release archive could not be unpacked: ${said(untar) || `exit ${untar.code}`}`)
    const tree = path.join(stage, name.replace(/\.tar\.gz$/, ''))
    // Newer archives know --versioned (releases/<name> + current); an older one takes the installer as it shipped.
    const script = path.join(tree, 'install.sh')
    const args = [script]
    if ((await readFile(script, 'utf8')).includes('--versioned')) args.push('--versioned')
    const installed = await d.run('bash', args, 120_000)
    if (installed.code !== 0) throw new Error(`install.sh failed: ${said(installed) || `exit ${installed.code}`}`)
    d.log(`installed agent-mesh ${latest.version}`)
  } finally {
    await rm(stage, { recursive: true, force: true })
  }
}
