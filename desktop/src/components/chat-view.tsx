import { ArrowDown, Check, ChevronRight, Clock, Copy, FileText, Paperclip, Pencil, Quote, Send, Square, X, Zap } from 'lucide-react'
import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { m } from 'motion/react'
import { ledRuns } from '@/leads'
import { giveBack, resume, stopped } from './hand-over'
import { addAttachment, interruptAgent, listPrompts, promptAgent, readTranscript, sendPromptAnyway, switchAgent, withdrawPrompt } from '@/actions'
import { ConfirmDialog } from '@/components/ui/confirm'
import { attachName, attachProblem, attachRef, fetchThumb, imagesUnsupported, isImagePath, keepThumb, pastedFiles, rewindUnsupported, splitImages, thumbnail, thumbs } from '@/attachments'
import { Button } from '@/components/ui/button'
import { Skeleton, SkeletonLines } from '@/components/ui/skeleton'
import { MarkdownField } from '@/components/ui/markdown-field'
import { invoked, opensDialog } from '@/composer-commands'
import { useComposerAssist } from './composer-assist'
import { loadDraft, saveDraft } from '@/layout'
import { loadHeld, saveHeld, type Held } from '@/outbox'
import { useApp, useAppState, useHostState } from '@/context'
import { isLead, messageTime, messagesOf, statusSentence } from '@/derive'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import type { TranscriptEntry } from '@/gen/agentmesh/v1/chat_pb'
import { AgentWaitKind } from '@/gen/agentmesh/v1/mesh_pb'
import type { QueuedPrompt } from '@/gen/agentmesh/v1/types_pb'
import { isMac, matches, parseChord } from '@/keys'
import { chatKeys, sendNowEffect, sendNowKinds } from '@/prefs'
import { addPrompt, dropPrompt, setPrompts } from '@/store'
import { AgentState } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { doorbellLine, sameBlock, emptyTranscript, fromTail, timeline, toBlocks, toolsSummary, trimmed, withEarlier, withLater, type Block, type ToolCall, type Transcript } from '@/transcript'
import { MessageCard } from './messages-panel'
import { AskedRow, PromptCards } from './prompt-cards'
import { promptsFor } from '@/prompts'
import { RewindDialog } from './rewind-dialog'
import { ContextMeter, useAgentWait } from './agent-work'
import { LaunchOptions } from './launch-options'
import { ModelPicker } from './model-picker'
import { Markdown } from './markdown'
import { useNow, useWorkersBusy } from '@/hooks'
import { cn } from '@/lib/utils'
import { hueStyle } from '@/hue'
import { Tip } from '@/components/ui/tooltip'
import { VoiceButton } from './voice-button'
import { DictationLanguage } from './language-chip'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))

/** How often the chat reads on while the agent works (a reply fires no event of its own; a tool call or a state change does). */
const POLL_MS = 2000
/** How many blocks of a long conversation are drawn at first, and with each "Show earlier". */
const WINDOW = 60
/** While the reader follows the end, no more than this many items are drawn: past it the window moves on to the newest. */
const MAX_DRAWN = 80
/** The entries held on to while following the end: past `HELD_MAX` they are trimmed to its newest `HELD_KEEP`. */
const HELD_MAX = 600
const HELD_KEEP = 400
/** How long after an event the chat reads on: a burst of events is one read. */
const SETTLE_MS = 300

/**
 * An agent's conversation as its CLI recorded it, kept up to date: the tail first, earlier entries on request, newer
 * ones as the agent's events (and a slow poll while it works) say there is more. Reads only while `active`, and starts
 * over when the agent's conversation changes (a reopen, `/clear`). While the reader follows the end, old entries are
 * dropped as new ones come in (`follow` is the chat's stick-to-the-end flag), so a long turn doesn't grow without bound;
 * "Load earlier" reads them back from the host.
 */
function useTranscript(host: HostRuntime, agentId: string, sessionId: string, active: boolean, follow: { current: boolean }) {
  const [state, setState] = useState<{ t: Transcript; loaded: boolean }>({ t: emptyTranscript(), loaded: false })
  const [error, setError] = useState('')
  const [earlierBusy, setEarlierBusy] = useState(false)
  const cur = useRef(state)
  cur.current = state
  const busy = useRef(false)
  const again = useRef(false)
  const gen = useRef(0)

  const sync = useCallback(async () => {
    if (busy.current) {
      again.current = true
      return
    }
    busy.current = true
    const mine = gen.current
    try {
      do {
        again.current = false
        const { t, loaded } = cur.current
        const from = t.end
        if (!loaded) {
          const res = await readTranscript(host.client, agentId, -1n, true)
          if (mine !== gen.current) return
          setState({ t: fromTail(res), loaded: true })
          cur.current = { t: fromTail(res), loaded: true }
        } else {
          const res = await readTranscript(host.client, agentId, t.end, false)
          if (mine !== gen.current) return
          // What is held now, not what was when the read began: "Load earlier" may have put entries above since.
          const next = withLater(cur.current.t, res, from)
          if (next.kind === 'reload') {
            cur.current = { t: emptyTranscript(), loaded: false }
            setState(cur.current)
            again.current = true
          } else if (next.kind === 'more') {
            const kept = follow.current && next.transcript.entries.length > HELD_MAX ? trimmed(next.transcript, HELD_KEEP) : next.transcript
            cur.current = { t: kept, loaded: true }
            setState(cur.current)
          } else if (from !== cur.current.t.end) {
            // The read began somewhere else than where the transcript ends now: read again from the right place.
            again.current = true
          }
        }
        setError('')
      } while (again.current)
    } catch (e) {
      if (mine === gen.current) setError(say(e))
    } finally {
      // A read of an earlier conversation ends without freeing the flag: the reset did, and a newer read may hold it now.
      if (mine === gen.current) busy.current = false
    }
  }, [host, agentId, follow])

  // Another conversation (or another agent): what was held is not it.
  useEffect(() => {
    gen.current++
    busy.current = false
    cur.current = { t: emptyTranscript(), loaded: false }
    setState(cur.current)
    setError('')
  }, [agentId, sessionId])
  // Closing the view ends a read still in flight: its answer (or its error) must not set state of an unmounted view.
  useEffect(() => () => { gen.current++ }, [])

  useEffect(() => {
    if (active) void sync()
  }, [active, agentId, sessionId, sync])

  // Read on when the agent's events say it did something.
  useEffect(() => {
    if (!active) return
    let timer: ReturnType<typeof setTimeout> | undefined
    const off = host.store.subscribe((s, prev) => {
      if (s.agents[agentId] === prev.agents[agentId]) return
      clearTimeout(timer)
      timer = setTimeout(() => void sync(), SETTLE_MS)
    })
    return () => {
      off()
      clearTimeout(timer)
    }
  }, [active, host, agentId, sync])

  const working = useHostState(host, (s) => s.agents[agentId]?.state === AgentState.WORKING)
  useEffect(() => {
    if (!active || !working) return
    const t = setInterval(() => void sync(), POLL_MS)
    return () => clearInterval(t)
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

/**
 * The chat view of an agent: its conversation as readable blocks (what was asked, the reply as Markdown, tool calls
 * folded) and a composer that types into the same running process, as typing in its terminal does. The terminal is
 * the other view of the same agent.
 */
export function ChatView({ host, agentId, active, onTerminal }: { host: HostRuntime; agentId: string; active: boolean; /** Shows its terminal in the chat's place (the pane's own view). */ onTerminal?: () => void }) {
  const app = useApp()
  const agent = useHostState(host, (s) => s.agents[agentId])
  const wait = useAgentWait(host, agent, active)
  const workers = useWorkersBusy(host.info.id, agent)
  const readOnly = useHostState(host, (s) => s.daemon?.actor?.class === ActorClass.READ_ONLY_DEVICE)
  // Whether the reader is at the end of the conversation: the transcript drops old entries only while they follow it.
  const stick = useRef(true)
  const { transcript, loaded, error, sync, loadEarlier, earlierBusy } = useTranscript(host, agentId, agent?.sessionId ?? '', active, stick)
  const blocks = useMemo(() => toBlocks(transcript.entries), [transcript.entries])
  // The agent's mesh messages, as cards where they were sent; read with the run's messages once the chat shows.
  const runId = agent?.runId
  const messageLoad = useHostState(host, (s) => (runId ? s.messageLoad[runId] : undefined))
  const allMessages = useHostState(host, (s) => s.messages)
  const waiting = useHostState(host, (s) => s.waitingAll)
  // What the agent waits on that only the user answers (a question, a plan, a tool): cards at the end of the conversation.
  const held = useHostState(host, (s) => s.permissions)
  const prompts = useMemo(() => promptsFor(held, agentId), [held, agentId])
  const mine = useMemo(() => messagesOf(allMessages, agentId), [allMessages, agentId])
  const open = useMemo(() => new Set(waiting.flatMap((w) => (w.message ? [w.message.id] : []))), [waiting])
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
  const working = agent?.state === AgentState.WORKING
  const lastTools = useMemo(() => [...blocks].reverse().find((b) => b.kind !== 'mesh'), [blocks])
  const items = useMemo(
    () => timeline(blocks, messageLoad === 'loaded' ? mine : undefined, transcript.atStart || !transcript.supported, shown),
    [blocks, messageLoad, mine, transcript.atStart, transcript.supported, shown],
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

  // What was just sent shows at once as the user's bubble ("sending…") and goes when the record has it: it is read again
  // 0.3 s and 1.5 s after a send, and the host takes a moment to write it. `seen` is what the window held then (the user
  // prompts by id, and the last block): a user prompt that is new and comes AFTER that last block is this one, whatever
  // the CLI echoes of its text. Older prompts loaded above it end nothing, and one sent before the first read waits for
  // that read to say what was there.
  type Seen = { users: Set<string>; last?: string }
  const [sending, setSending] = useState<Array<{ id: number; body: string; at: number; seen?: Seen }>>([])
  const sendId = useRef(0)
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
    next = next.filter((x) => Date.now() - x.at < 30_000)
    if (next.length !== sending.length || next.some((x, i) => x !== sending[i])) setSending(next)
    // A bubble the record never shows (the prompt went nowhere) goes after the cap, even with nothing else changing.
    const t = setTimeout(() => setSending((cur) => cur.filter((x) => Date.now() - x.at < 30_000)), 30_000)
    return () => clearTimeout(t)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [blocks, loaded, sending])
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
  const online = useHostState(host, (s) => s.conn.kind === 'ready')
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
            const why = host.store.getState().conn.kind === 'ready' ? say(e) : 'The connection dropped while this was being sent: look in the chat before sending it again.'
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
  }, [transcript.entries, transcript.start, active, sending.length, queued.length, prompts.length, followTick, items.length, reveals])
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

  if (!agent) return null
  return (
    <section
      aria-label="Chat"
      style={hueStyle(agent.repo)}
      className="relative flex min-h-0 flex-1 flex-col gap-2"
      hidden={!active}
      onDragEnter={(e) => {
        if (!hasFiles(e)) return
        drag.current++
        setDragging(true)
      }}
      onDragOver={(e) => {
        if (hasFiles(e) && dropper.current?.allowed) e.preventDefault()
      }}
      onDragLeave={(e) => {
        if (!hasFiles(e)) return
        drag.current = Math.max(0, drag.current - 1)
        if (drag.current === 0) setDragging(false)
      }}
      onDrop={(e) => {
        drag.current = 0
        setDragging(false)
        const files = [...e.dataTransfer.files]
        if (files.length === 0 || !dropper.current?.allowed) return
        e.preventDefault()
        dropper.current.attach(files)
      }}
    >
      {dragging && dropper.current?.allowed && (
        <div role="status" aria-label="Drop files" className="pointer-events-none absolute inset-0 z-10 grid place-items-center rounded-md border-2 border-dashed border-identity bg-surface/80 text-sm font-medium">
          Drop files to attach
        </div>
      )}
      {wait?.kind === AgentWaitKind.DIALOG && (
        <div role="status" className="flex items-center gap-2 rounded-md border bg-card px-3 py-2 text-xs">
          <span className="min-w-0 flex-1">{agent.name} is stopped at a dialog in its terminal that the chat can't answer.</span>
          <Button size="sm" onClick={() => (onTerminal ? onTerminal() : app.selectAgent(host.info.id, agentId, 'terminal'))}>
            Open the terminal
          </Button>
        </div>
      )}
      <div className="relative flex min-h-0 flex-1 flex-col">
      <div
        ref={scroller}
        data-testid="chat"
        onScroll={(e) => {
          const el = e.currentTarget
          const atEnd = el.scrollHeight - el.scrollTop - el.clientHeight < 48
          const wasAway = !stick.current
          stick.current = atEnd
          // Back at the end after reading history ("Load earlier" draws it all): follow the newest window again, so the
          // transcript may trim the history it outgrew. A stick restore the layout did is not the reader moving (`wasAway`).
          if (atEnd && wasAway && win.current.all) win.current = { session: win.current.session, all: false }
          if (atEnd) seenLast.current = items[items.length - 1]?.id
          setAway(!atEnd)
        }}
        className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto rounded-md border bg-surface p-3"
      >
        {!transcript.supported && (
          <p role="status" className="py-2 text-xs text-muted-foreground">
            The host reads no record of a {agent.kind} conversation for the chat view. Its terminal shows the whole of it, and what you send here is typed into it.
          </p>
        )}
        {transcript.supported && !loaded && !error && (
          <div role="status" aria-label="Loading the conversation" className="flex flex-col gap-4 py-2"><span className="sr-only">Loading the conversation</span>
            <Skeleton className="h-8 w-1/2 self-end rounded-lg" />
            <SkeletonLines lines={3} className="w-5/6" />
            <Skeleton className="h-8 w-1/3 self-end rounded-lg" />
          </div>
        )}
        {error && (
          <div role="alert" className="flex items-center gap-2 text-xs text-destructive">
            <span>Couldn't read the conversation: {error}</span>
            <Button size="sm" variant="outline" onClick={() => void sync()}>Try again</Button>
          </div>
        )}
        {(hidden > 0 || (loaded && transcript.supported && !transcript.atStart)) && (
          <Button size="sm" variant="ghost" className="self-center" disabled={earlierBusy} onClick={() => void earlier()}>
            {earlierBusy ? 'Loading…' : hidden > 0 ? `Show earlier (${hidden} more)` : 'Load earlier'}
          </Button>
        )}
        {loaded && transcript.supported && items.length === 0 && <p className="py-6 text-center text-xs text-muted-foreground">Nothing said yet.</p>}
        {messageLoad === 'failed' && (
          <div role="alert" className="flex items-center gap-2 text-xs text-destructive">
            <span>Couldn't read this run's messages.</span>
            <Button size="sm" variant="outline" onClick={() => runId && host.loadMessages(runId, true)}>Try again</Button>
          </div>
        )}
        {items.length > 0 && (
          <ol aria-label="Conversation" className="flex flex-col gap-3">
            {[...above, ...items.slice(from)].map((b) => (
              <li key={b.id}>
                {b.kind === 'message' ? (
                  <MessageCard host={host} message={b.message} open={open.has(b.message.id)} />
                ) : (
                  <ChatBlock block={b} host={host} agentId={agentId} running={b === lastTools && working && b.kind === 'tools' && b.calls.some((c) => !c.result)} waiting={b.kind === 'asked' && b.call.toolUseId !== '' && prompts.some((p) => p.toolUseId === b.call.toolUseId)} />
                )}
              </li>
            ))}
          </ol>
        )}
        {prompts.length > 0 && <PromptCards host={host} prompts={prompts} readOnly={readOnly} />}
        {sending.length > 0 && (
          <ol aria-label="Sending" className="flex flex-col gap-3">
            {sending.map((x) => (
              <m.li key={x.id} data-kind="user" initial={{ opacity: 0, y: 6, scale: 0.98 }} animate={{ opacity: 0.7, y: 0, scale: 1 }} transition={{ duration: 0.16 }} className="ml-auto flex w-fit max-w-[min(85%,72ch)] flex-col items-end">
                <UserBody body={x.body} host={host} agentId={agentId} />
                <span className="px-1 text-xs text-muted-foreground">sending…</span>
              </m.li>
            ))}
          </ol>
        )}
        {heldPrompts.length > 0 && <HeldList agentId={agentId} held={heldPrompts} online={online} readOnly={readOnly} change={keepHeld} />}
        {queued.length > 0 && <QueuedList host={host} agentId={agentId} prompts={queued} readOnly={readOnly} />}
      </div>
      {away && (
        <Button
          type="button"
          size="sm"
          variant="secondary"
          className="absolute bottom-3 left-1/2 z-10 -translate-x-1/2 gap-1 rounded-full shadow-md"
          onClick={() => {
            const el = scroller.current
            if (el) el.scrollTop = el.scrollHeight
            follow()
          }}
        >
          <ArrowDown /> Jump to the end{unseen > 0 ? ` · ${unseen} new` : ''}
        </Button>
      )}
      </div>
      <p role="status" data-testid="chat-status" className="truncate text-xs text-muted-foreground">
        {agent.state === AgentState.WORKING && agent.stateDetail ? `Working: ${agent.stateDetail}` : statusSentence(agent, wait, workers)}
      </p>
      <Composer host={host} agentId={agentId} readOnly={readOnly} active={active} dropper={dropper} onSending={sentNow} onHold={holdPrompt} onSent={afterSend} openTerminal={onTerminal ?? (() => app.setTab('terminal'))} />
      {!readOnly && agent.adoptedPid === 0 && <RewindDialog host={host} agentId={agentId} blocks={blocks} messages={mine} canLoadEarlier={transcript.supported && !transcript.atStart} loadingEarlier={earlierBusy} onLoadEarlier={() => void loadEarlier()} />}
    </section>
  )
}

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

/** What a queued prompt waits for, as the host says (`QueuedPrompt.held`). */
const HELD: Record<string, string> = {
  working: 'Sent when it finishes its turn',
  starting: 'Sent once it has started',
  at_prompt: 'Sent once the prompt in its terminal is answered',
  limited: 'Sent once it is off its usage limit',
  stopped: 'Sent when it runs again',
  draft: 'Held: its input box holds a draft. Clear it in the terminal, or send this anyway',
  typing: 'Held: someone is typing in its terminal',
  no_box: 'Held: its screen shows no input box (a dialog may be open in the terminal)',
}

/** The prompts that wait to be typed, under the conversation: each can be taken back to edit, or dropped. */
function QueuedList({ host, agentId, prompts, readOnly }: { host: HostRuntime; agentId: string; prompts: QueuedPrompt[]; readOnly: boolean }) {
  const app = useApp()
  const [error, setError] = useState('')
  // A prompt the user is being asked to send over the draft in the agent's box.
  const [over, setOver] = useState<QueuedPrompt>()
  async function take(p: QueuedPrompt, edit: boolean) {
    setError('')
    try {
      const res = await withdrawPrompt(host.client, agentId, p.id)
      host.store.setState(dropPrompt(agentId, p.id))
      if (edit && res.prompt) {
        const back = splitImages(res.prompt.text)
        app.store.setState({ composerFill: { agentId, text: back.text, images: back.paths } })
      }
    } catch (e) {
      setError(say(e))
    }
  }
  return (
    <section aria-label="Queued prompts" className="flex flex-col items-end gap-1.5">
      {prompts.map((p) => (
        <div key={p.id} data-kind="queued" className="group flex max-w-[85%] flex-col items-end gap-0.5">
          <div className="w-fit min-w-0 max-w-full rounded-lg border border-dashed bg-accent/50 px-3 py-2 opacity-80">{(() => {
            const q = splitImages(p.text)
            return (
              <>
                {q.paths.length > 0 && <p className="flex items-center gap-1 text-xs text-muted-foreground"><Paperclip className="size-3.5" />{attachmentCount(q.paths)}</p>}
                {q.text && <Markdown breaks className="text-[13px] break-words">{q.text}</Markdown>}
              </>
            )
          })()}</div>
          <p className="flex items-center gap-1.5 text-xs text-muted-foreground">
            <Clock className="size-3" />
            <span>{HELD[p.held] ?? 'Queued: sent when it is idle'}</span>
            {!readOnly && p.held === 'draft' && p.heldText && (
              <button type="button" onClick={() => setOver(p)} className="rounded px-1 text-xs text-foreground underline underline-offset-2 hover:bg-muted">
                Send anyway
              </button>
            )}
            {!readOnly && (
              <>
                <Tip label="Take it back to edit">
                  <button type="button" aria-label="Edit the queued prompt" onClick={() => void take(p, true)} className="grid size-5 place-items-center rounded hover:bg-muted">
                    <Pencil className="size-3" />
                  </button>
                </Tip>
                <Tip label="Take it back">
                  <button type="button" aria-label="Remove the queued prompt" onClick={() => void take(p, false)} className="grid size-5 place-items-center rounded hover:bg-muted">
                    <X className="size-3" />
                  </button>
                </Tip>
              </>
            )}
          </p>
        </div>
      ))}
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      <ConfirmDialog
        open={over !== undefined}
        onOpenChange={(o) => !o && setOver(undefined)}
        title="Send over the draft?"
        description={`Its input box holds this draft: “${over?.heldText ?? ''}”. Sending clears it and types your prompt instead. The draft is lost.`}
        action="Send anyway"
        run={async () => {
          if (!over) return
          await sendPromptAnyway(host.client, agentId, over.id, over.heldText)
          host.store.setState(dropPrompt(agentId, over.id))
        }}
      />
    </section>
  )
}

/** The prompts sent with no connection, or refused by the host: sent in order once it is back; Edit takes one back into the box, Drop forgets it. */
function HeldList({ agentId, held, online, readOnly, change }: { agentId: string; held: Held[]; online: boolean; readOnly: boolean; change: (f: (cur: Held[]) => Held[]) => void }) {
  const app = useApp()
  const edit = (h: Held) => {
    const back = splitImages(h.body)
    app.store.setState({ composerFill: { agentId, text: back.text, images: back.paths } })
    change((cur) => cur.filter((x) => x.id !== h.id))
  }
  return (
    <section aria-label="Held prompts" className="flex flex-col items-end gap-1.5">
      {held.map((h, i) => {
        const q = splitImages(h.body)
        return (
          <div key={h.id} data-kind="held" className="flex max-w-[85%] flex-col items-end gap-0.5">
            <div className={cn('w-fit min-w-0 max-w-full rounded-lg border border-dashed bg-accent/50 px-3 py-2 opacity-80', h.error && 'border-destructive/60')}>
              {q.paths.length > 0 && <p className="flex items-center gap-1 text-xs text-muted-foreground"><Paperclip className="size-3.5" />{attachmentCount(q.paths)}</p>}
              {q.text && <Markdown breaks className="text-[13px] break-words">{q.text}</Markdown>}
            </div>
            <p className={cn('flex items-center gap-1.5 text-xs', h.error ? 'text-destructive' : 'text-muted-foreground')}>
              <Clock className="size-3" />
              <span>{h.error ? `Not sent: ${h.error}` : !online ? 'Not connected: sent when it is back' : held.slice(0, i).some((x) => x.error) ? 'Held behind the one before it' : 'Sending…'}</span>
              {!readOnly && h.error && online && (
                <button type="button" onClick={() => change((cur) => cur.map((x) => (x.id === h.id ? { ...x, error: undefined } : x)))} className="rounded px-1 text-xs text-foreground underline underline-offset-2 hover:bg-muted">
                  Retry
                </button>
              )}
              <Tip label="Take it back to edit">
                <button type="button" aria-label="Edit the held prompt" onClick={() => edit(h)} className="grid size-5 place-items-center rounded hover:bg-muted">
                  <Pencil className="size-3" />
                </button>
              </Tip>
              <Tip label="Drop it">
                <button type="button" aria-label="Drop the held prompt" onClick={() => change((cur) => cur.filter((x) => x.id !== h.id))} className="grid size-5 place-items-center rounded hover:bg-muted">
                  <X className="size-3" />
                </button>
              </Tip>
            </p>
          </div>
        )
      })}
    </section>
  )
}

/** "An image", "3 images", "A file", "2 attachments": what a prompt carries, for a line that does not show them. */
function attachmentCount(paths: string[]): string {
  const images = paths.every(isImagePath)
  const noun = images ? 'image' : paths.some(isImagePath) ? 'attachment' : 'file'
  return paths.length === 1 ? `${noun === 'attachment' || noun === 'image' ? 'An' : 'A'} ${noun}` : `${paths.length} ${noun}s`
}

/** What the chat's drop zone needs of the composer: whether files can be added now, and the add. */
interface Dropper {
  allowed: boolean
  attach(files: File[]): void
}

function Composer({ host, agentId, readOnly, onSent, openTerminal, active, dropper, onSending, onHold }: { host: HostRuntime; agentId: string; readOnly: boolean; onSent: () => void; openTerminal: () => void; active: boolean; dropper: React.RefObject<Dropper | null>; onSending: (body: string, queuedAtOnce: boolean) => void; onHold: (body: string) => void }) {
  const app = useApp()
  const agent = useHostState(host, (s) => s.agents[agentId])
  // The app follows its first host's keys, as for the shortcuts (Settings edits them there).
  const first = useAppState((s) => s.hosts[0]) ?? host
  const settings = useHostState(first, (s) => s.settings)
  const keys = useMemo(() => chatKeys(settings), [settings])
  // Which CLIs send now is the agent's own host's list (the keys above follow the app's first host: they are the app's).
  const ownSettings = useHostState(host, (s) => s.settings)
  const sendNowFor = useMemo(() => sendNowKinds(ownSettings), [ownSettings])
  const fill = useAppState((s) => s.composerFill)
  // What was being written to this agent, kept on this device until it is sent.
  const [text, setTextNow] = useState(() => loadDraft(host.info.id, agentId))
  const setText = useCallback(
    (next: string | ((cur: string) => string)) =>
      setTextNow((cur) => {
        const v = typeof next === 'function' ? next(cur) : next
        saveDraft(host.info.id, agentId, v)
        return v
      }),
    [host, agentId],
  )
  useEffect(() => setTextNow(loadDraft(host.info.id, agentId)), [host, agentId])
  // The attachments are this agent's: another agent shown here starts with none, and an upload that ends after the switch
  // is dropped (`forAgent`).
  const forAgent = useRef(0)
  useEffect(() => {
    // A new generation for each agent shown (even one shown again): what began under an earlier one is dropped.
    forAgent.current++
    setImages([])
    // Unmounted (the tab closed) is leaving the agent too.
    return () => {
      forAgent.current++
    }
  }, [host, agentId])
  const [busy, setBusy] = useState(false)
  const [stopping, setStopping] = useState(false)
  // Refs, not state: a second key press before the first's re-render must see the call in flight.
  const stopRef = useRef(false)
  const recallRef = useRef(false)
  const [error, setError] = useState('')
  // The files going with the next prompt: stored on the host as they are added, named in the prompt when it is sent.
  const [images, setImages] = useState<{ key: string; name: string; url: string; path?: string }[]>([])
  const fileInput = useRef<HTMLInputElement>(null)
  // When the interrupt key last went in at an idle agent: a second one soon after opens Rewind (Esc Esc).
  const lastEsc = useRef(0)
  // A queued prompt taken back to edit lands here.
  useEffect(() => {
    if (fill && fill.agentId === agentId) {
      // Never over what is being written: the taken-back prompt goes after it.
      setText((cur) => (cur.trim() ? `${cur.replace(/\s+$/, '')}\n\n${fill.text}` : fill.text))
      const back = fill.images ?? []
      if (back.length > 0) {
        const added = back.map((p) => ({ key: `back-${p}-${Math.random()}`, name: p.split(/[\\/]/).pop() ?? p, url: thumbs.get(p) ?? '', path: p }))
        setImages((cur) => [...cur, ...added])
        for (const item of added) {
          if (!item.url && isImagePath(item.path)) {
            void fetchThumb(host.client, agentId, item.path).then((url) => {
              if (!url) return
              setImages((cur) => cur.map((i) => (i.key === item.key ? { ...i, url } : i)))
            })
          }
        }
      }
      app.store.setState({ composerFill: undefined })
    }
  }, [fill, agentId, app, setText])
  const hasQueue = useHostState(host, (s) => (s.prompts[agentId]?.length ?? 0) > 0)
  // A card in the conversation answers a prompt here; only one the host doesn't hold (a CLI dialog) is answered in the terminal.
  // Its run was handed to another run's lead: it comes back by giving the run back.
  const run = useHostState(host, (s) => (agent && isLead(agent) ? s.runs[agent.runId] : undefined))
  const replacedBy = useHostState(host, (s) => (run?.leadId ? s.agents[run.leadId] : undefined))
  const cardShown = useHostState(host, (s) => promptsFor(s.permissions, agentId).length > 0)
  const fieldRef = useRef<HTMLTextAreaElement>(null)
  // A command that ends the CLI's process asks first: the text waits here for the answer.
  const [confirming, setConfirming] = useState('')
  const [confirmingNow, setConfirmingNow] = useState(false)
  const assist = useComposerAssist({
    host, agentId, kind: agent?.kind ?? '', state: agent?.state, text, setText, field: fieldRef,
    disabled: readOnly || !agent || agent.state === AgentState.EXITED || agent.state === AgentState.RETIRED || (!agent.terminalId && agent.adoptedPid === 0),
  })
  if (!agent) return null
  // A session the user adopted has no terminal of the daemon's: it is live while its process is (`adoptedPid`), and the
  // host takes a prompt through its inbox socket, not by typing into a terminal.
  const adopted = agent.adoptedPid > 0
  const gone = agent.state === AgentState.EXITED || agent.state === AgentState.RETIRED || (!agent.terminalId && !adopted)
  const atPrompt = agent.state === AgentState.NEEDS_INPUT
  // Quiet for a while, a working agent shows as unknown: it may still be at work, so Stop stays.
  const working = agent.state === AgentState.WORKING || agent.state === AgentState.UNKNOWN || atPrompt
  // Only Claude Code's interrupt key is known to the host (`interrupt-esc`, TODO.md for the other CLIs).
  const canStop = agent.kind === 'claude' && !adopted
  // Send now: ahead of a running turn, for the CLIs the host can do it for (all but Copilot); never at a prompt the agent waits at.
  const canSendNow = working && !atPrompt && agent.kind !== 'copilot' && !adopted
  // For the CLIs the host lists (`app.send_now`) Enter sends now and Ctrl+Enter queues; for the others it is the other way round.
  const nowFirst = canSendNow && sendNowFor.includes(agent.kind)
  const mod = isMac ? 'Cmd' : 'Ctrl'
  const noImages = imagesUnsupported(agent.kind)
  const uploading = images.some((i) => !i.path)
  const why = readOnly
    ? 'This device is read-only: it can read the conversation, not type into the agent.'
    : gone
      ? replacedBy ? `${replacedBy.name} leads its run now.` : 'The agent has stopped: resume it to go on where it was.'
      : ''
  /** Stores each file on the host (so an agent on another machine can read it), with a thumbnail of an image kept here. */
  async function attach(files: File[]) {
    if (noImages || why) return
    // The agent these files were added to: the loop stops when another is shown, so none lands in its strip or goes
    // up under the wrong agent's folder.
    const owner = forAgent.current
    for (const f of files) {
      if (forAgent.current !== owner) return
      const problem = attachProblem(f)
      if (problem) {
        setError(problem)
        continue
      }
      const key = `${f.name}-${f.size}-${Math.random()}`
      const stored = attachName(f)
      // Only an image has a thumbnail to read.
      const url = isImagePath(stored) ? await thumbnail(f) : ''
      if (forAgent.current !== owner) return
      setImages((cur) => [...cur, { key, name: f.name || stored, url }])
      try {
        const bytes = new Uint8Array(await f.arrayBuffer())
        if (forAgent.current !== owner) return
        const res = await addAttachment(host.client, agentId, stored, bytes)
        if (url) keepThumb(res.path, url)
        if (forAgent.current !== owner) return
        setImages((cur) => cur.map((i) => (i.key === key ? { ...i, path: res.path } : i)))
      } catch (e) {
        if (forAgent.current !== owner) return
        setImages((cur) => cur.filter((i) => i.key !== key))
        setError(say(e))
      }
    }
  }
  // The whole chat takes a dropped file, not only this form (`ChatView`'s zone asks this).
  useEffect(() => {
    dropper.current = { allowed: !noImages && !why, attach: (files) => void attach(files) }
  })
  /**
   * Sends the box, or `confirmedText`: the command the user was asked about (the box may have changed since; it has no images).
   * `now` sends it ahead of the agent's turn instead of queueing it (the host queues it itself where it can't send it now).
   * `byEnter`: the default send (Enter, the Send button), which still queues a `/command`: those are for the agent's idle prompt.
   */
  async function send(confirmedText?: string, now = false, byEnter = false) {
    const typed = confirmedText ?? text.trim()
    if (byEnter && typed.startsWith('/')) now = false
    const sent = confirmedText === undefined ? images.filter((i) => i.path) : []
    const refs = sent.map((i) => attachRef(i.path!))
    const body = [...refs, typed].filter(Boolean).join('\n')
    if (!body || busy || uploading) return
    setBusy(true)
    setError('')
    try {
      // `/exit` and the like end the session: ask first. The list may not be here yet (the first probe is slow): wait for it, so the question is never skipped.
      let known = assist.commands
      if (body.startsWith('/') && known.length === 0) known = await assist.load(true)
      // `/resume` and the pickers open a dialog the chat can't show.
      const cmd = invoked(body, known)
      // With no list (the host can't say, or it failed) or one that lacks it, the question is still asked for the commands the CLIs have that end the session.
      const unlisted = (known.length === 0 || !cmd) && /^\/(exit|quit|q|logout)(\s|$)/i.test(body)
      if ((cmd?.command.danger || unlisted) && confirmedText === undefined) {
        setConfirming(body)
        setConfirmingNow(now)
        setBusy(false)
        return
      }
      // No connection: the prompt waits in the chat (shown as held) and goes in order when it is back. A `/command` is
      // not held: it depends on the agent's state now.
      if (host.store.getState().conn.kind !== 'ready' && !body.startsWith('/')) onHold(body)
      else {
        const res = await promptAgent(host.client, agentId, body, now)
        const dialog = !res.queued && !!cmd && opensDialog(cmd.command, cmd.args)
        // A queued prompt shows in the queue and a command that opens a dialog in the terminal: no bubble for either.
        onSending(body, !!res.queued || dialog)
        if (res.queued) host.store.setState(addPrompt(res.queued))
        // Typed at once, a dialog is on the terminal's screen now: take the user there (an adopted session has no
        // terminal of the daemon's to show).
        else if (dialog && !adopted) openTerminal()
      }
      // What was sent goes; text written while it was in flight stays. The saved draft too, directly: a composer
      // unmounted meanwhile (another tab opened) runs no updater.
      const left = (cur: string) => {
        const now = cur.trimStart()
        return now.startsWith(typed) ? now.slice(typed.length).trimStart() : cur
      }
      saveDraft(host.info.id, agentId, left(loadDraft(host.info.id, agentId)))
      setText(left)
      // Only the files sent go: one added while the prompt was in flight stays for the next.
      const gone = new Set(sent.map((i) => i.key))
      setImages((cur) => cur.filter((i) => !gone.has(i.key)))
      onSent()
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  async function stop() {
    // One at a time: a second Esc at an agent that already stopped would open Claude's rewind menu.
    if (stopRef.current) return
    stopRef.current = true
    setStopping(true)
    setError('')
    try {
      const res = await interruptAgent(host.client, agentId)
      if (!res.stopped) setError("Sent Esc, but it hasn't stopped yet: look at its terminal.")
    } catch (e) {
      setError(say(e))
    } finally {
      stopRef.current = false
      setStopping(false)
    }
  }
  /** Up in an empty box takes back the newest queued prompt to edit, as Claude Code's Up arrow does. */
  async function recall() {
    if (recallRef.current) return
    recallRef.current = true
    setError('')
    try {
      const res = await withdrawPrompt(host.client, agentId)
      const p = res.prompt
      if (p) {
        host.store.setState(dropPrompt(agentId, p.id))
        // Never over what was typed while the call was out.
        setText((cur) => (cur.trim() ? `${cur.replace(/\s+$/, '')}\n\n${p.text}` : p.text))
      }
    } catch (e) {
      setError(say(e))
    } finally {
      recallRef.current = false
    }
  }
  return (
    <form
      aria-label="Prompt"
      className="flex shrink-0 flex-col gap-1.5"
      onSubmit={(e) => {
        e.preventDefault()
        void send(undefined, nowFirst, true)
      }}
    >
      {atPrompt && !why && !cardShown && (
        <p role="status" className="flex items-center gap-2 text-xs text-state-needs">
          It is waiting at a prompt in its terminal: answer it there. What you send now waits until then.
          {!adopted && <Button type="button" size="sm" variant="outline" onClick={openTerminal}>Open the terminal</Button>}
        </p>
      )}
      {/* One box, as claude.ai and Gemini draw it: the field above, a toolbar under it inside the same border. */}
      {/* It lifts a little and takes a wash of the project's hue while it has the focus. */}
      <div className="flex flex-col rounded-xl border border-input bg-surface transition-[translate,box-shadow] duration-150 focus-within:-translate-y-px focus-within:bg-linear-to-b focus-within:from-identity/8 focus-within:to-surface focus-within:shadow-md focus-within:ring-2 focus-within:ring-identity motion-reduce:transition-none motion-reduce:focus-within:translate-y-0">
        {images.length > 0 && (
          // One row that scrolls sideways, so any number of files costs the field one thumbnail's height, never its room.
          <ul aria-label="Attachments" className="flex shrink-0 gap-2 overflow-x-auto px-3 pt-2.5 pb-1">
            {images.map((i) => (
              <li key={i.key} className="relative shrink-0">
                {i.url ? <img src={i.url} alt={i.name} className={cn('size-10 rounded-md border object-cover', !i.path && 'opacity-50')} /> : <span title={i.name} className={cn('flex h-10 max-w-44 items-center gap-1.5 rounded-md border bg-muted/40 px-2 text-xs', !i.path && 'opacity-50')}><FileText className="size-4 shrink-0" /><span className="truncate">{i.name}</span></span>}
                <button type="button" aria-label={`Remove ${i.name}`} onClick={() => setImages((cur) => cur.filter((x) => x.key !== i.key))} className="absolute -top-1.5 -right-1.5 grid size-5 place-items-center rounded-full border bg-popover outline-none hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring">
                  <X className="size-3" />
                </button>
              </li>
            ))}
          </ul>
        )}
        <MarkdownField
          aria-label="Prompt"
          data-composer=""
          className="shrink-0 rounded-b-none border-0 bg-transparent px-3 py-2.5 text-sm shadow-none focus-visible:ring-0"
          value={text}
          disabled={!!why}
          ref={fieldRef}
          {...assist.field}
          title={assist.suggestion ? 'Tab takes the suggestion, Esc drops it' : undefined}
          placeholder={assist.suggestion ? assist.suggestion : why ? '' : working ? `Write to the agent: ${nowFirst ? `Enter sends now, ${mod}+Enter waits for its turn.` : `sent when its turn ends${canSendNow ? `, ${mod}+Enter sends now` : ''}.`}${canStop ? ' Esc stops it.' : ''}` : 'Write to the agent. Enter sends, Shift+Enter adds a line.'}
          onValueChange={setText}
          onSend={() => void send(undefined, nowFirst, true)}
          onSendNow={canSendNow ? () => void send(undefined, !nowFirst) : undefined}
          onPaste={(e) => {
            const files = pastedFiles(e.clipboardData)
            if (files.length === 0 || noImages) return
            e.preventDefault()
            void attach(files)
          }}
          onKeyDown={(e) => {
            if (e.nativeEvent.isComposing) return
            if (assist.onKeyDown(e)) return
            const interrupt = parseChord(keys.interrupt)
            if (interrupt && working && canStop && matches(e.nativeEvent, interrupt)) {
              e.preventDefault()
              if (!e.repeat) void stop() // a held key fires once
              return
            }
            // At an idle agent with nothing written, the interrupt key twice opens Rewind, as Esc Esc does in Claude Code.
            if (interrupt && agent.state === AgentState.IDLE && !text && !rewindUnsupported(agent.kind) && !adopted && matches(e.nativeEvent, interrupt) && !e.repeat) {
              const now = Date.now()
              if (now - lastEsc.current < 600) {
                e.preventDefault()
                lastEsc.current = 0
                app.openRewind({ hostId: host.info.id, agentId })
              } else lastEsc.current = now
              return
            }
            const back = parseChord(keys.recall)
            if (back && !text && hasQueue && matches(e.nativeEvent, back)) {
              e.preventDefault()
              if (!e.repeat) void recall()
            }
          }}
        />
        <input
          ref={fileInput}
          type="file"
          multiple
          hidden
          onChange={(e) => {
            const files = [...(e.target.files ?? [])]
            e.target.value = ''
            void attach(files)
          }}
        />
        <div role="toolbar" aria-label="Prompt tools" className="flex items-center gap-1 px-2 pb-2">
          <Tip side="top" label={noImages || 'Attach a file or an image (or paste or drop one)'}>
            <Button type="button" size="icon" variant="ghost" className="size-8" aria-label="Attach a file" disabled={!!why || !!noImages} onClick={() => fileInput.current?.click()}>
              <Paperclip />
            </Button>
          </Tip>
          <ModelPicker host={host} agent={agent} disabled={readOnly || gone || adopted} />
          <LaunchOptions kind={agent.kind} value={agent.launchArgs} applyLabel="Restart with these" note="The agent restarts in the same conversation with these arguments." disabled={readOnly || gone || adopted} onApply={async (args) => void (await switchAgent(host.client, agent.id, { launch: args }))} />
          <DictationLanguage host={host} agent={agent} disabled={readOnly || gone} />
          <span className="flex-1" />
          <ContextMeter host={host} agent={agent} active={active} />
          {working && canStop && !why && (
            <Button type="button" size="sm" variant="outline" disabled={stopping} aria-label="Stop the agent" title={`Interrupt its turn${keys.interrupt ? ` (${keys.interrupt})` : ''}`} onClick={() => void stop()}>
              <Square /> Stop
            </Button>
          )}
          {canSendNow && !why && (
            nowFirst ? (
              <Button type="button" size="sm" variant="outline" aria-label="Queue" title={`Send when its turn ends (${mod}+Enter)`} disabled={busy || uploading || (!text.trim() && !images.some((i) => i.path))} onClick={() => void send(undefined, false)}>
                <Clock /> Queue
              </Button>
            ) : (
              <Button type="button" size="sm" variant="outline" aria-label="Send now" title={`Send ahead of its turn: ${sendNowEffect(agent.kind)} (${mod}+Enter)`} disabled={busy || uploading || (!text.trim() && !images.some((i) => i.path))} onClick={() => void send(undefined, true)}>
                <Zap /> Send now
              </Button>
            )
          )}
          {/* Send shows once there is something to send; the mic beside it is always there. */}
          {(text.trim() || images.some((i) => i.path)) && (
            <Button type="submit" size="sm" title={nowFirst ? `Send now: ${sendNowEffect(agent.kind)} (Enter)` : undefined} disabled={!!why || busy || uploading}>
              {nowFirst ? <Zap /> : <Send />} {working && !nowFirst ? 'Queue' : 'Send'}
            </Button>
          )}
          <VoiceButton host={host} agentId={agent.id} runId={agent.runId} disabled={!!why || readOnly || gone} onText={(t) => setText((cur) => (cur && !/\s$/.test(cur) ? `${cur} ${t}` : cur + t))} />
        </div>
      </div>
      {assist.popup}
      <ConfirmDialog
        open={!!confirming}
        onOpenChange={(o) => !o && setConfirming('')}
        title="Send this command?"
        description={`${confirming.split(/\s/)[0]} ends or signs out of ${agent.name}'s session. Its terminal closes; you can resume it from its menu.`}
        action="Send"
        run={async () => {
          await send(confirming, confirmingNow)
        }}
      />
      {why && (
        <div className="flex items-center justify-between gap-2">
          <p className="text-xs text-muted-foreground">{why}</p>
          {!readOnly && replacedBy && run && <Button type="button" size="sm" variant="outline" disabled={busy} onClick={() => { setBusy(true); void giveBack(app, host, run).finally(() => setBusy(false)) }}>Give it back</Button>}
          {!readOnly && !replacedBy && stopped(agent) && !agent.archived && (
            <Button type="button" size="sm" variant="outline" disabled={busy} onClick={() => { setBusy(true); void resume(app, host.info.id, agent).finally(() => setBusy(false)) }}>Resume</Button>
          )}
        </div>
      )}
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
    </form>
  )
}

/** When it was said (always, muted, on the row the actions use) and, on hover or focus of a prompt or a reply, copy and quote into the composer. */
function BlockActions({ agentId, text, at, align }: { agentId: string; text: string; at: number; align: 'start' | 'end' }) {
  const app = useApp()
  const now = useNow(30_000)
  const [copied, setCopied] = useState(false)
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  // Copied only once the write took (it fails when the window lost the focus, or without a clipboard).
  const copy = () =>
    navigator.clipboard?.writeText(text).then(
      () => {
        setCopied(true)
        clearTimeout(timer.current)
        timer.current = setTimeout(() => setCopied(false), 1500)
      },
      () => {
        setCopied(false)
        app.notify("Couldn't copy", 'error')
      },
    )
  const quote = () => app.store.setState({ composerFill: { agentId, text: `${text.split('\n').map((l) => `> ${l}`).join('\n')}\n\n` } })
  return (
    <div className={cn('flex h-6 items-center gap-0.5 text-xs text-muted-foreground', align === 'end' && 'justify-end')}>
      {at > 0 && <time dateTime={new Date(at).toISOString()} title={new Date(at).toLocaleString()} className="px-1 tabular-nums">{messageTime(at, now)}</time>}
      <div className="flex items-center gap-0.5 opacity-0 transition-opacity coarse:opacity-100 group-hover:opacity-100 group-focus-within:opacity-100 motion-reduce:transition-none">
        <Tip label={copied ? 'Copied' : 'Copy'}>
          <button
            type="button"
            aria-label="Copy"
            onClick={() => void copy()}
            className="grid size-6 place-items-center rounded outline-none hover:bg-muted hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
          >
            {copied ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}
          </button>
        </Tip>
        <Tip label="Quote in a reply">
          <button type="button" aria-label="Quote in a reply" onClick={quote} className="grid size-6 place-items-center rounded outline-none hover:bg-muted hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring">
            <Quote className="size-3.5" />
          </button>
        </Tip>
      </div>
    </div>
  )
}

/** A prompt as the user's bubble: its attachments (cached thumbnail, or fetched lazily from the host via GetAttachment, else the file's name), then its text. */
function UserBody({ body, host, agentId }: { body: string; host: HostRuntime; agentId: string }) {
  const { paths, text } = splitImages(body)
  const [loaded, setLoaded] = useState<Record<string, string>>({})
  const pathsKey = paths.join('\0')
  useEffect(() => {
    let alive = true
    for (const p of paths) {
      if (!isImagePath(p) || thumbs.get(p)) continue
      void fetchThumb(host.client, agentId, p).then((url) => {
        if (!alive || !url) return
        setLoaded((cur) => (cur[p] === url ? cur : { ...cur, [p]: url }))
      })
    }
    return () => {
      alive = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- pathsKey tracks paths by value
  }, [host, agentId, pathsKey])
  return (
    <>
      {paths.length > 0 && (
        <ul aria-label="Attachments" className="mb-1 flex flex-wrap justify-end gap-1.5">
          {paths.map((p, n) => {
            const name = p.split(/[\\/]/).pop() ?? p
            const url = thumbs.get(p) || loaded[p]
            return (
              <li key={`${n}-${p}`} title={p}>
                {url ? <img src={url} alt={name} className="max-h-40 max-w-60 rounded-md border object-contain" /> : <span className="inline-flex items-center gap-1 rounded-md border px-2 py-1 text-xs text-muted-foreground">{isImagePath(p) ? <Paperclip className="size-3.5" /> : <FileText className="size-3.5" />}{name}</span>}
              </li>
            )
          })}
        </ul>
      )}
      {text && (
        <div className="rounded-lg border border-identity/25 bg-identity/12 px-3 py-2">
          <Markdown breaks className="text-[15px] leading-relaxed">{text}</Markdown>
        </div>
      )}
    </>
  )
}

const ChatBlock = memo(ChatBlockView, (a, b) => a.host === b.host && a.agentId === b.agentId && a.running === b.running && a.waiting === b.waiting && sameBlock(a.block, b.block))

function ChatBlockView({ block, host, agentId, running, waiting = false }: { block: Block; host: HostRuntime; agentId: string; /** The agent is at work on this block's tools. */ running: boolean; /** The user's answer to this block's question is what the agent waits on. */ waiting?: boolean }) {
  switch (block.kind) {
    case 'user': {
      return (
        <div className="group ml-auto flex w-fit max-w-[min(85%,72ch)] flex-col items-end" data-kind="user">
          <UserBody body={block.entry.text} host={host} agentId={agentId} />
          {block.entry.truncated && <p className="text-xs text-muted-foreground">… cut here</p>}
          <BlockActions agentId={agentId} text={block.entry.text} at={block.at} align="end" />
        </div>
      )
    }
    case 'mesh':
      return (
        <p className="text-center text-xs text-muted-foreground" data-kind="mesh">
          {doorbellLine(block.entry.text) ?? `From the mesh: ${block.entry.text.replace(/^📬\s*\[mesh\]\s*/, '')}`}
        </p>
      )
    case 'assistant':
      return (
        <div className="group" data-kind="assistant">
          <Markdown className="max-w-[72ch] text-[15px] leading-[1.6]">{block.entry.text}</Markdown>
          {block.entry.truncated && <p className="text-xs text-muted-foreground">… cut here</p>}
          <BlockActions agentId={agentId} text={block.entry.text} at={block.at} align="start" />
        </div>
      )
    case 'output':
      // What a command the user typed printed (`/context`, `/usage`): the CLI's own words, not the model's.
      return (
        <pre
          className={cn('max-h-64 max-w-[72ch] overflow-auto rounded-md border bg-surface px-3 py-2 font-mono text-xs whitespace-pre-wrap', block.entry.isError ? 'border-destructive text-destructive' : 'text-muted-foreground')}
          data-kind="output"
        >
          {block.entry.text}
        </pre>
      )
    case 'event':
      // What the CLI wrote into the conversation itself (a background job's notification, an interrupted turn): an
      // event, not the user's prompt.
      return (
        <p className="text-center text-xs text-muted-foreground" data-kind="event">
          {block.entry.text}
        </p>
      )
    case 'asked':
      return <AskedRow call={block.call} waiting={waiting} />
    case 'tools':
      return (
        <details className="rounded-md border bg-card text-xs" data-kind="tools">
          <summary className="flex cursor-pointer list-none items-center gap-1.5 px-2.5 py-1.5 text-muted-foreground [&::-webkit-details-marker]:hidden">
            <ChevronRight className="size-3.5 transition-transform [details[open]>summary>&]:rotate-90" />
            <span
              data-running={running || undefined}
              className={cn(running && 'animate-shimmer bg-linear-to-r from-muted-foreground via-foreground to-muted-foreground bg-size-[200%_100%] bg-clip-text text-transparent motion-reduce:animate-none motion-reduce:bg-none motion-reduce:text-muted-foreground')}
            >
              {toolsSummary(block.calls)}
            </span>
          </summary>
          <ul className="flex flex-col gap-2 border-t p-2.5">
            {block.calls.map((c) => (
              <li key={c.id}>
                <ToolCallRow call={c} />
              </li>
            ))}
          </ul>
        </details>
      )
  }
}

function ToolCallRow({ call }: { call: ToolCall }) {
  const r: TranscriptEntry | undefined = call.result
  return (
    <div className="flex flex-col gap-1">
      <p className="flex items-baseline gap-2">
        <code className="font-mono font-semibold">{call.tool}</code>
        <span className="min-w-0 truncate font-mono text-muted-foreground">{call.input}</span>
      </p>
      {r ? (
        r.text && (
          <pre className={`max-h-48 overflow-auto rounded border bg-surface p-2 font-mono text-xs whitespace-pre-wrap ${r.isError ? 'border-destructive text-destructive' : ''}`}>
            {r.text}
            {r.truncated ? '\n… cut here' : ''}
          </pre>
        )
      ) : (
        <p className="text-muted-foreground">Running…</p>
      )}
    </div>
  )
}
