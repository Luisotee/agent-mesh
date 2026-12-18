import { LocalEngineState, type LocalEngine } from '@/gen/agentmesh/v1/mesh_pb'

/**
 * The host's local engines (`HelloResponse.local_engines`): model servers on the host (Basalt, llama-server, Ollama,
 * LM Studio) whose models are `local/<served id>` and run on OpenCode, Claude Code or Codex. The model changer lists
 * their models as the host reports them (`ListModelChoices`); the settings screen turns an engine off or on
 * (`local.off`) and adds a found one.
 */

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
