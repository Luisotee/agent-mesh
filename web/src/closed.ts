import { equals } from '@bufbuild/protobuf'
import { listAgents, listRuns, type MeshClient } from './actions'
import { RunSchema, RunStatus, type Run } from './gen/agentmesh/v1/types_pb'
import { withClosedRuns, withRunAgents, type HostStore } from './store'

/** How many closed runs' agents are read before anybody asks for the older ones. */
const NEWEST = 30
/** How many runs' agents are asked for at once. */
const AT_ONCE = 6

/**
 * Reads the runs that are over, with their agents: a snapshot holds only the open ones, and the host closes idle runs by
 * itself. A closed run doesn't change, so its agents are read once, and again only when its record differs: a reconnect
 * costs one `ListRuns`. A host holds many, so only the newest are read at once; the older ones when a finished list is
 * opened or an address asks for one.
 */
export function closedRunsReader(client: MeshClient, store: HostStore, log: (line: string) => void) {
  /** The record each closed run's agents were read for. */
  const read = new Map<string, Run>()
  /** The runs that are over, as last listed, the newest first. */
  let closed: Run[] = []
  let everything = false
  /** The last `ListRuns` failed: the next try lists again. */
  let unlisted = false
  let stopped = false
  // One pass at a time: a later one finds what an earlier one read.
  let last = Promise.resolve()

  const unread = () => closed.filter((r) => !read.has(r.id)).length

  async function readAgents(): Promise<void> {
    // A run whose agents are here already (it closed while the page was open) is read whatever its age: they may be stale.
    const held = new Set(Object.values(store.getState().agents).map((a) => a.runId))
    const due = closed.filter((r, i) => {
      const had = read.get(r.id)
      return had ? !equals(RunSchema, had, r) : everything || i < NEWEST || held.has(r.id)
    })
    for (let i = 0; i < due.length && !stopped; i += AT_ONCE) {
      const batch = await Promise.all(due.slice(i, i + AT_ONCE).map(async (run) => ({ run, runId: run.id, agents: (await listAgents(client, run.id)).agents })))
      for (const x of batch) read.set(x.runId, x.run)
      store.setState((s) => withRunAgents(s, batch))
      store.setState({ olderRuns: unread() })
    }
  }

  async function list(): Promise<void> {
    // Only a run held as closed before the list is asked for may be dropped by it: one that closed since is not in it yet.
    const held = Object.values(store.getState().runs).filter((r) => r.status === RunStatus.CLOSED).map((r) => r.id)
    const { runs } = await listRuns(client).catch((e: unknown) => {
      unlisted = true
      throw e
    })
    unlisted = false
    store.setState((s) => withClosedRuns(s, runs, held))
    closed = runs.filter((r) => r.status === RunStatus.CLOSED).sort((a, b) => Number((b.createdAt?.seconds ?? 0n) - (a.createdAt?.seconds ?? 0n)))
    const listed = new Set(closed.map((r) => r.id))
    for (const id of read.keys()) if (!listed.has(id)) read.delete(id)
    await readAgents()
  }

  function queue(pass: () => Promise<void>): void {
    last = last.then(async () => {
      if (stopped) return
      let failed = false
      try {
        await pass()
      } catch (e) {
        failed = true
        log(`couldn't read the runs that are over: ${e instanceof Error ? e.message : String(e)}`)
      }
      store.setState({ closedRead: true, olderRuns: unread(), olderFailed: failed })
    })
  }

  return {
    /** The host is gone: nothing more is asked of it. */
    stop(): void {
      stopped = true
    },
    /** After a snapshot. */
    load: (): void => queue(list),
    /** The older ones too: a finished list is open, or an address may be one of theirs. */
    older(): void {
      everything = true
      if (!unlisted && unread() === 0) return
      store.setState({ olderFailed: false })
      queue(unlisted ? list : readAgents)
    },
  }
}
