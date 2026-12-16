import { LocalEngineState, type LocalEngine } from '@/gen/agentmesh/v1/mesh_pb'

/**
 * The host's local engines (`HelloResponse.local_engines`): model servers on the host (Basalt, llama-server, Ollama,
 * LM Studio) whose models are `local/<served id>` and run on OpenCode, Claude Code or Codex. The pickers list them
 * as one "Local" group; the settings screen turns an engine off or on (`local.off`) and adds a found one.
 */

/** The CLIs that can run a local model, in the order the daemon prefers them. */
export const LOCAL_KINDS = ['opencode', 'claude', 'codex'] as const

/** A model id of a local engine (`local/<served id>`). */
export const isLocalModel = (model: string): boolean => model.startsWith('local/')

/** The engines a daemon reports, or undefined from one that does not say (no `local_engines` capability). */
export function hostLocalEngines(daemon: { capabilities: readonly string[]; localEngines: readonly LocalEngine[] } | undefined): readonly LocalEngine[] | undefined {
  return daemon?.capabilities.includes('local_engines') ? daemon.localEngines : undefined
}

/** An engine's state in a few words, for a hint or a row. */
export function engineStateLabel(e: LocalEngine): string {
  switch (e.state) {
    case LocalEngineState.UP:
      return 'running'
    case LocalEngineState.STARTING:
      return 'starting'
    case LocalEngineState.ASLEEP:
      return 'asleep: starts when used (about a minute)'
    case LocalEngineState.STOPPED:
      return 'turned off on this host'
    case LocalEngineState.FOUND:
      return 'found, not added'
    case LocalEngineState.DOWN:
      return 'not running on this host'
    default:
      return 'unknown'
  }
}

/** What a picker's Local group offers: its models, why it can't be picked now (greyed), or a hint (asleep, starting). */
export interface LocalChoice {
  models: string[]
  why?: string
  hint?: string
}

/**
 * The Local group of a picker, from the engines a host reports: every model a configured engine serves (a found engine
 * is not routed until it is added). Usable when one of its engines runs, starts or sleeps (a pick starts it); greyed
 * with the reason when every one is turned off or down. Undefined when the host has no configured engine.
 */
export function localChoice(engines: readonly LocalEngine[] | undefined): LocalChoice | undefined {
  const added = (engines ?? []).filter((e) => e.state !== LocalEngineState.FOUND)
  const models = [...new Set(added.flatMap((e) => e.models.map((m) => `local/${m.id}`)))].sort()
  if (models.length === 0) return undefined
  const has = (s: LocalEngineState) => added.some((e) => e.state === s)
  if (has(LocalEngineState.UP)) return { models }
  if (has(LocalEngineState.STARTING)) return { models, hint: 'starting' }
  if (has(LocalEngineState.ASLEEP)) return { models, hint: 'starts when used (about a minute)' }
  if (has(LocalEngineState.DOWN)) return { models, why: 'not running on this host' }
  return { models, why: 'turned off on this host' }
}

/**
 * A picker's Local entry for a pick on [kind] among the CLIs it offers ([kinds]): its models go to that CLI when it can
 * run local models and start here, else to the first offered one that can (OpenCode first). Greyed when none of them
 * can; undefined when the host has no configured engine.
 */
export function localEntry(choice: LocalChoice | undefined, kind: string, kinds: readonly string[], unavailable?: Readonly<Record<string, string>>): (LocalChoice & { kind: string }) | undefined {
  if (!choice) return undefined
  const ok = (k: string) => (LOCAL_KINDS as readonly string[]).includes(k) && kinds.includes(k) && !unavailable?.[k]
  const to = ok(kind) ? kind : LOCAL_KINDS.find(ok)
  return to ? { ...choice, kind: to } : { ...choice, kind, why: choice.why ?? 'runs on OpenCode, Claude Code or Codex' }
}
