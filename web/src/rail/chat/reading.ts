import { useEffect, useState } from 'react'
import { markRead } from '@/actions'
import { useHostState } from '@/context'
import type { HostRuntime } from '@/model'
import { markedRead, news, type HostState } from '@/store'
import { readNotices } from '../bell'
import { inFront, see } from '../cards'

/** The page is in front of the user. */
export function useInFront(): boolean {
  const [front, set] = useState(inFront)
  useEffect(() => {
    const f = () => set(inFront())
    const on: [EventTarget, string][] = [[window, 'focus'], [window, 'blur'], [document, 'visibilitychange']]
    on.forEach(([t, e]) => t.addEventListener(e, f))
    return () => on.forEach(([t, e]) => t.removeEventListener(e, f))
  }, [])
  return front
}

const newer = (a: bigint, b: bigint) => (a > b ? a : b)
/** What is new of a run: its lead's news and what the host told the user of it. */
const newsOf = (s: HostState, run: string): bigint => news(s).reduce((n, i) => (s.agents[i.notice.agentId]?.runId === run ? newer(n, i.seq) : n), s.runs[run]?.newsSeq ?? 0n)

/**
 * While a chat is in front of the user it is read, on all their devices: a lead's with its whole run's news and
 * notices, a worker's with its own notices. A host that keeps no such marks is told nothing.
 */
export function useReading(host: HostRuntime, run: string | undefined, worker: string | undefined): void {
  const front = useInFront()
  const seq = useHostState(host, (s) => (run && s.activityRead !== undefined && s.synced ? newsOf(s, run) : 0n))
  const read = useHostState(host, (s) => (run ? (s.runs[run]?.readSeq ?? 0n) : 0n))
  const own = useHostState(host, (s) => (worker ? news(s).filter((i) => i.notice.agentId === worker).map((i) => String(i.seq)).join() : ''))
  useEffect(() => {
    if (!front || !run || seq <= read) return
    host.store.setState((s) => markedRead(s, run, seq))
    // Read again the next time when the host did not hear of it.
    markRead(host.client, run, seq).catch(() => {})
  }, [front, host, run, seq, read])
  // What waits on the user here is seen: the phone's notification of it goes.
  const asked = useHostState(host, (s) => s.waiting.filter((w) => w.forUser && (run ? w.runId === run : w.agentId === worker)).map((w) => String(w.noticeSeq)).join())
  useEffect(() => {
    if (front && asked) see(host, asked.split(',').map(BigInt))
  }, [front, host, asked])
  useEffect(() => {
    if (front && own) readNotices(host, own.split(',').map(BigInt))
  }, [front, host, own])
}
