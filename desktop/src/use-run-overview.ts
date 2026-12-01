import { useEffect, useRef, useState } from 'react'
import { getRunOverview } from '@/actions'
import { useHostState } from '@/context'
import type { RunOverview } from '@/gen/agentmesh/v1/mesh_pb'
import { loadOverviewSeen, saveOverviewSeen } from '@/layout'
import type { HostRuntime } from '@/model'

/**
 * Reads one run's overview, again (debounced) when its events move. The device's cursor is taken once when the panel
 * opens: the first read counts what happened since then, and the cursor is saved when the panel closes (not in between,
 * so leaving for the chat and coming back to a still-open panel never labels later events as "since you looked").
 */
export function useRunOverview(host: HostRuntime, runId: string) {
  const epoch = useHostState(host, (s) => s.runEpoch[runId] ?? 0)
  const snapshots = useHostState(host, (s) => s.snapshots)
  const [state, setState] = useState<{ overview?: RunOverview; error?: string; loading: boolean }>({ loading: true })
  const [since, setSince] = useState<RunOverview['since']>()
  // The look before this panel was opened, read once (not re-read on a reload: then it would be this look's own writes).
  const [openedWith] = useState(() => loadOverviewSeen(host.info.id, runId))
  const lastSeq = useRef(openedWith?.seq ?? 0n)
  const firstScan = useRef(true)
  useEffect(() => {
    return () => {
      if (lastSeq.current > 0n) saveOverviewSeen(host.info.id, runId, { seq: lastSeq.current, at: Date.now() })
    }
  }, [host.info.id, runId])
  useEffect(() => {
    let alive = true
    const first = firstScan.current
    firstScan.current = false
    const t = setTimeout(() => {
      setState((s) => ({ ...s, loading: true }))
      // An older host has no GetRunOverview: its refusal shows in the panel instead of throwing out of the timer.
      void (async () => {
        try {
          const res = await getRunOverview(host.client, runId, lastSeq.current)
          const ov = res.overview
          if (!alive || !ov) return
          // Only the opening read says what happened since the user last looked; a reload is the same look.
          if (first && openedWith) setSince(ov.since)
          lastSeq.current = ov.seq
          setState({ overview: ov, error: undefined, loading: false })
        } catch (e) {
          if (alive) setState((s) => ({ ...s, error: e instanceof Error ? e.message : String(e), loading: false }))
        }
      })()
    }, first ? 0 : 250)
    return () => {
      alive = false
      clearTimeout(t)
    }
  }, [host, runId, epoch, snapshots, openedWith])
  return { ...state, since, sinceAt: openedWith?.at }
}
