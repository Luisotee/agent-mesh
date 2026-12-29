import { createStore } from 'zustand/vanilla'
import { CliLogin, type CliInfo, type HelloResponse } from '@/gen/agentmesh/v1/mesh_pb'
import type { PlatformApi } from '../shared/api'
import type { Setting } from './gen/agentmesh/v1/types_pb'
import type { HostRuntime } from './model'
import { jsonOf } from './prefs'

/** What a computer still lacks before an agent can run on it, and the install or sign-in that is open. */

export type SetupStepName = 'install' | 'login'
export const GIT = 'git'

// lang:ok: product names
const PRODUCTS: Record<string, string> = { git: 'Git', claude: 'Claude Code', agy: 'Antigravity', opencode: 'OpenCode', copilot: 'GitHub Copilot', codex: 'Codex', cursor: 'Grok Build' }
const ORDER = ['claude', 'agy', 'opencode', 'copilot', 'codex', 'cursor']

/** The CLIs a host turned off, from its settings (`agents.kinds_off`). */
export function kindsOff(settings: Record<string, Setting | undefined>): string[] {
  const v = jsonOf(settings['agents.kinds_off'])
  return Array.isArray(v) ? (v as string[]) : []
}

/** The name a CLI (or git) is installed under. */
export const productName = (kind: string): string => PRODUCTS[kind] ?? kind

/**
 * The host's own word on what it has, the CLIs it turned off left out; undefined from a daemon that opens no setup
 * terminal, which leaves the screens as they were.
 */
export function setupOf(daemon: HelloResponse | undefined, off: readonly string[]) {
  if (!daemon?.capabilities.includes('setup_terminal')) return undefined
  const rank = (c: CliInfo) => (ORDER.indexOf(c.kind) < 0 ? ORDER.length : ORDER.indexOf(c.kind))
  const clis = daemon.cliInfo.filter((c) => !off.includes(c.kind)).sort((a, b) => rank(a) - rank(b))
  const canRun = (c: CliInfo) => c.installed && c.login !== CliLogin.OUT
  // `blocked`: nothing can start here. A turned-off CLI still can (it is the default when no other is).
  return { clis, gitMissing: daemon.gitMissing, needed: daemon.gitMissing || !clis.some(canRun), blocked: daemon.gitMissing || !daemon.cliInfo.some(canRun) }
}

type ByHost = Record<string, boolean>

export const setupStore = createStore<{
  run?: { hostId: string; kind: string; step: SetupStepName }
  /** Hosts whose card was left for later, and hosts whose card was up (it then says the computer is ready). */
  skipped: ByHost
  seen: ByHost
  /** `host/kind` of each CLI installed from here: a session open before has none of its skills. */
  installed: ByHost
}>(() => ({ skipped: {}, seen: {}, installed: {} }))

/** Opens the install or sign-in of `kind`; a CLI with no command for this computer opens its install page instead. */
export function openSetup(api: PlatformApi, host: HostRuntime, kind: string, step: SetupStepName) {
  const cli = host.store.getState().daemon?.cliInfo.find((c) => c.kind === kind)
  if (step === 'install' && cli && !cli.installCommand) return api.openExternal(cli.installUrl)
  setupStore.setState({ run: { hostId: host.info.id, kind, step } })
}
