import { execFile } from 'node:child_process'
import { existsSync, statSync } from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import type { HostInfo, LocalCandidate, LocalFix } from '../shared/api.js'
import { forward } from './bridge.js'
import { Hosts, toInfo, type StoredHost } from './hosts.js'
import { Dialer } from './route.js'

/**
 * Finding the daemon on this machine, for the first run. Nothing here takes a command from the renderer: it passes
 * an id (`native`, `wsl:<distro>`) and one of two fix names, and main runs fixed commands for them. On Windows the
 * daemon runs natively (the installer sets it up as the logon task `agent-mesh`, reached over loopback TCP), or in a
 * WSL distro: the app asks the distro (through `wsl.exe`) whether it runs and listens, and pairs with it the way any
 * other device does, with a one-time link that `mesh pair` made inside the distro, so the certificate pin comes over a
 * channel that is the user's own machine.
 */

export interface RunResult {
  code: number
  stdout: Buffer
  /** What the program wrote to stderr: a failing installer's reason is here, not on stdout. */
  stderr?: Buffer
}

export interface LocalDeps {
  platform: NodeJS.Platform
  home: string
  env: NodeJS.ProcessEnv
  /** Runs a program with no shell. `stdin` is written to it. Never rejects: a program that can't start is code -1. */
  run(file: string, args: string[], stdin?: string, timeoutMs?: number): Promise<RunResult>
  /** Whether a pinned TLS connection to host:port presents the certificate with this fingerprint. */
  reach(host: string, port: number, fingerprint: string): Promise<boolean>
  /** Whether a daemon answers `Hello` over a host's route. */
  hello(host: StoredHost): Promise<boolean>
  /** The `wsl.exe` to run (a test points it at a fake). */
  wslExe: string
  hostname: string
  /** The user's id, for launchd's `gui/<uid>` domain on macOS (default: the process's). */
  uid?: number
  /** Installs the daemon from a signed release, on a packaged Linux or macOS app (localinstall.ts). Absent: not offered. */
  install?: () => Promise<void>
}

export function realDeps(): LocalDeps {
  const platform = (process.env.AGENT_MESH_DESKTOP_PLATFORM as NodeJS.Platform | undefined) || process.platform
  return {
    platform,
    home: os.homedir(),
    env: process.env,
    wslExe: process.env.AGENT_MESH_DESKTOP_WSL_EXE || 'wsl.exe',
    hostname: os.hostname(),
    run: (file, args, stdin, timeoutMs = 30_000) =>
      new Promise((resolve) => {
        const child = execFile(file, args, { encoding: 'buffer', timeout: timeoutMs, maxBuffer: 4 << 20, windowsHide: true }, (err, stdout, stderr) => {
          const code = err ? (typeof (err as NodeJS.ErrnoException & { code?: unknown }).code === 'number' ? ((err as unknown as { code: number }).code) : -1) : 0
          resolve({ code, stdout: stdout ?? Buffer.alloc(0), stderr: stderr ?? Buffer.alloc(0) })
        })
        // A program that exits before it reads its script (or never starts) must not become an uncaught EPIPE.
        child.stdin?.on('error', () => {})
        if (stdin !== undefined) child.stdin?.end(stdin)
      }),
    async reach(host, port, fingerprint) {
      const d = new Dialer({ hostId: 'probe', fingerprint, direct: { host, port } })
      try {
        const s = await d.connect()
        s.destroy()
        return true
      } catch {
        return false
      }
    },
    hello: (host) =>
      new Promise((resolve) => {
        let status = 0
        const abort = forward(host, { method: 'POST', path: '/agentmesh.v1.MeshService/Hello', headers: { 'content-type': 'application/json' }, body: new TextEncoder().encode('{}') }, (e) => {
          if (e.type === 'head') status = e.status
          else if (e.type === 'end') resolve(status === 200)
          else if (e.type === 'error') resolve(false)
        })
        setTimeout(() => {
          abort()
          resolve(false)
        }, 5_000).unref()
      }),
  }
}

/** The LaunchAgent install.sh loads on macOS (daemon/packaging/launchd). */
const MAC_LABEL = 'dev.agentmesh.meshd'
const INSTALL_COMMANDS = ['git clone https://github.com/Luisotee/agent-mesh', 'cd agent-mesh && ./install.sh']
const LISTEN_ADDRESS = '127.0.0.1:9443'
const SENTINEL = '@@MESH '

/** What the probe script found, from its `@@MESH key=value` lines (the rest of a login shell's output is ignored). */
export function parseProbe(out: string): Record<string, string> {
  const found: Record<string, string> = {}
  for (const line of out.split(/\r?\n/)) {
    if (!line.startsWith(SENTINEL)) continue
    const rest = line.slice(SENTINEL.length)
    const i = rest.indexOf('=')
    if (i > 0) found[rest.slice(0, i)] = rest.slice(i + 1)
  }
  return found
}

/** `wsl.exe -l -q` prints UTF-16LE (a BOM, NULs and CRLFs) when run from Windows, plain text elsewhere. */
export function parseDistros(out: Buffer): string[] {
  const text = out.includes(0) ? out.toString('utf16le') : out.toString('utf8')
  return text
    .replace(/^﻿/, '')
    .split(/\r?\n/)
    .map((l) => l.replace(/\0/g, '').trim())
    .filter((l) => l && !/^docker-desktop/i.test(l))
}

/** The state dir a daemon started by the installed units (on Windows, the logon task) uses; `mesh` finds it the same way. */
export function defaultStateDir(env: NodeJS.ProcessEnv, home: string, platform: NodeJS.Platform = process.platform): string {
  if (platform === 'win32') return path.win32.join(env.LOCALAPPDATA || path.win32.join(home, 'AppData', 'Local'), 'agent-mesh', 'state')
  return path.join(env.XDG_STATE_HOME || path.join(home, '.local', 'state'), 'agent-mesh-daemon')
}

/** The logon task `mesh service install` registers on Windows, which `start` runs. */
export const WINDOWS_TASK = 'agent-mesh'

// The probe runs in the distro as a login shell fed on stdin (no quoting through wsl.exe's command line). It prints
// only `@@MESH key=value` lines; a profile's own chatter is ignored.
const PROBE = `
PATH="$HOME/.local/bin:$HOME/.local/lib/agent-mesh/current/bin:$PATH"
state="\${XDG_STATE_HOME:-$HOME/.local/state}/agent-mesh-daemon"
if command -v mesh >/dev/null 2>&1; then echo "${SENTINEL}installed=1"; else echo "${SENTINEL}installed=0"; fi
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then echo "${SENTINEL}systemd=1"; else echo "${SENTINEL}systemd=0"; fi
if [ -f "$state/meshd.json" ]; then echo "${SENTINEL}info=$(tr -d '\\n' < "$state/meshd.json")"; fi
if h=$(mesh hello 2>/dev/null </dev/null); then echo "${SENTINEL}hello=$(printf '%s' "$h" | tr -d '\\n')"; fi
if [ -e "$HOME/.config/systemd/user/agent-mesh.service.d/listen.conf" ]; then echo "${SENTINEL}listenconf=1"; fi
`

const START = `
systemctl --user enable --now agent-mesh >/dev/null 2>&1 </dev/null && echo "${SENTINEL}ok=1" || echo "${SENTINEL}err=systemctl --user enable --now agent-mesh failed"
`

const ENABLE_LISTEN = `
d="$HOME/.config/systemd/user/agent-mesh.service.d"
f="$d/listen.conf"
if [ -e "$f" ]; then echo "${SENTINEL}err=$f exists already: edit it to set AGENT_MESH_LISTEN"; exit 0; fi
mkdir -p "$d" && printf '[Service]\\nEnvironment="AGENT_MESH_LISTEN=${LISTEN_ADDRESS}"\\n' > "$f" \\
  && systemctl --user daemon-reload </dev/null && systemctl --user restart agent-mesh </dev/null && echo "${SENTINEL}ok=1" \\
  || echo "${SENTINEL}err=could not write $f and restart agent-mesh"
`

const pairScript = (port: number) => `
PATH="$HOME/.local/bin:$HOME/.local/lib/agent-mesh/current/bin:$PATH"
e=$(mktemp)
if p=$(mesh pair --format json --name Desktop --ttl-seconds 120 --direct-url https://127.0.0.1:${port} 2>"$e" </dev/null); then echo "${SENTINEL}pair=$(printf '%s' "$p" | tr -d '\\n')"; else echo "${SENTINEL}err=mesh pair failed: $(tr -d '\\n' < "$e")"; fi
rm -f "$e"
`

interface Wsl {
  distro: string
  installed: boolean
  systemd: boolean
  info?: { listen?: string; cert_fingerprint?: string }
  capabilities?: string[]
  listenConf: boolean
}

function portOf(listen: string | undefined): number {
  const m = /:(\d{1,5})$/.exec(listen ?? '')
  const n = m ? Number(m[1]) : 0
  return n >= 1 && n <= 65535 ? n : 0
}

export class Local {
  private inflight?: Promise<LocalCandidate[]>

  constructor(
    private readonly hosts: Hosts,
    private readonly deps: LocalDeps = realDeps(),
    /** How long `fix` waits for the daemon to settle: this many scans, this far apart (a test shortens it). */
    private readonly settle = { tries: 12, everyMs: 1_000 },
  ) {}

  /** Whether a saved host is the daemon a scan looks at: the default state dir, or on Windows a loopback pairing (the distro's). */
  isHere(h: StoredHost): boolean {
    if (h.kind === 'state-dir') return path.resolve(h.path) === path.resolve(this.stateDir())
    if (h.kind === 'paired') return this.deps.platform === 'win32' && !!h.route.direct && /^(127\.0\.0\.1|localhost|::1)$/.test(h.route.direct.host.replace(/^\[|\]$/g, ''))
    return false
  }

  /** What the renderer is told of a host. */
  info(h: StoredHost): HostInfo {
    return { ...toInfo(h), here: this.isHere(h) }
  }

  /** Single-flight: a second call while one runs gets its answer (a strict-mode effect, a double click). */
  detect(): Promise<LocalCandidate[]> {
    this.inflight ??= this.scan().finally(() => (this.inflight = undefined))
    return this.inflight
  }

  private async scan(): Promise<LocalCandidate[]> {
    if (this.deps.platform !== 'win32') return this.scanNative()
    // Windows: the native daemon first; a WSL distro's only when it has agent-mesh, or when there is no native one.
    const [native, wsl] = await Promise.all([this.scanWindows(), this.scanWsl()])
    const withMesh = wsl.filter((c) => c.state !== 'not-installed')
    if (native.state !== 'not-installed') return [native, ...withMesh]
    // No native daemon: a distro that has agent-mesh is the answer on its own; with none, the not-installed
    // candidates are where each install goes, so they stay (scanWsl's "shown alone, it is where to install").
    return withMesh.length > 0 ? withMesh : [native, ...wsl]
  }

  // ── Linux and macOS: the state dir ──

  private stateDir(): string {
    return defaultStateDir(this.deps.env, this.deps.home, this.deps.platform)
  }

  /** Whether the installed service can be started from here: systemd's user unit on Linux, the LaunchAgent on macOS. */
  private canStartNative(): boolean {
    return this.deps.platform === 'linux' || this.deps.platform === 'darwin'
  }

  /** The service file install.sh writes: its presence, not the kept state dir, tells whether a daemon is installed. */
  private nativeUnitPath(): string {
    if (this.deps.platform === 'darwin') return path.join(this.deps.home, 'Library', 'LaunchAgents', `${MAC_LABEL}.plist`)
    const config = this.deps.env.XDG_CONFIG_HOME || path.join(this.deps.home, '.config')
    return path.join(config, 'systemd', 'user', 'agent-mesh.service')
  }

  private async scanNative(): Promise<LocalCandidate[]> {
    const dir = this.stateDir()
    const label = 'This computer'
    const unit = this.nativeUnitPath()
    const sock = path.join(dir, 'meshd.sock')
    let isSocket = false
    try {
      isSocket = statSync(sock).isSocket()
    } catch {
      // No socket: a daemon that never ran, or one that isn't running.
    }
    if (!isSocket) {
      const installed = existsSync(unit)
      const canStart = this.canStartNative() && installed
      const canInstall = !installed && !!this.deps.install
      return [
        {
          id: 'native',
          label,
          state: installed ? 'not-running' : 'not-installed',
          detail: installed
            ? `agent-mesh is installed but its daemon isn't running (no socket in ${dir}).`
            : `No agent-mesh daemon found (no service at ${unit}). Install it, then look again.`,
          fixes: canStart ? ['start'] : canInstall ? ['install'] : [],
          commands: installed ? undefined : INSTALL_COMMANDS,
        },
      ]
    }
    const host: StoredHost = { id: 'probe', name: label, kind: 'state-dir', path: dir }
    if (!(await this.deps.hello(host))) {
      return [{ id: 'native', label, state: 'not-running', detail: `A daemon left its socket in ${dir} but doesn't answer: it isn't running (or this app can't read its device token).`, fixes: this.canStartNative() ? ['start'] : [] }]
    }
    return [{ id: 'native', label, state: 'ready', detail: `A daemon is running here (${dir}).`, fixes: [] }]
  }

  // ── Windows: the native daemon (the logon task) ──

  private async scanWindows(): Promise<LocalCandidate> {
    const dir = this.stateDir()
    const label = 'This computer'
    const host: StoredHost = { id: 'probe', name: label, kind: 'state-dir', path: dir }
    if (existsSync(path.win32.join(dir, 'meshd.json')) && (await this.deps.hello(host))) {
      return { id: 'native', label, state: 'ready', detail: `A daemon is running here (${dir}).`, fixes: [] }
    }
    const task = await this.deps.run('schtasks', ['/Query', '/TN', WINDOWS_TASK], undefined, 15_000)
    if (task.code === 0) {
      return { id: 'native', label, state: 'not-running', detail: `agent-mesh is installed but its daemon isn't running (the logon task ${WINDOWS_TASK}).`, fixes: ['start'] }
    }
    return {
      id: 'native',
      label,
      state: 'not-installed',
      detail: 'No agent-mesh daemon is set up on this computer. Reinstall the app to set it up (its installer does), or connect to a daemon in WSL or on another machine.',
      fixes: [],
    }
  }

  // ── Windows: a daemon in a WSL distro ──

  private async distros(): Promise<{ names: string[]; wsl: boolean }> {
    const r = await this.deps.run(this.deps.wslExe, ['-l', '-q'], undefined, 15_000)
    // -1: wsl.exe couldn't run (no WSL). Another failure is WSL answering that it has no distro (its message is not a list).
    if (r.code === -1) return { names: [], wsl: false }
    if (r.code !== 0) return { names: [], wsl: true }
    return { names: parseDistros(r.stdout), wsl: true }
  }

  private async probe(distro: string): Promise<Wsl> {
    const r = await this.deps.run(this.deps.wslExe, ['-d', distro, '-e', 'sh', '-l', '-s'], PROBE, 30_000)
    const f = parseProbe(r.stdout.toString('utf8'))
    const w: Wsl = { distro, installed: f.installed === '1', systemd: f.systemd === '1', listenConf: f.listenconf === '1' }
    try {
      if (f.info) w.info = JSON.parse(f.info) as Wsl['info']
    } catch {
      // A meshd.json that isn't JSON: treat as absent.
    }
    try {
      if (f.hello) w.capabilities = ((JSON.parse(f.hello) as { capabilities?: unknown }).capabilities as string[] | undefined) ?? []
    } catch {
      // `mesh hello` printed something else: the daemon isn't answering properly.
    }
    return w
  }

  private async classify(w: Wsl): Promise<LocalCandidate> {
    const id = `wsl:${w.distro}`
    const label = `WSL: ${w.distro}`
    if (!w.installed) {
      return { id, label, state: 'not-installed', detail: `agent-mesh isn't installed in ${w.distro}. Run these inside it, then look again.`, fixes: [], commands: INSTALL_COMMANDS }
    }
    if (!w.capabilities) {
      return {
        id,
        label,
        state: 'not-running',
        detail: w.systemd ? `agent-mesh is installed in ${w.distro} but its daemon isn't running.` : `agent-mesh is installed in ${w.distro} but its daemon isn't running, and this distro has no systemd to start it: run meshd by hand.`,
        fixes: w.systemd ? ['start'] : [],
      }
    }
    const port = portOf(w.info?.listen)
    if (!w.capabilities.includes('tls') || port === 0) {
      return {
        id,
        label,
        state: 'no-listen',
        detail: `The daemon in ${w.distro} runs, but only for programs inside WSL: Windows can't reach it until it listens on a local address.`,
        fixes: w.systemd && !w.listenConf ? ['enable-listen'] : [],
        commands: w.systemd && !w.listenConf ? undefined : [`AGENT_MESH_LISTEN=${LISTEN_ADDRESS} (a drop-in of agent-mesh.service, then restart it)`],
      }
    }
    const fp = w.info?.cert_fingerprint ?? ''
    if (!(await this.deps.reach('127.0.0.1', port, fp))) {
      return {
        id,
        label,
        state: 'unreachable',
        detail: `The daemon in ${w.distro} listens on port ${port}, but Windows can't reach 127.0.0.1:${port} (or the certificate differs). Mirrored networking ("networkingMode=mirrored" in .wslconfig) makes WSL's local ports Windows' own.`,
        fixes: [],
      }
    }
    return { id, label, state: 'ready', detail: `The daemon in ${w.distro} is running and reachable at 127.0.0.1:${port}.`, fixes: [] }
  }

  private async scanWsl(): Promise<LocalCandidate[]> {
    const { names, wsl } = await this.distros()
    if (!wsl) {
      return [{ id: 'wsl', label: 'WSL', state: 'not-installed', detail: "Windows Subsystem for Linux isn't set up here, and the agent-mesh daemon runs in it. Install it (and a distro), or connect to a daemon on another machine.", fixes: [], commands: ['wsl --install'] }]
    }
    if (names.length === 0) {
      return [{ id: 'wsl', label: 'WSL', state: 'not-installed', detail: 'WSL has no Linux distro yet, and the agent-mesh daemon runs in one. Install one, then look again.', fixes: [], commands: ['wsl --install -d Ubuntu'] }]
    }
    const all = await Promise.all(names.map(async (n) => this.classify(await this.probe(n))))
    // A distro that has no agent-mesh is noise once another one has it; shown alone, it is where to install.
    const withMesh = all.filter((c) => c.state !== 'not-installed')
    return withMesh.length > 0 ? withMesh : all
  }

  // ── acting ──

  private async candidate(id: string): Promise<{ list: LocalCandidate[]; found: LocalCandidate | undefined }> {
    const list = await this.detect()
    return { list, found: list.find((c) => c.id === id) }
  }

  /** Connects to a candidate the scan found ready, and saves it as a host. */
  async connect(id: string): Promise<HostInfo> {
    if (this.hosts.fixed) throw new Error('the host list is fixed by the environment')
    const { found } = await this.candidate(id)
    if (!found) throw new Error('that daemon is no longer there: look again')
    if (found.state !== 'ready') throw new Error(found.detail)
    if (id === 'native') {
      return this.info(await this.hosts.add({ name: this.deps.hostname, kind: 'state-dir', path: this.stateDir() }))
    }
    const distro = id.slice('wsl:'.length)
    const w = await this.probe(distro)
    const port = portOf(w.info?.listen)
    if (!w.installed || port === 0) throw new Error(`the daemon in ${distro} isn't ready: look again`)
    const r = await this.deps.run(this.deps.wslExe, ['-d', distro, '-e', 'sh', '-l', '-s'], pairScript(port), 30_000)
    const f = parseProbe(r.stdout.toString('utf8'))
    if (!f.pair) throw new Error(f.err || `couldn't make a pairing link in ${distro}`)
    let link = ''
    try {
      link = (JSON.parse(f.pair) as { uri?: string }).uri ?? ''
    } catch {
      // Handled below.
    }
    if (!link) throw new Error(`${distro} answered, but not with a pairing link`)
    return this.info(await this.hosts.add({ name: '', kind: 'pair', link, deviceName: `Desktop (${this.deps.hostname})` }))
  }

  /** Runs one of the fixes on a candidate, waits for the daemon to settle, and scans again. */
  async fix(id: string, fix: LocalFix): Promise<LocalCandidate[]> {
    const { found } = await this.candidate(id)
    if (!found || !found.fixes.includes(fix)) throw new Error('that fix is not on offer: look again')
    if (fix === 'install') {
      if (!this.deps.install) throw new Error('this build cannot install the daemon')
      await this.deps.install()
    } else if (id === 'native' && this.deps.platform === 'win32') {
      const r = await this.deps.run('schtasks', ['/Run', '/TN', WINDOWS_TASK], undefined, 30_000)
      if (r.code !== 0) throw new Error(`schtasks /Run /TN ${WINDOWS_TASK} failed`)
    } else if (id === 'native') {
      // Only `start` is ever offered natively.
      if (this.deps.platform === 'darwin') {
        // The LaunchAgent install.sh wrote: start it (-k restarts a loaded one), or load it when it never was.
        const target = `gui/${this.deps.uid ?? process.getuid?.() ?? 501}`
        let r = await this.deps.run('launchctl', ['kickstart', '-k', `${target}/${MAC_LABEL}`], undefined, 30_000)
        if (r.code !== 0) {
          r = await this.deps.run('launchctl', ['bootstrap', target, path.join(this.deps.home, 'Library', 'LaunchAgents', `${MAC_LABEL}.plist`)], undefined, 30_000)
        }
        if (r.code !== 0) throw new Error(`launchctl could not start ${MAC_LABEL}`)
      } else {
        const r = await this.deps.run('systemctl', ['--user', 'enable', '--now', 'agent-mesh'], undefined, 30_000)
        if (r.code !== 0) throw new Error('systemctl --user enable --now agent-mesh failed')
      }
    } else {
      const script = fix === 'start' ? START : ENABLE_LISTEN
      const r = await this.deps.run(this.deps.wslExe, ['-d', id.slice('wsl:'.length), '-e', 'sh', '-l', '-s'], script, 60_000)
      const f = parseProbe(r.stdout.toString('utf8'))
      if (f.err || f.ok !== '1') throw new Error(f.err || 'the fix did not run')
    }
    // The daemon takes a moment to come up (and to bind its listen address).
    let list: LocalCandidate[] = []
    for (let i = 0; i < this.settle.tries; i++) {
      list = await this.detect()
      const now = list.find((c) => c.id === id)
      if (now && now.state !== 'not-running' && !(fix === 'enable-listen' && now.state === 'no-listen')) break
      await new Promise((res) => setTimeout(res, this.settle.everyMs))
    }
    // Still where it was: say so, rather than showing the same card as if nothing happened.
    const now = list.find((c) => c.id === id)
    if (now && fix === 'start' && now.state === 'not-running') {
      throw new Error(id === 'native' && this.deps.platform === 'win32' ? `Started it, but the daemon still isn't answering. Look at its log: ${path.win32.join(this.stateDir(), 'meshd.log')}` : "Started it, but the daemon still isn't answering. Look at its log: journalctl --user -u agent-mesh")
    }
    if (now && fix === 'enable-listen' && now.state === 'no-listen') throw new Error("Restarted it, but the daemon isn't listening yet. Is port 9443 in use? Look at its log: journalctl --user -u agent-mesh")
    if (now && fix === 'install' && now.state === 'not-installed') throw new Error(`The installer finished, but no daemon was found. Look at its output and the log: journalctl --user -u agent-mesh`)
    return list
  }
}
