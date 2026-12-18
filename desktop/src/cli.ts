import { CliLogin } from '@/gen/agentmesh/v1/mesh_pb'

/** The CLIs a host runs agents on, and how the app names them. */

/** The CLI kinds in the usual order, then any other a host defines. */
const ORDER = ['claude', 'agy', 'opencode', 'copilot', 'codex', 'cursor']

const NAMES: Record<string, string> = { claude: 'Claude', agy: 'agy', opencode: 'OpenCode', copilot: 'Copilot', codex: 'Codex', cursor: 'Grok Build' }

/** The name a CLI is shown by ("Claude", "agy"); an unknown kind as it is. */
export const cliName = (kind: string): string => NAMES[kind] ?? kind

/** One CLI's detected state on a host: installed, and its login where the host can prove it cheaply. */
export interface CliStateInfo {
  kind: string
  installed: boolean
  /** `out` only on proof (the CLI's own credential file is absent where it must be present); otherwise `in` or `unknown`. */
  login: 'in' | 'out' | 'unknown'
}

/** Why a CLI cannot start an agent on this host, in words for a picker; undefined when it can. */
export function cliUnavailable(state: CliStateInfo): string | undefined {
  if (!state.installed) return 'not installed on this host'
  if (state.login === 'out') return 'logged out on this host'
  return undefined
}

/** The chosen label for a CLI in a picker: its name, with the reason when it cannot start here. */
export const cliChoiceLabel = (state: CliStateInfo): string => {
  const why = cliUnavailable(state)
  return why ? `${cliName(state.kind)} (${why})` : cliName(state.kind)
}

/** The CLIs a host says it can launch (`HelloResponse.clis`), or undefined from a daemon that does not say (no `clis` capability). */
export function hostClis(daemon: { capabilities: readonly string[]; clis: readonly string[] } | undefined): readonly string[] | undefined {
  return daemon?.capabilities.includes('clis') ? daemon.clis : undefined
}

/** Every CLI's state a daemon reports (`HelloResponse.cli_info`), or undefined from one that does not say (no `cli_info` capability). */
export function hostCliStates(daemon: { capabilities: readonly string[]; cliInfo: readonly { kind: string; installed: boolean; login: CliLogin }[] } | undefined): CliStateInfo[] | undefined {
  if (!daemon?.capabilities.includes('cli_info')) return undefined
  return daemon.cliInfo.map((c) => ({ kind: c.kind, installed: c.installed, login: c.login === CliLogin.OUT ? 'out' : c.login === CliLogin.IN ? 'in' : 'unknown' }))
}

/**
 * The CLIs a host can launch an agent on, in the usual order: those it says are installed (`hostClis`, an empty list too: none),
 * else, from a daemon that does not say, those its settings give tiers (`tiers.<cli>.<tier>.*`, as the New workspace dialog's tiers
 * are read), or Claude and agy while no settings are loaded.
 */
export function cliKinds(settings: Record<string, unknown>, installed?: readonly string[]): string[] {
  const rank = (k: string) => (ORDER.indexOf(k) < 0 ? 99 : ORDER.indexOf(k))
  const sorted = (kinds: Iterable<string>) => [...kinds].sort((a, b) => rank(a) - rank(b) || a.localeCompare(b))
  if (installed) return sorted(installed)
  const found = new Set<string>()
  for (const key of Object.keys(settings)) {
    const m = /^tiers\.([^.]+)\.[^.]+\./.exec(key)
    if (m) found.add(m[1]!)
  }
  return found.size === 0 ? ['claude', 'agy'] : sorted(found)
}

/**
 * Every CLI a picker offers, with its detected state: all six known CLIs, then any other the host defines.
 * A daemon with `cli_info` says each one's state (a missing or logged-out CLI stays listed, greyed with its
 * reason); an older daemon's states come from `cliKinds`, every one usable as far as it knows.
 */
export function cliChoices(settings: Record<string, unknown>, daemon: { capabilities: readonly string[]; clis: readonly string[]; cliInfo: readonly { kind: string; installed: boolean; login: CliLogin }[] } | undefined): CliStateInfo[] {
  const reported = hostCliStates(daemon)
  const rank = (k: string) => (ORDER.indexOf(k) < 0 ? 99 : ORDER.indexOf(k))
  const byKind = new Map<string, CliStateInfo>()
  if (reported) for (const s of reported) byKind.set(s.kind, s)
  for (const k of cliKinds(settings, hostClis(daemon))) if (!byKind.has(k)) byKind.set(k, { kind: k, installed: true, login: 'unknown' })
  // Only a daemon that reports each CLI's state can tell a missing one from one it merely has no tiers for:
  // an older daemon keeps today's list, every entry as usable as it knows.
  if (reported) for (const k of ORDER) if (!byKind.has(k)) byKind.set(k, { kind: k, installed: false, login: 'unknown' })
  return [...byKind.values()].sort((a, b) => rank(a.kind) - rank(b.kind) || a.kind.localeCompare(b.kind))
}

/** The first CLI that can start an agent here (installed, not known logged out), or undefined when none can. */
export function firstUsableCli(choices: readonly CliStateInfo[]): string | undefined {
  return choices.find((c) => !cliUnavailable(c))?.kind
}
