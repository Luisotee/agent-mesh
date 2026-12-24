import { listAgents, listRuns, type MeshClient } from './actions'
import { RunStatus } from './gen/agentmesh/v1/types_pb'
import { withClosedRuns, withRunAgents, type HostStore } from './store'

/** How many runs' agents are asked for at once. */
const AT_ONCE = 6

/**
 * Reads the runs that are over, with their agents: a snapshot holds only the open ones, and the host closes idle runs by
 * itself. Called after each snapshot; a later call takes over from one still under way.
 */
export function closedRunsReader(client: MeshClient, store: HostStore, log: (line: string) => void) {
  let round = 0
  return async function read(): Promise<void> {
    const mine = ++round
    // Only a run held as closed before the list is asked for may be dropped by it: one that closed since is not in it yet.
    const held = Object.values(store.getState().runs).filter((r) => r.status === RunStatus.CLOSED).map((r) => r.id)
    try {
      const { runs } = await listRuns(client)
      if (mine !== round) return
      store.setState((s) => withClosedRuns(s, runs, held))
      const closed = runs.filter((r) => r.status === RunStatus.CLOSED).sort((a, b) => Number((b.createdAt?.seconds ?? 0n) - (a.createdAt?.seconds ?? 0n)))
      for (let i = 0; i < closed.length && mine === round; i += AT_ONCE) {
        const batch = await Promise.all(closed.slice(i, i + AT_ONCE).map(async (r) => ({ runId: r.id, agents: (await listAgents(client, r.id)).agents })))
        if (mine === round) store.setState((s) => withRunAgents(s, batch))
      }
    } catch (e) {
      log(`couldn't read the runs that are over: ${e instanceof Error ? e.message : String(e)}`)
    }
    if (mine === round) store.setState({ closedRead: true })
  }
}
