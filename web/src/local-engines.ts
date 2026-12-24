import { type LocalEngine } from '@/gen/agentmesh/v1/mesh_pb'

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
