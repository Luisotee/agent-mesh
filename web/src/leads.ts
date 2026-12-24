import { AgentState, RunStatus, type Agent, type Run } from './gen/agentmesh/v1/types_pb'
import { isLead, leadOf } from './derive'

type Held = { runs: Record<string, Run>; agents: Record<string, Agent> }

const live = (a: Agent) => a.state !== AgentState.EXITED && a.state !== AgentState.RETIRED

/** The agent that leads a run now: another run's lead when the run was handed to it (`Run.lead_id`), else the run's own. */
export const leaderOf = (run: Run, agents: Record<string, Agent>): Agent | undefined => (run.leadId ? agents[run.leadId] : leadOf(Object.values(agents).filter((a) => a.runId === run.id)))

/** The other runs an agent leads besides its own. */
export const ledRuns = (agentId: string, runs: Record<string, Run>): Run[] => Object.values(runs).filter((r) => r.leadId === agentId)

/** An open run nobody leads: its lead was retired, stopped or crashed, and isn't on its way back. */
export function withoutLead(run: Run, leader: Agent | undefined): boolean {
  return run.status === RunStatus.OPEN && !!leader && !live(leader) && !leader.pendingReopen
}

/** The leads a run can be handed to: the live ones of this host's open runs, by name. */
export function leadChoices(s: Held, runId: string): Agent[] {
  const run = s.runs[runId]
  if (!run) return []
  const now = leaderOf(run, s.agents)
  return Object.values(s.agents)
    .filter((a) => {
      const own = s.runs[a.runId]
      return isLead(a) && live(a) && a.id !== now?.id && !!own && own.id !== runId && own.status === RunStatus.OPEN && !own.setup && !own.leadId
    })
    .sort((a, b) => a.name.localeCompare(b.name))
}
