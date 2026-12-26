import { Radio as BaseRadio } from '@base-ui/react/radio'
import { RadioGroup } from '@base-ui/react/radio-group'
import { Code, ConnectError } from '@connectrpc/connect'
import { ChevronDown, ChevronRight, History, SquareTerminal, TriangleAlert } from 'lucide-react'
import { useCallback, useEffect, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { interruptAgent, listRewinds, previewRewind, rewindAgent, undoRewind } from '@/actions'
import { splitImages } from '@/attachments'
import { useApp } from '@/context'
import { en, t, tn, tr } from '@/lang'
import { RewindWhat, type PreviewRewindResponse, type Rewind, type RewindFile } from '@/gen/agentmesh/v1/chat_pb'
import { AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import type { Block } from '@/transcript'
import { Action } from '../parts/bits'
import { Toggle } from '../parts/form'
import { shortName } from '../lists'
import { saidAt } from '../words'
import { say } from './state'

export type Prompt = Extract<Block, { kind: 'user' }>

const ms = (t?: { seconds: bigint; nanos: number }) => (t ? Number(t.seconds) * 1000 + Math.floor(t.nanos / 1e6) : 0)

/** A line across the chat in the project's colour. */
export function ChatLine({ children }: { children: ReactNode }) {
  const rule = <span aria-hidden className="h-[1.5px] min-w-4 flex-1 bg-tone" />
  return (
    <div className="flex w-full items-center gap-4">
      {rule}
      {children}
      {rule}
    </div>
  )
}

/** The times an agent was taken back: the last one not put back, and a way to read them again. */
export function useRewinds(host: HostRuntime, agentId: string, /** Another device's rewind shows as a new conversation. */ sessionId: string, active: boolean) {
  const [read, setRead] = useState<{ agentId: string; list: Rewind[] }>({ agentId, list: [] })
  const load = useCallback(() => {
    // A host that keeps none, or too old to, leaves the chat without the line.
    listRewinds(host.client, agentId).then((r) => setRead({ agentId, list: r.rewinds }), () => {})
  }, [host, agentId])
  useEffect(() => {
    if (active) load()
  }, [active, load, sessionId])
  const list = read.agentId === agentId ? read.list : []
  return { went: [...list].reverse().find((r) => !r.undone), load }
}

/** "You went back here", with the way back. */
export function WentBack({ host, rewind, onDone }: { host: HostRuntime; rewind: Rewind; onDone: () => void }) {
  const app = useApp()
  const [busy, setBusy] = useState(false)
  const when = saidAt(ms(rewind.time))
  const says = rewind.what === RewindWhat.FILES ? t('Files went back to before {before}, at {when}', { before: saidAt(ms(rewind.at)), when }) : t('You went back here at {when}', { when })
  // What can't come back of it, and whether anything can.
  const stuck = rewind.undoUnavailable !== ''
  async function putBack() {
    setBusy(true)
    try {
      const res = await undoRewind(host.client, rewind.agentId, rewind.id)
      if (res.left.length > 0) app.notify(t('Left as they are: {files}', { files: res.left.join(', ') }))
      onDone()
    } catch (e) {
      app.notify(say(e), 'error')
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="flex flex-col items-center gap-1 text-[13px] text-muted-foreground">
      <ChatLine>
        <span className="flex flex-wrap items-center justify-center gap-x-2.5 gap-y-1 text-center font-bold">
          <History aria-hidden className="size-4 shrink-0" />
          <span>{says}{rewind.files > 0 && ` · ${tn('{n} file', '{n} files', rewind.files)}`}</span>
          {(!stuck || rewind.files > 0) && <Action disabled={busy} onClick={() => void putBack()}>{stuck ? t('Put files back') : t('Put it back')}</Action>}
        </span>
      </ChatLine>
      {stuck && <p>{rewind.undoUnavailable}</p>}
    </div>
  )
}

type Preview = { entry: string; value?: PreviewRewindResponse; error?: string }

const Lines = ({ added, removed }: { added: number; removed: number }) => (
  <span className="flex shrink-0 gap-1.5 font-bold tabular-nums"><span className="text-state-done">+{added}</span><span className="text-destructive">−{removed}</span></span>
)

const Amber = ({ children }: { children: ReactNode }) => (
  <p className="flex items-start gap-2 text-needtx"><TriangleAlert aria-hidden className="mt-0.5 size-4 shrink-0" /><span className="min-w-0 flex-1">{children}</span></p>
)

const CHOICES = [
  [RewindWhat.CONVERSATION, en('Conversation')],
  [RewindWhat.FILES, en('Files')],
  [RewindWhat.BOTH, en('Both')],
] as const

/**
 * The card that takes the message box's place: what going back to before a message would change, and the choice. Up and
 * down move between the user's messages, Enter goes back, Escape leaves.
 */
export function GoBackCard({ host, agent, prompts, chosen, what, onWhat, onMove, onClose, onDone, openTerminal }: {
  host: HostRuntime
  agent: Agent
  /** The user's messages shown, oldest first, and the one gone back to before. */
  prompts: Prompt[]
  chosen: Prompt
  what: RewindWhat
  onWhat: (w: RewindWhat) => void
  onMove: (p: Prompt) => void
  onClose: () => void
  /** It went back: the conversation and the line are to be read again. */
  onDone: () => void
  openTerminal: () => void
}) {
  const { agents, runs } = host.store.getState()
  const team = Object.values(agents).filter((a) => a.runId === agent.runId || runs[a.runId]?.leadId === agent.id)
  const app = useApp()
  const [asked, setAsked] = useState<Preview>({ entry: '' })
  const [include, setInclude] = useState(false)
  const [listed, setListed] = useState(false)
  const [busy, setBusy] = useState(false)
  const [failed, setFailed] = useState('')
  const card = useRef<HTMLDivElement>(null)
  const entry = chosen.entry.id
  const preview = asked.entry === entry ? asked : undefined
  const p = preview?.value
  // Where the host can't say what would change, the conversation still can go back: it refuses then if not.
  const talkOk = preview !== undefined && (!p || p.conversationUnavailable === '')
  const filesOk = p !== undefined && p.filesUnavailable === ''
  const allowed = (w: RewindWhat) => (w === RewindWhat.FILES ? filesOk : w === RewindWhat.BOTH ? talkOk && filesOk : talkOk)
  const talks = what !== RewindWhat.FILES
  const files = what !== RewindWhat.CONVERSATION
  const working = !!agent.terminalId && agent.adoptedPid === 0 && [AgentState.WORKING, AgentState.UNKNOWN, AgentState.NEEDS_INPUT].includes(agent.state)

  // Focus comes to the card, and goes back to where it was.
  useEffect(() => {
    const from = document.activeElement
    card.current?.focus()
    return () => {
      if (from instanceof HTMLElement && from.isConnected) from.focus()
    }
  }, [])
  const at = chosen.entry.time
  useEffect(() => {
    setFailed('')
    // Including what was changed elsewhere is chosen for each point.
    setInclude(false)
  }, [entry])
  // Asked again once the agent did more: what would go is never older than what is shown.
  useEffect(() => {
    let live = true
    // The arrows pass over messages faster than each is worth asking about.
    const wait = setTimeout(() => {
      previewRewind(host.client, agent.id, entry, at).then(
        (value) => live && setAsked({ entry, value }),
        (e: unknown) => live && setAsked({ entry, error: say(e) }),
      )
    }, 150)
    return () => {
      live = false
      clearTimeout(wait)
    }
  }, [host, agent.id, entry, at, agent.state, prompts.length])
  useEffect(() => {
    if (preview && !allowed(what)) {
      const next = allowed(RewindWhat.FILES) ? RewindWhat.FILES : RewindWhat.CONVERSATION
      if (next !== what) onWhat(next)
    }
  })

  async function confirm() {
    if (busy || !allowed(what)) return
    setBusy(true)
    setFailed('')
    let sent = false
    // A refusal changed nothing; any other failure of the rewind itself may have stopped partway.
    const refusal = (e: unknown) => ConnectError.from(e).code === Code.FailedPrecondition
    try {
      if (working && !(await interruptAgent(host.client, agent.id)).stopped) throw new Error(t('Esc is sent, but it hasn’t stopped yet: see its terminal.'))
      sent = true
      // The host may hear of a turn's end a moment after it stopped.
      for (let tries = working ? 3 : 1; ; tries--) {
        try {
          const res = await rewindAgent(host.client, agent.id, entry, what, at, include && files ? (p?.kept.map((f) => f.path) ?? []) : [])
          const back = splitImages(res.text)
          // The message comes back into the box, to edit and send again.
          if (res.text) app.store.setState({ composerFill: { agentId: agent.id, text: back.text, images: back.paths } })
          if (res.left.length > 0) app.notify(t('Left as they are: {files}', { files: res.left.join(', ') }))
          onClose()
          onDone()
          return
        } catch (e) {
          if (tries === 1 || !refusal(e)) throw e
          await new Promise((r) => setTimeout(r, 1000))
        }
      }
    } catch (e) {
      if (!sent || refusal(e)) {
        setFailed(say(e))
        setBusy(false)
        return
      }
      // Said outside the card: its message may be gone, and "Put it back" is what the chat shows next.
      app.notify(say(e), 'error')
      onClose()
      onDone()
    }
  }

  function key(e: KeyboardEvent<HTMLDivElement>) {
    if (busy) return
    if (e.key === 'Escape') onClose()
    else if (e.defaultPrevented || (e.target as Element).closest('[role=radiogroup]')) return
    else if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
      const i = prompts.findIndex((x) => x.entry.id === entry)
      const next = prompts[i + (e.key === 'ArrowUp' ? -1 : 1)]
      if (next) onMove(next)
    } else if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      const open: RewindWhat[] = CHOICES.map(([w]) => w).filter(allowed)
      const next = open[open.indexOf(what) + (e.key === 'ArrowLeft' ? -1 : 1)]
      if (next) onWhat(next)
    } else if (e.key === 'Enter' && e.target === e.currentTarget) void confirm()
    else return
    e.preventDefault()
    e.stopPropagation()
  }

  const gone = prompts.length - prompts.findIndex((x) => x.entry.id === entry)
  const time = saidAt(chosen.at)
  const lead = !agent.parentId
  const forGood = talks && p?.conversationForGood
  return (
    <div ref={card} role="group" aria-label={t('Go back')} tabIndex={-1} onKeyDown={key} className="mx-auto w-full max-w-[836px] shrink-0 px-3 pb-3 outline-none md:px-7 md:pb-5">
      <div className="flex max-h-[60dvh] flex-col gap-3 overflow-y-auto rounded-[14px] border-[1.5px] border-tone bg-card p-4 text-sm">
        <div className="flex flex-wrap items-center justify-between gap-2.5">
          <RadioGroup aria-label={t('What goes back')} value={what} onValueChange={(w) => onWhat(w as RewindWhat)} disabled={busy} className="flex gap-0.5 rounded-[11px] bg-soft p-[3px] max-sm:w-full">
            {CHOICES.map(([w, label]) => (
              <BaseRadio.Root key={w} value={w} disabled={!allowed(w)} className="flex h-8 cursor-pointer items-center justify-center rounded-lg px-4 text-[13.5px] font-bold outline-none focus-visible:ring-2 focus-visible:ring-ring data-checked:bg-foreground data-checked:text-background data-disabled:cursor-default data-disabled:opacity-45 max-sm:flex-1 coarse:h-11">
                {tr(label)}
              </BaseRadio.Root>
            ))}
          </RadioGroup>
          <span className="text-[12.5px] text-muted-foreground">{t('Back to before your {time} message', { time })}</span>
        </div>
        {!preview && <p role="status" className="text-muted-foreground">{t('Looking at what would change…')}</p>}
        {preview?.error && <Amber>{t('What would change can’t be shown: {why}', { why: preview.error })}</Amber>}
        {p?.conversationUnavailable && (
          <div className="flex flex-wrap items-center gap-2.5">
            <p className="min-w-0 flex-1 text-muted-foreground">{t('Conversation: {why}.', { why: p.conversationUnavailable })}</p>
            <Action onClick={() => (onClose(), openTerminal())}><SquareTerminal aria-hidden />{t('Open its terminal')}</Action>
          </div>
        )}
        {p?.filesUnavailable && <Amber>{t('Files stay as they are: {why}.', { why: p.filesUnavailable })}</Amber>}
        {p && talks && (
          <p>
            <strong>{gone <= 1 ? t('Your message and the replies to it go.') : tn('{n} of your messages and the replies go.', '{n} of your messages and the replies go.', gone)}</strong>{' '}
            <span className="text-muted-foreground">{gone <= 1 ? t('It returns to the box.') : t('The {time} one returns to the box.', { time })}</span>
          </p>
        )}
        {p && files && <Files p={p} include={include} onInclude={setInclude} listed={listed} onListed={() => setListed(!listed)} lead={lead} busy={busy} />}
        {p?.approximate && files && !p.filesUnavailable && <p className="text-[12.5px] text-muted-foreground">{t('Nothing was recorded as that message was sent: files go back to how the turn before left them.')}</p>}
        {p && stays(p, files, team) && <p><strong>{t('Stays:')}</strong> <span className="text-muted-foreground">{stays(p, files, team)}</span></p>}
        {working && <p><strong>{lead ? t('This lead is working.') : t('This agent is working.')}</strong> <span className="text-muted-foreground">{t('Going back ends its turn first.')}</span></p>}
        {failed && <div role="alert"><Amber>{failed}</Amber></div>}
        <div className="flex flex-wrap items-center gap-2">
          <p className="flex min-w-0 flex-1 items-center gap-2 text-[12.5px] text-muted-foreground">
            <History aria-hidden className="size-4 shrink-0" />
            {forGood ? t('OpenCode 1 can’t bring the conversation back: only /redo in its terminal.') : t('You can put it back afterwards.')}
          </p>
          <div className="ml-auto flex gap-2">
            <button type="button" disabled={busy} onClick={onClose} className="h-9 cursor-pointer rounded-[10px] px-4 font-bold text-muted-foreground hover:text-foreground disabled:opacity-45 coarse:h-11">{t('Cancel')}</button>
            <Action fill="accent" disabled={busy || !allowed(what)} onClick={() => void confirm()}>{busy ? t('Going back…') : working ? t('Stop and go back') : t('Go back')}</Action>
          </div>
        </div>
      </div>
    </div>
  )
}

/** How many files go back, the list of them, and those kept for having changed outside the agent's turns. */
function Files({ p, include, onInclude, listed, onListed, lead, busy }: { p: PreviewRewindResponse; include: boolean; onInclude: (v: boolean) => void; listed: boolean; onListed: () => void; lead: boolean; busy: boolean }) {
  if (p.filesUnavailable) return null
  const back: RewindFile[] = include ? [...p.files, ...p.kept] : p.files
  const [first, ...rest] = p.kept
  const one = rest.length === 0
  const changed = !first ? '' : one
    ? lead ? t('{path} was also changed outside this lead’s turns.', { path: first.path }) : t('{path} was also changed outside this agent’s turns.', { path: first.path })
    : lead ? tn('{n} files were also changed outside this lead’s turns.', '{n} files were also changed outside this lead’s turns.', p.kept.length)
      : tn('{n} files were also changed outside this agent’s turns.', '{n} files were also changed outside this agent’s turns.', p.kept.length)
  const then = include ? (one ? t('It goes back too.') : t('They go back too.')) : one ? t('It is kept as it is.') : t('They are kept as they are.')
  return (
    <>
      {back.length === 0 ? (
        <p className="text-muted-foreground">{t('No file changed since then.')}</p>
      ) : (
        <div>
          <button type="button" aria-expanded={listed} onClick={onListed} className="flex min-h-8 cursor-pointer items-center gap-2.5 rounded-lg font-bold coarse:min-h-11">
            {tn('{n} file goes back', '{n} files go back', back.length)}
            <Lines added={back.reduce((n, f) => n + f.added, 0)} removed={back.reduce((n, f) => n + f.removed, 0)} />
            {listed ? <ChevronDown aria-hidden className="size-4 text-muted-foreground" /> : <ChevronRight aria-hidden className="size-4 text-muted-foreground" />}
          </button>
          {listed && (
            <ul aria-label={t('Files that go back')} className="mt-1 max-h-40 overflow-y-auto font-mono text-[12.5px]">
              {back.map((f) => (
                <li key={f.path} className="flex items-baseline gap-3">
                  <span className="min-w-0 flex-1 truncate" title={f.path}>{f.created ? t('{path} (removed)', { path: f.path }) : f.deleted ? t('{path} (brought back)', { path: f.path }) : f.path}</span>
                  {f.binary ? <span className="text-muted-foreground">{t('binary')}</span> : <Lines added={f.added} removed={f.removed} />}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
      {first && (
        <div className="flex items-center gap-2.5 rounded-[10px] bg-needbg px-3 py-2 text-needtx">
          <TriangleAlert aria-hidden className="size-4 shrink-0" />
          <span className="min-w-0 flex-1 break-words" title={p.kept.map((f) => f.path).join('\n')}>
            {changed} {then}
          </span>
          <label className="flex shrink-0 cursor-pointer items-center gap-2 text-[13px]">{t('Include')}<Toggle aria-label={t('Include')} on={include} onChange={onInclude} disabled={busy} /></label>
        </div>
      )}
    </>
  )
}

/** What going back leaves as it is. */
function stays(p: PreviewRewindResponse, files: boolean, agents: Agent[]): string {
  // The host answers with agent names: they are said as the lists say them, each once.
  const said = (names: string[]) => names.map((n) => { const a = agents.find((x) => x.name === n); return a ? shortName(a) : n }).join(', ')
  const sentTo = p.sentTo.filter((n) => !p.workers.includes(n))
  const out: string[] = []
  if (p.commits > 0) {
    out.push(p.commitsPushed > 0
      ? tn('{n} commit ({pushed} pushed)', '{n} commits ({pushed} pushed)', p.commits, { pushed: p.commitsPushed })
      : tn('{n} commit', '{n} commits', p.commits))
  }
  if (sentTo.length > 0) out.push(t('what it sent to {names}', { names: said(sentTo) }))
  if (p.workers.length > 0) out.push(t('the workers it started ({names})', { names: said(p.workers) }))
  if (files) out.push(t('ignored files such as .env'))
  return out.length > 0 ? `${out.join(', ')}.` : ''
}
