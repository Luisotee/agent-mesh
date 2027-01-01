import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { listAnswers, listPrompts, promptAgent, readTranscript } from '@/actions'
import { useAgentWait } from '@/components/agent-work'
import { useAppState, useHostState } from '@/context'
import { isLead, messagesOf } from '@/derive'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import { AgentState, MessageType, type QueuedPrompt } from '@/gen/agentmesh/v1/types_pb'
import { ledRuns } from '@/leads'
import type { HostRuntime } from '@/model'
import { loadHeld, saveHeld, type Held } from '@/outbox'
import { promptsFor } from '@/prompts'
import { addAnswers, addPrompt, setPrompts } from '@/store'
import { emptyTranscript, fromTail, timeline, toBlocks, trimmed, withEarlier, withLater, type Transcript } from '@/transcript'
import { t } from '@/lang'

export const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))

/** How often the chat reads on while the agent works (a reply fires no event of its own; a tool call or a state change does). */
const POLL_MS = 2000
/** How many blocks of a long conversation are drawn at first, and with each "Show earlier". */
const WINDOW = 60
/** While the reader follows the end, no more than this many items are drawn: past it the window moves on to the newest. */
const MAX_DRAWN = 80
/** The entries held on to while following the end: past `HELD_MAX` they are trimmed to its newest `HELD_KEEP`. */
const HELD_MAX = 600
const HELD_KEEP = 400
/** How often it reads while the agent rests: whatever no event told of shows within this. */
const REST_MS = 10_000
/** How long after an event the chat reads on: a burst of events is one read. */
const SETTLE_MS = 300
/** When it reads again after a turn's end, whose last lines the CLI may write a moment later. */
const TURN_END_MS = [1500, 5000]
/** A read with no answer after this long is given up. */
const READ_LIMIT_MS = 15_000
/** How long after a failed read the next one goes, the last for every one after. */
const RETRY_MS = [2000, 5000, 10_000]
/** How long a sent prompt shows as on its way once the agent rests. */
const SENDING_MS = 30_000

/**
 * An agent's conversation as its CLI recorded it, kept up to date: the tail first, earlier entries on request, newer
 * ones as the agent's events (and a slow poll) say there is more, up to the record's end. Reads only while `active`, and
 * starts over when the agent's conversation changes (a reopen, `/clear`). A read that failed is tried again, and one that
 * hangs, or was out when the connection dropped, is given up. While the reader follows the end, old entries are
 * dropped as new ones come in (`follow` is the chat's stick-to-the-end flag), so a long turn doesn't grow without bound;
 * "Load earlier" reads them back from the host.
 */
function useTranscript(host: HostRuntime, agentId: string, sessionId: string, active: boolean, follow: { current: boolean }) {
  const [state, setState] = useState<{ t: Transcript; loaded: boolean }>({ t: emptyTranscript(), loaded: false })
  const [error, setError] = useState('')
  const [earlierBusy, setEarlierBusy] = useState(false)
  const cur = useRef(state)
  cur.current = state
  // The read that is out; one that was given up is no longer it, and its answer counts for nothing.
  const reading = useRef<AbortController>(undefined)
  const again = useRef(false)
  const gen = useRef(0)
  const fails = useRef(0)
  const retry = useRef<ReturnType<typeof setTimeout>>(undefined)
  const shown = useRef(active)
  shown.current = active

  const giveUp = useCallback(() => {
    const out = reading.current
    reading.current = undefined
    again.current = false
    clearTimeout(retry.current)
    out?.abort()
  }, [])

  const sync = useCallback(async () => {
    if (reading.current) {
      again.current = true
      return
    }
    // The connection's return reads.
    if (host.store.getState().conn.kind !== 'ready') return
    clearTimeout(retry.current)
    const mine = new AbortController()
    reading.current = mine
    const read = async (offset: bigint, backward: boolean) => {
      let timer: ReturnType<typeof setTimeout> | undefined
      const late = new Promise<never>((_, reject) => {
        timer = setTimeout(() => reject(new Error(t('the host did not answer in time'))), READ_LIMIT_MS)
      })
      try {
        return await Promise.race([readTranscript(host.client, agentId, offset, backward, 0, mine.signal), late])
      } finally {
        clearTimeout(timer)
      }
    }
    try {
      do {
        again.current = false
        const { t, loaded } = cur.current
        const from = t.end
        if (!loaded) {
          const res = await read(-1n, true)
          if (mine !== reading.current) return
          cur.current = { t: fromTail(res), loaded: true }
          setState(cur.current)
        } else {
          const res = await read(from, false)
          if (mine !== reading.current) return
          // What is held now, not what was when the read began: "Load earlier" may have put entries above since.
          const next = withLater(cur.current.t, res, from)
          if (next.kind === 'reload') {
            // A "Load earlier" still out belongs to the record as it was.
            gen.current++
            cur.current = { t: emptyTranscript(), loaded: false }
            setState(cur.current)
            again.current = true
          } else if (next.kind === 'more') {
            const kept = follow.current && next.transcript.entries.length > HELD_MAX ? trimmed(next.transcript, HELD_KEEP) : next.transcript
            cur.current = { t: kept, loaded: true }
            setState(cur.current)
            // One read covers a part of the record: on until nothing is left.
            if (res.endOffset > from) again.current = true
          } else if (from !== cur.current.t.end) {
            // The read began somewhere else than where the transcript ends now: read again from the right place.
            again.current = true
          }
        }
        fails.current = 0
        setError('')
      } while (again.current)
    } catch (e) {
      if (mine !== reading.current) return
      setError(say(e))
      mine.abort()
      retry.current = setTimeout(() => shown.current && void syncNow.current(), RETRY_MS[Math.min(fails.current++, RETRY_MS.length - 1)])
    } finally {
      // A read that was given up doesn't free the place: a newer one may have it.
      if (mine === reading.current) reading.current = undefined
    }
  }, [host, agentId, follow])
  const syncNow = useRef(sync)
  syncNow.current = sync

  // Another conversation (or another agent): what was held is not it.
  useEffect(() => {
    gen.current++
    giveUp()
    cur.current = { t: emptyTranscript(), loaded: false }
    setState(cur.current)
    setError('')
  }, [agentId, sessionId, giveUp])
  // Closing the view ends a read still in flight: its answer (or its error) must not set state of an unmounted view.
  useEffect(() => () => {
    gen.current++
    giveUp()
  }, [giveUp])

  useEffect(() => {
    if (active) void sync()
  }, [active, agentId, sessionId, sync])

  // Read on when the agent's events say it did something, when its turn ends, and when the connection is back or the host
  // sent everything anew.
  useEffect(() => {
    if (!active) return
    let settle: ReturnType<typeof setTimeout> | undefined
    let after: ReturnType<typeof setTimeout>[] = []
    const off = host.store.subscribe((s, prev) => {
      if (s.conn.kind === 'ready' && prev.conn.kind !== 'ready') {
        giveUp()
        void sync()
      }
      const [now, was] = [s.agents[agentId], prev.agents[agentId]]
      if (now === was && s.snapshots === prev.snapshots) return
      settle ??= setTimeout(() => {
        settle = undefined
        void sync()
      }, SETTLE_MS)
      if (was?.state === AgentState.WORKING && now?.state !== AgentState.WORKING) {
        after.forEach(clearTimeout)
        after = TURN_END_MS.map((ms) => setTimeout(() => void sync(), ms))
      }
    })
    return () => {
      off()
      clearTimeout(settle)
      after.forEach(clearTimeout)
    }
  }, [active, host, agentId, sync, giveUp])

  // The slow poll, while the page can be seen; coming back to it reads at once.
  const working = useHostState(host, (s) => s.agents[agentId]?.state === AgentState.WORKING)
  useEffect(() => {
    if (!active) return
    const seen = () => {
      if (document.visibilityState === 'visible') void sync()
    }
    const poll = setInterval(seen, working ? POLL_MS : REST_MS)
    document.addEventListener('visibilitychange', seen)
    return () => {
      clearInterval(poll)
      document.removeEventListener('visibilitychange', seen)
    }
  }, [active, working, sync])

  const loadEarlier = useCallback(async () => {
    const { t } = cur.current
    if (earlierBusy || t.atStart) return
    const mine = gen.current
    setEarlierBusy(true)
    try {
      const res = await readTranscript(host.client, agentId, t.start, true)
      // The conversation was reset while this read was out: it is another one's earlier part.
      if (mine !== gen.current) return
      const next = withEarlier(cur.current.t, res)
      if (next === cur.current.t) {
        // The page doesn't join what is held (the record changed while it was out): read the tail again.
        cur.current = { t: emptyTranscript(), loaded: false }
        setState(cur.current)
        void sync()
        return
      }
      cur.current = { t: next, loaded: true }
      setState(cur.current)
    } catch (e) {
      if (mine === gen.current) setError(say(e))
    } finally {
      setEarlierBusy(false)
    }
  }, [host, agentId, earlierBusy, sync])

  return { transcript: state.t, loaded: state.loaded, error, sync, loadEarlier, earlierBusy }
}

/** What the chat's drop zone needs of the composer: whether files can be added now, and the add. */
export interface Dropper {
  allowed: boolean
  attach(files: File[]): void
}

/** An agent's chat without its looks: the conversation and what waits in it, sending, and following the end. */
export function useChat(host: HostRuntime, agentId: string, active: boolean) {
  const agent = useHostState(host, (s) => s.agents[agentId])
  const wait = useAgentWait(host, agent, active)
  const readOnly = useHostState(host, (s) => s.daemon?.actor?.class === ActorClass.READ_ONLY_DEVICE)
  // Whether the reader is at the end of the conversation: the transcript drops old entries only while they follow it.
  const stick = useRef(true)
  const { transcript, loaded, error, sync, loadEarlier, earlierBusy } = useTranscript(host, agentId, agent?.sessionId ?? '', active, stick)
  const blocks = useMemo(() => toBlocks([...transcript.entries, ...transcript.pending]), [transcript.entries, transcript.pending])
  // The agent's mesh messages, as cards where they were sent; read with the run's messages once the chat shows.
  const runId = agent?.runId
  const messageLoad = useHostState(host, (s) => (runId ? s.messageLoad[runId] : undefined))
  const allMessages = useHostState(host, (s) => s.messages)
  const waiting = useHostState(host, (s) => s.waitingAll)
  // What the agent waits on that only the user answers (a question, a plan, a tool): cards at the end of the conversation.
  const held = useHostState(host, (s) => s.permissions)
  const prompts = useMemo(() => promptsFor(held, agentId), [held, agentId])
  const mine = useMemo(() => messagesOf(allMessages, agentId), [allMessages, agentId])
  // What a lead wrote to the user is in its reply: no card says it again.
  const open = useMemo(() => new Set(waiting.flatMap((w) => (w.message && w.message.toId !== 'user' ? [w.message.id] : []))), [waiting])
  // A plan an agent asked to show (`OpenView`) is shown like one waiting on the user, whatever the window held.
  const focusId = useAppState((s) => (s.focusMessage?.hostId === host.info.id ? s.focusMessage.id : undefined))
  const shown = useMemo(() => (focusId ? new Set([...open, focusId]) : open), [open, focusId])
  // What a lead and the agents of another run it leads said to each other is kept in that run.
  const led = useHostState(host, (s) => ledRuns(agentId, s.runs).map((r) => r.id).join(' '))
  useEffect(() => {
    if (!active || !runId) return
    host.loadMessages(runId)
    for (const id of led.split(' ').filter(Boolean)) host.loadMessages(id)
  }, [active, runId, led, host])
  // What was allowed or denied: the agent's own prompts (a question shows in its transcript already), and in the lead's
  // chat those of the run's other agents too.
  const online = useHostState(host, (s) => s.conn.kind === 'ready')
  const snapshots = useHostState(host, (s) => s.snapshots)
  const runs = [runId, ...led.split(' ')].filter(Boolean).join(' ')
  useEffect(() => {
    if (!active || !online) return
    for (const id of runs.split(' ').filter(Boolean)) void listAnswers(host.client, id).then((r) => host.store.setState(addAnswers(id, r.answers)), () => {})
  }, [active, runs, online, snapshots, host])
  const byRun = useHostState(host, (s) => s.answers)
  const lead = !!agent && isLead(agent)
  const answers = useMemo(
    () => runs.split(' ').flatMap((id) => byRun[id] ?? []).filter((a) => (a.agentId === agentId ? a.kind !== 'question' : lead)).sort((a, b) => Number((a.at?.seconds ?? 0n) - (b.at?.seconds ?? 0n))),
    [byRun, runs, agentId, lead],
  )
  const working = agent?.state === AgentState.WORKING
  const lastTools = useMemo(() => [...blocks].reverse().find((b) => b.kind !== 'mesh'), [blocks])
  const items = useMemo(
    () => timeline(blocks, messageLoad === 'loaded' ? mine : undefined, transcript.atStart || !transcript.supported, shown, answers),
    [blocks, messageLoad, mine, transcript.atStart, transcript.supported, shown, answers],
  )
  const queued = useQueue(host, agentId, active)
  // Only the newest of a long conversation is drawn at first (a page the host reads holds hundreds of blocks, and drawing
  // them all is what a tab switch waited for); "Show earlier" draws more of what is held, and once all is drawn "Load earlier"
  // asks the host for an earlier page (drawn whole).
  const win = useRef<{ session: string; top?: string; index?: number; all: boolean }>({ session: '', all: false })
  if (win.current.session !== (agent?.sessionId ?? '')) win.current = { session: agent?.sessionId ?? '', all: false }
  let from = win.current.all ? 0 : win.current.top ? items.findIndex((i) => i.id === win.current.top) : -1
  // The first block's item left (a card answered): the window stays where it was, never past the newest 60.
  if (from < 0) from = Math.min(win.current.index ?? Infinity, Math.max(0, items.length - WINDOW))
  // While the reader follows the end, the window slides on to the newest with the conversation: a turn that keeps writing
  // draws the same 60 blocks, not everything it has said. A reader who scrolled up keeps what is above them.
  if (stick.current && !win.current.all) {
    const waitingAbove = items.slice(0, from).reduce((n, i) => n + (i.kind === 'message' && shown.has(i.message.id) ? 1 : 0), 0)
    if (items.length - from + waitingAbove > MAX_DRAWN) from = Math.max(0, items.length - WINDOW)
  }
  // Only a transcript that has its blocks sets the window: before that the items are the run's cards alone, and they are
  // windowed too (a big run's lead has a thousand, and drawing them all froze the window for seconds before its transcript came).
  if (loaded && blocks.length > 0) {
    win.current.top = items[from]?.id
    win.current.index = from
  }
  // A plan or question waiting on the user, or one an agent asked to show, is drawn above the window whatever its age: it is what the chat is for.
  const above = items.slice(0, from).filter((i) => i.kind === 'message' && shown.has(i.message.id))
  const hidden = from - above.length
  const revealed = useRef<{ height: number; top: number }>(undefined)
  const [reveals, setReveals] = useState(0)
  // A dropped file is taken anywhere over the chat; the overlay says so while one is dragged over it.
  const dropper = useRef<Dropper>(null)
  const [dragging, setDragging] = useState(false)
  const drag = useRef(0)
  const hasFiles = (e: React.DragEvent) => e.dataTransfer.types.includes('Files')

  // What was just sent shows at once as the user's bubble ("sending…") and goes when the record has it: it is read
  // again 0.3 s and 1.5 s after a send, and the host takes a moment to write it. A prompt sent into a turn is in the
  // record only once the turn takes it, after the tool that runs, so the bubble stays as long as the agent works.
  // `seen` is what the window held then (the user prompts by id, and the last block): a user prompt that is new and
  // comes AFTER that last block is this one, whatever the CLI echoes of its text. Older prompts loaded above it end
  // nothing, and one sent before the first read waits for that read to say what was there.
  type Seen = { users: Set<string>; last?: string }
  const [sending, setSending] = useState<Array<{ id: number; body: string; at: number; seen?: Seen }>>([])
  const sendId = useRef(0)
  const restedAt = useRef(0)
  const lost = (x: { at: number }) => !working && Date.now() - Math.max(x.at, restedAt.current) >= SENDING_MS
  useEffect(() => {
    if (!working) restedAt.current = Date.now()
  }, [working])
  const snapshot = (): Seen => ({ users: new Set(blocks.filter((b) => b.kind === 'user').map((b) => b.id)), last: blocks[blocks.length - 1]?.id })
  useEffect(() => {
    if (sending.length === 0) return
    let next = sending
    if (loaded && next.some((x) => !x.seen)) next = next.map((x) => (x.seen ? x : { ...x, seen: snapshot() }))
    const first = next.find((x) => x.seen)?.seen
    if (first) {
      const from = first.last ? blocks.findIndex((b) => b.id === first.last) : -1
      const fresh = blocks.slice(from + 1).filter((b) => b.kind === 'user' && !first.users.has(b.id)).map((b) => b.id)
      // Each new prompt ends one bubble, and is spent: the bubbles left must not take it for theirs.
      let drop = fresh.length
      const spent = new Set(fresh)
      next = next.filter((x) => !(x.seen && drop-- > 0)).map((x) => (x.seen && fresh.length > 0 ? { ...x, seen: { ...x.seen, users: new Set([...x.seen.users, ...spent]) } } : x))
    }
    next = next.filter((x) => !lost(x))
    if (next.length !== sending.length || next.some((x, i) => x !== sending[i])) setSending(next)
    // A bubble the record never shows (the prompt went nowhere) goes after the cap, even with nothing else changing.
    if (working) return
    const t = setTimeout(() => setSending((cur) => cur.filter((x) => !lost(x))), SENDING_MS + 100)
    return () => clearTimeout(t)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [blocks, loaded, sending, working])
  // A lead that could take no prompt got it as the answer to what it asked: that message shows it.
  const onItsWay = sending.filter((x) => !mine.some((m) => m.type === MessageType.ANSWER && m.toId === agentId && m.body.trim() === x.body.trim() && Number(m.createdAt?.seconds ?? 0n) * 1000 > x.at - 60_000))
  const sentNow = (body: string, queuedAtOnce: boolean) => {
    follow()
    if (!queuedAtOnce) setSending((cur) => [...cur, { id: ++sendId.current, body, at: Date.now(), seen: loaded ? snapshot() : undefined }])
  }

  // Prompts sent with no connection are held here (and on this device) and typed in order once it is back. A host that
  // refuses one leaves it with the reason. The stored list is the truth: `held` only draws it.
  const hostId = host.info.id
  const [heldPrompts, setHeldPrompts] = useState<Held[]>(() => loadHeld(hostId, agentId))
  useEffect(() => setHeldPrompts(loadHeld(hostId, agentId)), [hostId, agentId])
  const keepHeld = useCallback(
    (change: (cur: Held[]) => Held[]) => {
      const next = change(loadHeld(hostId, agentId))
      saveHeld(hostId, agentId, next)
      setHeldPrompts(next)
    },
    [hostId, agentId],
  )
  const flushing = useRef(false)
  useEffect(() => {
    // In order: a prompt the host refused stays first, with its reason, and the ones behind it wait for Retry or Drop.
    if (!online || readOnly || flushing.current || !heldPrompts[0] || heldPrompts[0].error) return
    flushing.current = true
    void (async () => {
      try {
        for (let next = loadHeld(hostId, agentId)[0]; next && !next.error; next = loadHeld(hostId, agentId)[0]) {
          // Out of the stored list before the call: a chat opened again (another tab, a second pane) mid-send must not send it too.
          keepHeld((cur) => cur.filter((h) => h.id !== next.id))
          try {
            const res = await promptAgent(host.client, agentId, next.body)
            if (res.queued) host.store.setState(addPrompt(res.queued))
            sentNow(next.body, !!res.queued)
            afterSend()
          } catch (e) {
            const why = host.store.getState().conn.kind === 'ready' ? say(e) : t('The connection dropped while this was being sent: look in the chat before sending it again.')
            keepHeld((cur) => [{ ...next, error: why }, ...cur])
          }
        }
      } finally {
        flushing.current = false
      }
    })()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [online, heldPrompts, readOnly, hostId, agentId])
  const holdPrompt = (body: string) => keepHeld((cur) => [...cur, { id: crypto.randomUUID(), body, at: Date.now() }])

  // Scrolling: follow the end while the reader is at it; keep the place when earlier entries come in above. Sending
  // goes to the end whatever the reader was at, and a pill brings a reader who scrolled up back.
  const scroller = useRef<HTMLDivElement>(null)
  const anchor = useRef<{ height: number; top: number; start: bigint }>(undefined)
  const [followTick, setFollowTick] = useState(0)
  const follow = () => {
    stick.current = true
    setFollowTick((n) => n + 1)
  }
  const [away, setAway] = useState(false)
  // The last entry the reader has seen at the end: "new" is what came after it, so older pages loaded above count for nothing.
  const seenLast = useRef<string | undefined>(undefined)
  useLayoutEffect(() => {
    const el = scroller.current
    if (!el) return
    if (revealed.current) {
      // Blocks drawn above the reader's place: the place stays.
      el.scrollTop = revealed.current.top + (el.scrollHeight - revealed.current.height)
      revealed.current = undefined
    } else if (anchor.current) {
      // Used once the earlier page is in (the start of the window moved), not by another redraw while it is out.
      if (transcript.start !== anchor.current.start) {
        el.scrollTop = anchor.current.top + (el.scrollHeight - anchor.current.height)
        anchor.current = undefined
      }
    } else if (stick.current) {
      el.scrollTop = el.scrollHeight
      seenLast.current = items[items.length - 1]?.id
      setAway(false)
    }
  }, [transcript.entries, transcript.pending, transcript.start, active, sending.length, queued.length, prompts.length, followTick, items.length, reveals])
  const seenAt = seenLast.current ? items.findIndex((i) => i.id === seenLast.current) : -1
  // The entry last seen may be gone (a card answered, a reload): then there is no count to give.
  const unseen = away && seenAt >= 0 ? Math.max(0, items.length - 1 - seenAt) : 0
  // Read on shortly after a prompt is sent (its turn shows within a second or so); not after the view is gone.
  const sendTimers = useRef<Array<ReturnType<typeof setTimeout>>>([])
  useEffect(() => () => sendTimers.current.forEach(clearTimeout), [])
  const afterSend = () => {
    sendTimers.current = [300, 1500].map((ms) => setTimeout(() => void sync(), ms))
  }
  const startNow = useRef(transcript.start)
  startNow.current = transcript.start
  const earlier = async () => {
    const el = scroller.current
    if (hidden > 0) {
      // Held but not drawn: draw the next lot above, keeping the reader's place.
      if (el) revealed.current = { height: el.scrollHeight, top: el.scrollTop }
      win.current.top = items[Math.max(0, from - WINDOW)]?.id
      stick.current = false
      setReveals((n) => n + 1)
      return
    }
    if (el) anchor.current = { height: el.scrollHeight, top: el.scrollTop, start: transcript.start }
    // An earlier page the host brings is drawn whole, as the reader asked for it.
    win.current.all = true
    const asked = transcript.start
    await loadEarlier()
    // A read that failed or brought no page moved nothing: the anchor must not stay armed and stop the chat following the end.
    setTimeout(() => {
      if (anchor.current && anchor.current.start === asked && startNow.current === asked) anchor.current = undefined
    }, 100)
  }
  const onScroll = (el: HTMLDivElement) => {
    const atEnd = el.scrollHeight - el.scrollTop - el.clientHeight < 48
    const wasAway = !stick.current
    stick.current = atEnd
    // Back at the end after reading history ("Load earlier" draws it all): follow the newest window again, so the
    // transcript may trim the history it outgrew. A stick restore the layout did is not the reader moving (`wasAway`).
    if (atEnd && wasAway && win.current.all) win.current = { session: win.current.session, all: false }
    if (atEnd) seenLast.current = items[items.length - 1]?.id
    setAway(!atEnd)
  }
  /** Draws everything that is held, for a search. */
  const reveal = useCallback(() => {
    stick.current = false
    win.current.all = true
    setReveals((n) => n + 1)
  }, [])
  const toEnd = () => {
    if (scroller.current) scroller.current.scrollTop = scroller.current.scrollHeight
    follow()
  }
  return {
    agent, wait, readOnly, transcript, loaded, error, sync, loadEarlier, earlier, earlierBusy, hidden, working, lastTools, prompts, queued, sending: onItsWay, sentNow, afterSend,
    items: [...above, ...items.slice(from)], open, messages: mine, blocks, messageLoad, heldPrompts, keepHeld, holdPrompt, online, scroller, onScroll, toEnd, reveal, away, unseen,
    dropper, dragging: dragging && !!dropper.current?.allowed,
    drop: {
      onDragEnter: (e: React.DragEvent) => hasFiles(e) && (drag.current++, setDragging(true)),
      onDragOver: (e: React.DragEvent) => hasFiles(e) && dropper.current?.allowed && e.preventDefault(),
      onDragLeave: (e: React.DragEvent) => {
        if (!hasFiles(e)) return
        drag.current = Math.max(0, drag.current - 1)
        if (drag.current === 0) setDragging(false)
      },
      onDrop: (e: React.DragEvent) => {
        drag.current = 0
        setDragging(false)
        const files = [...e.dataTransfer.files]
        if (files.length === 0 || !dropper.current?.allowed) return
        e.preventDefault()
        dropper.current.attach(files)
      },
    },
  }
}
export type Chat = ReturnType<typeof useChat>

/** An agent's queued prompts: listed when its chat is shown and again when its state changes (what they wait for follows it), kept by the host's events in between. */
function useQueue(host: HostRuntime, agentId: string, active: boolean): QueuedPrompt[] {
  const state = useHostState(host, (s) => s.agents[agentId]?.state)
  const prompts = useHostState(host, (s) => s.prompts[agentId])
  const snapshots = useHostState(host, (s) => s.snapshots)
  useEffect(() => {
    if (!active) return
    let live = true
    // A listing asked before the queue changed here is stale: ask again (a few times at most) until one isn't.
    void (async () => {
      for (let tries = 0; live && tries < 5; tries++) {
        const asked = host.store.getState().promptTouch[agentId] ?? 0
        const res = await listPrompts(host.client, agentId).catch(() => undefined)
        if (!res || !live) return
        if ((host.store.getState().promptTouch[agentId] ?? 0) === asked) return host.store.setState(setPrompts(agentId, res.prompts, asked))
      }
    })()
    return () => {
      live = false
    }
  }, [host, agentId, active, state, snapshots])
  return prompts ?? NO_PROMPTS
}


const NO_PROMPTS: QueuedPrompt[] = []
