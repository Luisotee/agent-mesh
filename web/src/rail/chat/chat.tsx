import { ArrowDown, ArrowLeft, ArrowRight, Clock, Ellipsis, SquareTerminal } from 'lucide-react'
import { Fragment, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { sendPromptAnyway, withdrawPrompt } from '@/actions'
import { splitImages } from '@/attachments'
import { ActionMenu } from '@/components/ui/menu'
import { Skeleton, SkeletonLines } from '@/components/ui/skeleton'
import { useApp, useAppState } from '@/context'
import { heldForLead, isLead } from '@/derive'
import { RewindWhat } from '@/gen/agentmesh/v1/chat_pb'
import { AgentWaitKind } from '@/gen/agentmesh/v1/mesh_pb'
import { AgentPhase, AgentRole, AgentState, type Agent, type Message, type QueuedPrompt } from '@/gen/agentmesh/v1/types_pb'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import type { Held } from '@/outbox'
import { dropPrompt } from '@/store'
import { ask } from '../ask'
import { leadAgents, otherRepo, type Lead, type Lists, type Project } from '../lists'
import { leadIcon, projectIcon, roleIcon, statusOf, toneStyle } from '../look'
import { chatMenu } from '../entries'
import { Action, IconButton, ModelLine } from '../parts/bits'
import { Crown, Disc, Tile } from '../parts/disc'
import { go, href, projectRoute } from '../router'
import type { HostLists } from '../use'
import { doing, leadTitle, noteLine, roleName } from '../words'
import { AskedCard, NeedCard, PromptCard } from './cards'
import { Composer } from './composer'
import { Find, finding } from './find'
import { ChatLine, GoBackCard, useRewinds, WentBack, type Prompt } from './go-back'
import { Bubble, ItemView, group } from './items'
import { say, useChat, type Chat } from './state'
import { StopCard } from './stop'
import { en, t, tn, tr } from '@/lang'

export interface Open { at: HostLists; project?: Project; lead?: Lead; agent: Agent }

const agentName = (o: Open) => (isLead(o.agent) && o.lead ? leadTitle(o.lead, o.at.lists) : (o.at.lists.views[o.agent.id]?.name ?? o.agent.name))
/** It is an older host's Operator. */
const isTheOperator = (o: Open) => !!o.lead && o.lead.run.id === o.at.lists.operator?.run.id
const iconOf = (o: Open) => (isLead(o.agent) && o.lead ? leadIcon(o.lead, o.project) : roleIcon(o.agent))


/** The chat's top on a wide window: whose chat it is, of which project, and what it runs on. */
export function ChatHead({ open: o, projects, terminal, onTerminal, extra }: { open: Open; projects: Project[]; terminal: boolean; onTerminal: () => void; extra?: React.ReactNode }) {
  const a = o.agent
  const lead = isLead(a)
  const menu = chatMenu(useApp(), o.at, a, o.lead, true)
  const repo = otherRepo(o.at.lists, a, o.lead)
  const of = repo ?? o.project
  return (
    <header style={repo && toneStyle(repo, projects)} className="@container flex items-center gap-4 border-b px-7 py-4 max-lg:px-5">
      <Disc icon={iconOf(o)} size={62} lead={lead} status={statusOf(a, o.at.lists.views[a.id], lead)} says={doing(o.at.host.store.getState(), o.at.lists, a)} />
      <div className="min-w-0 flex-1">
        {of && <a href={href(projectRoute(of))} className="flex w-fit max-w-full items-center gap-2 rounded text-sm font-bold text-tone"><Tile icon={projectIcon(of, projects)} size={20} /><span className="truncate">{of.name}</span></a>}
        <h1 className="truncate text-[23px] leading-8 font-bold tracking-tight">{agentName(o)}</h1>
        <p className="flex min-w-0 items-center gap-3 text-[13px] text-muted-foreground">
          <span className="flex shrink-0 items-center gap-1.5">{lead && <span className="relative size-3.5"><Crown size={14} /></span>}{isTheOperator(o) ? t('Operator') : roleName(a)}</span>
          <ModelLine agent={a} className="shrink-0 text-[13px]" />
          {!lead && a.branch && <span className="truncate font-mono text-xs">{a.branch}</span>}
        </p>
      </div>
      {extra}
      <IconButton icon={SquareTerminal} label={terminal ? t('Chat') : t('Terminal')} on={terminal} onClick={onTerminal} className="size-[38px]" />
      <ActionMenu align="end" entries={menu} trigger={<IconButton icon={Ellipsis} label={t("More")} className="size-[38px]" />} />
    </header>
  )
}

/** The same on a phone, with Back, and the lead's agents as a strip to go between. */
export function PhoneHead({ open: o, projects, onBack, terminal, onTerminal, extra }: { open: Open; projects: Project[]; onBack: () => void; terminal: boolean; onTerminal: () => void; extra?: React.ReactNode }) {
  const a = o.agent
  const lead = isLead(a)
  const menu = chatMenu(useApp(), o.at, a, o.lead, false)
  const team = o.lead ? leadAgents(o.lead) : []
  if (!team.some((x) => x.id === a.id)) team.push(a)
  const views = o.at.lists.views
  const repo = otherRepo(o.at.lists, a, o.lead)
  const tone = (p?: Project) => p && toneStyle(p, projects)
  const here = useRef<HTMLButtonElement>(null)
  useEffect(() => void here.current?.scrollIntoView({ block: 'nearest', inline: 'center' }), [a.id])
  return (
    <header className="shrink-0">
      <div style={tone(repo)} className="flex items-center gap-1 px-1.5 pt-1.5">
        <IconButton icon={ArrowLeft} label={t("Back")} size={24} onClick={onBack} />
        <Disc icon={iconOf(o)} size={48} lead={lead} status={statusOf(a, views[a.id], lead)} says={doing(o.at.host.store.getState(), o.at.lists, a)} />
        <div className="min-w-0 flex-1 pl-2.5">
          <h1 className="line-clamp-2 text-[16px] leading-[19px] font-bold">{agentName(o)}</h1>
          <div className="mt-0.5 flex min-w-0 items-center gap-2 text-[13px]">
            {repo && <span className="shrink-0 font-semibold text-tone">{repo.name}</span>}
            <ModelLine agent={a} className="shrink text-[13px]" />
          </div>
        </div>
        {extra}
        <IconButton icon={SquareTerminal} label={terminal ? t('Chat') : t('Terminal')} size={22} on={terminal} onClick={onTerminal} />
        <ActionMenu align="end" entries={menu} trigger={<IconButton icon={Ellipsis} label={t("More")} size={22} />} />
      </div>
      {team.length > 1 && (
        <nav aria-label={t("Its agents")} className="flex gap-1.5 overflow-x-auto overscroll-x-contain px-3 pt-2 pb-2.5 [scrollbar-width:none]">
          {team.map((x) => {
            const top = isLead(x) && x === o.lead?.agent
            const on = x.id === a.id
            return (
              // Between the agents of one lead Back does not step: it leaves the chat.
              <button key={x.id} ref={on ? here : undefined} type="button" aria-pressed={on} onClick={() => go({ at: 'agent', host: o.at.host.info.id, agent: x.id }, true)} style={tone(otherRepo(o.at.lists, x, o.lead))} className={cn('flex h-12 shrink-0 cursor-pointer items-center gap-2.5 rounded-2xl py-1 pr-4 pl-1.5 text-[14.5px]', on ? 'bg-picked font-bold' : 'font-medium text-muted-foreground')}>
                <Disc icon={top && o.lead ? leadIcon(o.lead, o.project) : roleIcon(x)} size={40} status={statusOf(x, views[x.id], top)} says={doing(o.at.host.store.getState(), o.at.lists, x)} className={cn(top && '[&>span:first-child]:bg-tone [&>span:first-child]:text-ink')} />
                {top ? t('Lead') : (views[x.id]?.name ?? x.name)}
              </button>
            )
          })}
        </nav>
      )}
    </header>
  )
}

/** What a queued message waits for, as the host says. */
const HELD: Record<string, string> = {
  working: en('Queued'), starting: en('Sent once it has started'), at_prompt: en('Sent once its prompt is answered'), limited: en('Sent once it is off its limit'), stopped: en('Sent when it runs again'),
  draft: en('Held: its terminal holds a draft'), typing: en('Held: someone is typing in its terminal'), no_box: en('Held: its terminal shows no input box'),
}
const small = 'cursor-pointer rounded font-semibold text-foreground hover:underline coarse:min-h-9 coarse:px-1.5'

/** The conversation, what waits in it, and the message box. */
export function ChatBody({ open: o, active }: { open: Open; active: boolean }) {
  const app = useApp()
  const host = o.at.host
  const a = o.agent
  const lists = o.at.lists
  const c = useChat(host, a.id, active)
  const lead = isLead(a) && !a.plain
  const rows = useMemo(() => group(c.items.filter((i) => !(i.kind === 'message' && c.open.has(i.message.id)))), [c.items, c.open])
  const asked = c.items.flatMap((i) => (i.kind === 'message' && c.open.has(i.message.id) ? [i.message] : []))
  const toTerminal = () => go({ at: 'agent', host: host.info.id, agent: a.id, view: 'terminal' })
  // A new question longer than the page shows from its first line, not its last.
  const asks = [...c.prompts.map((p) => p.id), ...asked.map((m) => m.id)].join(' ')
  useLayoutEffect(() => {
    const box = c.scroller.current
    const card = asks && box?.querySelector('[data-need]')
    if (box && card && card.getBoundingClientRect().top < box.getBoundingClientRect().top + 12) box.scrollTop += card.getBoundingClientRect().top - box.getBoundingClientRect().top - 12
  }, [asks, c.scroller, c.loaded])
  const who = { name: isTheOperator(o) && lead ? t('Operator') : roleName(a), mark: <Disc icon={iconOf(o)} size={38} lead={isLead(a)} className="-ml-1.5 self-start" /> }
  const searched = finding((s) => s.agent === a.id)
  const canGoBack = !c.readOnly && a.adoptedPid === 0
  const goBack = useAppState((s) => (s.goBack?.hostId === host.info.id && s.goBack.agentId === a.id ? s.goBack : undefined))
  const prompts = c.blocks.filter((b): b is Prompt => b.kind === 'user' && !b.entry.midTurn)
  const chosen = canGoBack && goBack?.entry ? prompts.find((b) => b.entry.id === goBack.entry) : undefined
  // Opened from the keyboard or the menu it names no message: it takes the user's last, and stays on it.
  useEffect(() => {
    if (!goBack || chosen || !c.loaded) return
    const last = canGoBack && !goBack.entry ? prompts[prompts.length - 1] : undefined
    if (last) {
      app.setGoBack({ ...goBack, entry: last.entry.id })
      return
    }
    app.setGoBack(undefined)
    if (canGoBack && !goBack.entry) app.notify(t('There is no message of yours to go back to'))
  })
  const talks = goBack?.what !== RewindWhat.FILES
  // Where the chat would be taken back to, and what would go: all but gone already.
  const chosenRow = chosen ? rows.findIndex((r) => r.id === chosen.id) : -1
  const fading = cn('transition-opacity duration-200 ease-[cubic-bezier(0.23,1,0.32,1)] motion-reduce:transition-none', goBack?.keyboard && 'duration-0')
  const { scroller, reveal } = c
  useEffect(() => {
    if (!chosen?.id) return
    reveal()
    const frame = requestAnimationFrame(() => scroller.current?.querySelector(`[data-row~="${CSS.escape(chosen.id)}"]`)?.scrollIntoView({ block: 'center' }))
    return () => cancelAnimationFrame(frame)
  }, [chosen?.id, reveal, scroller])
  // Left for another chat, it closes: nobody comes back to a card they forgot.
  useEffect(() => () => {
    if (app.store.getState().goBack?.agentId === a.id) app.setGoBack(undefined)
  }, [app, a.id])
  const { went, load: readRewinds } = useRewinds(host, a.id, a.sessionId, active)
  // The line stands before what was said after it went back.
  const wentAt = went?.time ? Number(went.time.seconds) * 1000 : 0
  const wentRow = went ? rows.findIndex((r) => r.kind !== 'quiet' && 'at' in r && r.at > wentAt) : -1
  const wentLine = went && <WentBack key={went.id} host={host} rewind={went} onDone={() => (readRewinds(), void c.sync())} />
  const openBack = (entry: string) => app.setGoBack({ hostId: host.info.id, agentId: a.id, entry, what: app.store.getState().goBack?.what ?? RewindWhat.CONVERSATION, keyboard: false })
  return (
    <section aria-label={t("Chat")} className="relative flex min-h-0 flex-1 flex-col" hidden={!active} {...c.drop}>
      {c.dragging && <div role="status" className="pointer-events-none absolute inset-3 z-10 grid place-items-center rounded-2xl border-2 border-dashed border-tone bg-background/85 text-lg font-bold">{t('Drop files to attach')}</div>}
      <div className="relative flex min-h-0 flex-1 flex-col">
        {searched && active && <Find items={c.items} scroller={c.scroller} more={c.loaded && !c.transcript.atStart} onMore={() => void c.loadEarlier()} reveal={c.reveal} />}
        <div ref={c.scroller} data-testid="chat" onScroll={(e) => c.onScroll(e.currentTarget)} className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
          <div className="mx-auto flex min-h-full max-w-[836px] flex-col justify-end gap-5 px-4 py-5 md:justify-start md:px-7">
            {!c.transcript.supported && <NoRecord onOpen={toTerminal} />}
            {c.transcript.supported && !c.loaded && !c.error && (
              <div role="status" aria-label={t("Loading the conversation")} className="flex flex-col gap-5"><Skeleton className="h-10 w-1/2 self-end rounded-2xl" /><SkeletonLines lines={3} className="w-5/6" /><Skeleton className="h-10 w-1/3 self-end rounded-2xl" /></div>
            )}
            {c.error && <p role="alert" className="flex items-center gap-3 text-sm text-destructive"><span className="flex-1">{t('Couldn’t read the conversation: {error}', { error: c.error })}</span><Action onClick={() => void c.sync()}>{t('Try again')}</Action></p>}
            {(c.hidden > 0 || (c.loaded && c.transcript.supported && !c.transcript.atStart)) && <Action className="self-center" disabled={c.earlierBusy} onClick={() => void c.earlier()}>{c.earlierBusy ? t('Loading') : t('Earlier messages')}</Action>}
            {c.messageLoad === 'failed' && <p role="alert" className="flex items-center gap-3 text-sm text-destructive"><span className="flex-1">{t('Couldn’t read its messages.')}</span><Action onClick={() => host.loadMessages(a.runId, true)}>{t('Try again')}</Action></p>}
            {rows.length > 0 && (
              <ol aria-label={t("Conversation")} className="flex flex-col gap-5">
                {rows.map((i, n) => (
                  <Fragment key={i.id}>
                    {n === wentRow && <li>{wentLine}</li>}
                    {n === chosenRow && <li><ChatLine><span className="text-[13px] font-bold text-tone">{talks ? t('You’ll be back here') : t('Files go back to here')}</span></ChatLine></li>}
                    <li data-row={i.kind === 'quiet' ? i.items.map((x) => x.id).join(' ') : i.id} className={cn('rounded-xl data-found:outline-2 data-found:outline-offset-6 data-found:outline-tone', fading, talks && chosenRow >= 0 && n > chosenRow && 'opacity-28')}>
                      <ItemView item={i} host={host} agentId={a.id} lists={lists} who={who} running={c.working && i.kind === 'quiet' && i.items.some((x) => x === c.lastTools)} waiting={i.kind === 'asked' && i.call.toolUseId !== '' && c.prompts.some((p) => p.toolUseId === i.call.toolUseId)} onBack={canGoBack ? openBack : undefined} chosen={n === chosenRow} />
                    </li>
                  </Fragment>
                ))}
              </ol>
            )}
            {c.loaded && c.transcript.supported && rows.length === 0 && c.prompts.length === 0 && c.sending.length === 0 && <p className="my-auto py-10 text-center text-muted-foreground">{t('Nothing said yet.')}</p>}
            {wentRow < 0 && wentLine}
            <div className={cn('contents', chosen && talks && '*:opacity-28')}><Tail open={o} c={c} asked={asked} toTerminal={toTerminal} /></div>
          </div>
        </div>
        {c.away && (
          <button type="button" onClick={c.toEnd} className="absolute bottom-3 left-1/2 flex h-10 -translate-x-1/2 cursor-pointer items-center gap-2 rounded-full bg-popover px-4 text-sm font-semibold shadow-lg shadow-black/30 coarse:h-11">
            <ArrowDown aria-hidden className="size-4" /> {c.unseen > 0 ? tn('1 new', '{n} new', c.unseen) : t('To the end')}
          </button>
        )}
      </div>
      {chosen && goBack && (
        <GoBackCard key={a.id} host={host} agent={a} prompts={prompts} chosen={chosen} what={goBack.what} onWhat={(what) => app.setGoBack({ ...goBack, what })}
          onMove={(p) => app.setGoBack({ ...goBack, entry: p.entry.id, keyboard: true })}
          onClose={() => {
            app.setGoBack(undefined)
            requestAnimationFrame(c.toEnd)
          }} onDone={() => (readRewinds(), void c.sync())} openTerminal={toTerminal} />
      )}
      {/* Kept while the card is there: what is written and attached stays. */}
      <div className={chosen ? 'hidden' : 'contents'}>
        <Composer host={host} agentId={a.id} readOnly={c.readOnly} active={active} dropper={c.dropper} onSending={c.sentNow} onHold={c.holdPrompt} onSent={c.afterSend} openTerminal={toTerminal} />
      </div>
    </section>
  )
}

function NoRecord({ onOpen }: { onOpen: () => void }) {
  return <div className="m-auto flex flex-col items-center gap-3 py-10 text-center"><p>{t('Only the terminal shows this agent.')}</p><Action onClick={onOpen}>{t('Open terminal')}</Action></div>
}

/** The chat's end: what needs an answer, what is on its way, and what the agent does now. */
function Tail({ open: o, c, asked, toTerminal }: { open: Open; c: Chat; asked: Message[]; toTerminal: () => void }) {
  const host = o.at.host
  const a = o.agent
  const lists = o.at.lists
  const lead = isLead(a) && !a.plain
  const s = host.store.getState()
  // An agent under the lead that asks the user: answered here too, so nobody has to look for it.
  const under = lead && o.lead?.agent?.id === a.id ? s.permissions.filter((p) => !heldForLead(p) && p.agentId !== a.id && s.agents[p.agentId]?.runId === a.runId) : []
  const prs = s.pullRequests[a.id]?.pullRequests ?? []
  const toMerge = s.waiting.filter((w) => w.forUser && w.agentId === a.id && prs.length > 0 && !w.message)
  const words = doing(s, lists, a)
  const note = a.state === AgentState.WORKING ? (lead && o.lead?.run.headline) || noteLine(a.stateDetail) : ''
  const working = statusOf(a, lists.views[a.id], lead).working && a.state !== AgentState.IDLE
  // A lead that waits: what its agents are at, from its own chat.
  const team = lead && a.state === AgentState.IDLE ? Object.values(s.agents).filter((x) => x.runId === a.runId && x.id !== a.id && (x.state === AgentState.WORKING || x.state === AgentState.STARTING)).sort((x, y) => x.id.localeCompare(y.id)).slice(0, 3) : []
  return (
    <div className="flex flex-col gap-4 empty:hidden">
      {asked.map((m) => <AskedCard key={m.id} host={host} message={m} readOnly={c.readOnly} planner={a.role === AgentRole.WORKER && a.phase === AgentPhase.PLANNING ? a : undefined} />)}
      {c.prompts.map((p) => <PromptCard key={p.id} host={host} prompt={p} readOnly={c.readOnly} />)}
      {under.map((p) => <PromptCard key={p.id} host={host} prompt={p} readOnly={c.readOnly} from={s.agents[p.agentId] && { agent: s.agents[p.agentId]!, lists }} />)}
      {toMerge.length > 0 && prs.filter((p) => p.state === 'open' && !p.draft).map((p) => <NeedCard key={p.url} title={t('Pull request #{number} is ready', { number: p.number })}><Action fill="need" className="self-start" onClick={() => window.platform?.openExternal(p.url)}>{t('Open on GitHub')}</Action></NeedCard>)}
      {c.wait?.kind === AgentWaitKind.DIALOG && <NeedCard title={t("Stopped at a dialog in its terminal")}><Action fill="need" className="self-start" onClick={toTerminal}>{t('Open its terminal')}</Action></NeedCard>}
      {c.loaded && <StopCard host={host} agent={a} readOnly={c.readOnly} />}
      {c.sending.map((x) => <Bubble key={x.id} host={host} agentId={a.id} body={x.body} faint />)}
      {c.heldPrompts.map((h) => <HeldRow key={h.id} host={host} agentId={a.id} h={h} c={c} />)}
      {c.queued.map((q) => <QueuedRow key={q.id} host={host} agentId={a.id} q={q} readOnly={c.readOnly} />)}
      {c.loaded && working && <p role="status" className="flex items-center gap-2.5 rounded-[14px] bg-soft px-4 py-3 text-[14px] text-muted-foreground md:ml-[45px]"><SquareTerminal aria-hidden className="size-4 shrink-0" /><span className="min-w-0 truncate">{note || tr(words)}</span></p>}
      {c.loaded && team.map((x) => (
        <button key={x.id} type="button" onClick={() => go({ at: 'agent', host: host.info.id, agent: x.id })} className="flex cursor-pointer items-center gap-2.5 rounded-[14px] bg-soft px-4 py-3 text-left text-[14px] md:ml-[45px] coarse:min-h-11">
          <SquareTerminal aria-hidden className="size-4 shrink-0 text-muted-foreground" />
          <span className="shrink-0 font-semibold">{lists.views[x.id]?.name ?? x.name}</span>
          <span className="min-w-0 truncate text-muted-foreground">{noteLine(x.stateDetail) || tr(doing(s, lists, x))}</span>
        </button>
      ))}
      {c.loaded && !working && (a.state === AgentState.UNKNOWN || (a.state === AgentState.IDLE && !lead)) && c.prompts.length === 0 && <p role="status" className="rounded-[14px] border border-dashed px-4 py-3 text-[14px] text-muted-foreground md:ml-[45px]">{tr(words)}</p>}
    </div>
  )
}

/** Puts a message back into the box, to change it. */
function useTakeBack(agentId: string) {
  const app = useApp()
  return (body: string) => {
    const { text, paths } = splitImages(body)
    app.store.setState({ composerFill: { agentId, text, images: paths } })
  }
}

function QueuedRow({ host, agentId, q, readOnly }: { host: HostRuntime; agentId: string; q: QueuedPrompt; readOnly: boolean }) {
  const back = useTakeBack(agentId)
  const [error, setError] = useState('')
  const take = () =>
    withdrawPrompt(host.client, agentId, q.id).then(
      (r) => {
        host.store.setState(dropPrompt(agentId, q.id))
        if (r.prompt) back(r.prompt.text)
      },
      (e: unknown) => setError(say(e)),
    )
  const anyway = () =>
    ask({
      title: t('Send over the draft?'), text: t('Its terminal holds this draft: “{draft}”. Sending clears it.', { draft: q.heldText }), action: t('Send anyway'), danger: true,
      run: async () => {
        await sendPromptAnyway(host.client, agentId, q.id, q.heldText)
        host.store.setState(dropPrompt(agentId, q.id))
      },
    })
  return (
    <Bubble host={host} agentId={agentId} body={q.text} faint foot={
      <p className="flex items-center gap-3 text-[13px] text-muted-foreground">
        <span className="flex items-center gap-1.5"><Clock aria-hidden className="size-3.5" />{HELD[q.held] ? tr(HELD[q.held]!) : t('Queued')}</span>
        {!readOnly && q.held === 'draft' && q.heldText && <button type="button" className={small} onClick={anyway}>{t('Send anyway')}</button>}
        {!readOnly && <button type="button" className={small} onClick={() => void take()}>{t('Take back')}</button>}
        {error && <span role="alert" className="text-destructive">{error}</span>}
      </p>
    } />
  )
}

/** A message this browser keeps until the computer is reached again. */
function HeldRow({ host, agentId, h, c }: { host: HostRuntime; agentId: string; h: Held; c: Chat }) {
  const back = useTakeBack(agentId)
  const drop = () => c.keepHeld((cur) => cur.filter((x) => x.id !== h.id))
  return (
    <Bubble host={host} agentId={agentId} body={h.body} faint foot={
      <p className={cn('flex flex-wrap items-center justify-end gap-3 text-[13px]', h.error ? 'text-destructive' : 'text-muted-foreground')}>
        <span>{h.error ? t('Not sent: {error}', { error: h.error }) : c.online ? t('Sending') : t('Sent when {host} is back', { host: host.info.name })}</span>
        {h.error && c.online && <button type="button" className={small} onClick={() => c.keepHeld((cur) => cur.map((x) => (x.id === h.id ? { ...x, error: undefined } : x)))}>{t('Retry')}</button>}
        <button type="button" className={small} onClick={() => (back(h.body), drop())}>{t('Take back')}</button>
        <button type="button" className={small} onClick={drop}>{t('Discard')}</button>
      </p>
    } />
  )
}

/** Goes to the next thing that waits for the user; there only while something other than this waits. */
export function NextWaiting({ all, open }: { all: HostLists[]; open?: string }) {
  const next = useNextWaiting(all, open)
  if (!next) return null
  return (
    <a href={href({ at: 'agent', host: next.host, agent: next.agent })} title={t("Go to what waits for you next")} className="flex h-[38px] shrink-0 items-center gap-1.5 rounded-full bg-state-needs px-3.5 max-md:px-2.5 text-sm font-bold text-onneed transition-[filter,scale] duration-150 hover:brightness-105 active:scale-[0.97] coarse:h-10">
      <span className="max-md:sr-only @max-2xl:sr-only">{t('Next waiting')}</span>{next.count}<ArrowRight aria-hidden className="size-4 md:hidden @max-2xl:block" strokeWidth={2.6} />
    </a>
  )
}

export function useNextWaiting(all: HostLists[], open?: string): { host: string; agent: string; count: number } | undefined {
  const rows = all.flatMap((h) => [...h.lists.asking].map((agent) => ({ host: h.host.info.id, agent })))
  const others = rows.filter((r) => r.agent !== open)
  if (others.length === 0) return undefined
  const here = rows.findIndex((r) => r.agent === open)
  const next = rows.slice(here + 1).find((r) => r.agent !== open) ?? others[0]!
  return { ...next, count: others.length }
}
