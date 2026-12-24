import { useEffect } from 'react'
import { listRuns, readLog } from '@/actions'
import { useHostState } from '@/context'
import type { HostRuntime } from '@/model'
import { withHistory } from '@/store'

/** How far back the unread notices are read, at most, in events: a phone reads them through the relay. */
const HISTORY = 4_000n

/** Reads, once per connection, what the host's log held before it: the last notices, and the changes of settings. */
export function History({ host }: { host: HostRuntime }) {
  const snapshots = useHostState(host, (s) => (s.synced ? s.snapshots : 0))
  useEffect(() => {
    const { cursor, activityRead } = host.store.getState()
    if (!snapshots || !cursor) return
    const ctl = new AbortController()
    const from = [cursor.seq - HISTORY, activityRead ?? cursor.seq].reduce((a, b) => (a > b ? a : b))
    const at = { generation: cursor.generation, last: cursor.seq }
    const read = async () => {
      const setups = new Set((await listRuns(host.client)).runs.filter((r) => r.setup).map((r) => r.id))
      const keep = (events: Parameters<typeof withHistory>[1]) => !ctl.signal.aborted && host.store.setState((s) => withHistory(s, events, setups))
      await Promise.all([
        from < cursor.seq && readLog(host.client, { ...at, after: from > 0n ? from : 0n, runId: '' }, ctl.signal).then((l) => keep(l.filter((e) => e.payload.case === 'userNotice'))),
        // No run has this id: only what concerns no run comes, settings among it, so the whole log is cheap to ask for.
        readLog(host.client, { ...at, after: 0n, runId: '-' }, ctl.signal).then((l) => keep(l.filter((e) => e.payload.case === 'settingChanged'))),
      ])
    }
    // Without it the lists only start at this moment.
    const t = setTimeout(() => void read().catch(() => {}), 1200)
    return () => (clearTimeout(t), ctl.abort())
  }, [host, snapshots])
  return null
}
