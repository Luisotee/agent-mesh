import { useEffect, useRef, useState } from 'react'
import { getRunOverview } from '@/actions'
import { useHostState } from '@/context'
import type { RunOverview } from '@/gen/agentmesh/v1/mesh_pb'
import { loadOverviewSeen, saveOverviewSeen } from '@/layout'
import type { HostRuntime } from '@/model'

/**
 * Reads one run's overview, again (throttled) when its events move. The device's cursor is taken once when the panel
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
  // A throttle, not a trailing debounce: a run in motion sends events faster than the debounce, so a read that every event
  // restarted (and a read in flight that every event dropped) never landed until the run went quiet. At most one read at a
  // time and one per 250 ms; an event during a read asks for one more after it, and the first read is at once.
  const gate = useRef({ alive: true, busy: false, again: false, timer: undefined as ReturnType<typeof setTimeout> | undefined, lastAt: 0, gen: 0 })
  const read = useRef<() => void>(() => {})
  read.current = () => {
    const g = gate.current
    if (!g.alive) return
    if (g.busy) {
      g.again = true
      return
    }
    if (g.timer) return
    const wait = Math.max(0, g.lastAt + 250 - Date.now())
    g.timer = setTimeout(() => {
      g.timer = undefined
      g.busy = true
      g.lastAt = Date.now()
      const gen = g.gen
      const first = firstScan.current
      firstScan.current = false
      setState((s) => ({ ...s, loading: true }))
      // An older host has no GetRunOverview: its refusal shows in the panel instead of throwing out of the timer.
      void (async () => {
        try {
          const res = await getRunOverview(host.client, runId, lastSeq.current)
          const ov = res.overview
          if (!g.alive || g.gen !== gen || !ov) return
          // Only the opening read says what happened since the user last looked; a reload is the same look.
          if (first && openedWith) setSince(ov.since)
          lastSeq.current = ov.seq
          setState({ overview: ov, error: undefined, loading: false })
        } catch (e) {
          if (g.alive && g.gen === gen) setState((s) => ({ ...s, error: e instanceof Error ? e.message : String(e), loading: false }))
        } finally {
          if (g.gen === gen) g.busy = false
          if (g.gen === gen && g.again) {
            g.again = false
            read.current()
          }
        }
      })()
    }, wait)
  }
  useEffect(() => {
    const g = gate.current
    g.alive = true
    g.gen++
    g.lastAt = 0
    g.busy = false
    return () => {
      g.alive = false
      clearTimeout(g.timer)
      g.timer = undefined
      g.again = false
    }
  }, [host, runId])
  useEffect(() => {
    read.current()
  }, [host, runId, epoch, snapshots])
  return { ...state, since, sinceAt: openedWith?.at }
}
