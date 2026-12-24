import { useEffect, useState } from 'react'
import { markRead } from '@/actions'
import { useHostState } from '@/context'
import type { HostRuntime } from '@/model'
import { markedRead, type HostState } from '@/store'

/** The page is in front of the user. */
export function useInFront(): boolean {
  const now = () => document.visibilityState === 'visible' && document.hasFocus()
  const [front, set] = useState(now)
  useEffect(() => {
    const f = () => set(now())
    const on: [EventTarget, string][] = [[window, 'focus'], [window, 'blur'], [document, 'visibilitychange']]
    on.forEach(([t, e]) => t.addEventListener(e, f))
    return () => on.forEach(([t, e]) => t.removeEventListener(e, f))
  }, [])
  return front
}

const newer = (a: bigint, b: bigint) => (a > b ? a : b)
/** What is new of a run: its lead's news and what the host told the user of it. */
const newsOf = (s: HostState, run: string): bigint => s.activity.reduce((n, i) => (s.agents[i.notice.agentId]?.runId === run ? newer(n, i.seq) : n), s.runs[run]?.newsSeq ?? 0n)

/** While a lead's chat is in front of the user, what is new in it is read, on all their devices. A host that keeps no such marks is told nothing. */
export function useReading(host: HostRuntime, run: string | undefined): void {
  const front = useInFront()
  const seq = useHostState(host, (s) => (run && s.activityRead !== undefined && s.synced ? newsOf(s, run) : 0n))
  const read = useHostState(host, (s) => (run ? (s.runs[run]?.readSeq ?? 0n) : 0n))
  useEffect(() => {
    if (!front || !run || seq <= read) return
    host.store.setState((s) => markedRead(s, run, seq))
    // Read again the next time when the host did not hear of it.
    markRead(host.client, run, seq).catch(() => {})
  }, [front, host, run, seq, read])
}
