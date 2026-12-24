import { ChevronDown, ChevronRight, GitPullRequest, GitPullRequestDraft } from 'lucide-react'
import { useEffect, useState, type ReactNode } from 'react'
import { getCost, listBacklog, removeBacklogItem, requestBacklogStart } from '@/actions'
import { Skeleton } from '@/components/ui/skeleton'
import { VendorIcon } from '@/components/vendor-icon'
import { heldForLead, repoName } from '@/derive'
import type { GetCostResponse } from '@/gen/agentmesh/v1/report_pb'
import type { BacklogItem, OverviewPR, RunOverview } from '@/gen/agentmesh/v1/mesh_pb'
import { AgentPhase } from '@/gen/agentmesh/v1/types_pb'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { pipelineOf, type PipelineRow } from '@/pipeline'
import { planLines, ROLE_NAME } from '@/run-summary'
import { tokens } from '@/usage'
import { vendorOfKind } from '@/vendor'
import { useRunOverview } from '@/use-run-overview'
import { ask } from '../ask'
import { say } from '../chat/state'
import { isAlive, type Lead } from '../lists'
import { useReadOnly } from '../pages/kit'
import { href } from '../router'
import { useHost, type HostLists } from '../use'
import { doing, lastWord } from '../words'
import { Nothing, Steps } from './parts'

const FIRST = 4
const STEP = 10

/** The run at a glance: its tasks, its pull requests, and the tokens it used. */
export function Overview({ at, lead }: { at: HostLists; lead: Lead }) {
  const { overview: o, error } = useRunOverview(at.host, lead.run.id)
  if (!o) return error ? <Nothing>The run couldn’t be read: {error}</Nothing> : <Lines n={4} />
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto overscroll-contain">
      {error && <p role="alert" className="text-[13px] text-state-needs">{error}</p>}
      <Tasks at={at} lead={lead} o={o} />
      <Backlog host={at.host} runId={lead.run.id} />
      <hr className="border-foreground/15" />
      <Pulls o={o} />
      <hr className="border-foreground/15" />
      <Used host={at.host} runId={lead.run.id} />
    </div>
  )
}

const Lines = ({ n }: { n: number }) => <div role="status" aria-label="Loading" className="flex flex-col gap-4">{Array.from({ length: n }, (_, i) => <Skeleton key={i} className="h-9 rounded-lg" />)}</div>

const Part = ({ title, note, children }: { title: string; note?: string; children: ReactNode }) => (
  <section className="flex flex-col gap-3">
    <h3 className="flex justify-between text-sm font-bold">{title}<span className="text-[13px] font-normal text-muted-foreground">{note}</span></h3>
    {children}
  </section>
)

/** What is over, folded behind its count, a few at a time. */
function Fold<T>({ words, list, children }: { words: string; list: T[]; children: (item: T) => ReactNode }) {
  const [shown, setShown] = useState(0)
  const Chevron = shown > 0 ? ChevronDown : ChevronRight
  return (
    <div>
      <button type="button" aria-expanded={shown > 0} onClick={() => setShown(shown > 0 ? 0 : FIRST)} className="flex h-7 w-full cursor-pointer items-center gap-1.5 text-[13.5px] font-semibold text-muted-foreground hover:text-foreground coarse:h-11">
        <Chevron aria-hidden className="size-[15px]" />{words}
      </button>
      {shown > 0 && (
        <ul className="flex flex-col gap-0.5 pl-[22px]">
          {list.slice(0, shown).map(children)}
          {list.length > shown && <li><button type="button" onClick={() => setShown(shown + STEP)} className="h-7 cursor-pointer text-[13px] font-semibold text-muted-foreground hover:text-foreground coarse:h-11">{list.length - shown} more</button></li>}
        </ul>
      )}
    </div>
  )
}
const Old = ({ title, note, to }: { title: string; note: string; to?: string }) => {
  const row = 'flex h-[26px] items-center gap-2 text-[13px] coarse:h-11'
  const body = <><span className="min-w-0 flex-1 truncate">{title}</span><span className="shrink-0 text-[12.5px] text-muted-foreground">{note}</span></>
  return <li>{to ? <a href={to} {...(to.startsWith('#') ? {} : { target: '_blank', rel: 'noreferrer' })} className={cn(row, 'hover:underline')}>{body}</a> : <span className={row}>{body}</span>}</li>
}

interface Job extends PipelineRow { over: boolean }

/** The run's tasks: a worker with a prompt held for the user waits for them, and one whose process ended is over, though the overview may say neither. */
function tasksOf(at: HostLists, lead: Lead, o: RunOverview): Job[] {
  const s = at.host.store.getState()
  const { rows, recent } = pipelineOf(o, lead.agent?.repo ?? '', (id) => s.agents[id] && doing(s, at.lists, s.agents[id]), (id) => at.lists.views[id]?.rests)
  // A planner whose plan another agent builds has no task of its own: that one's is its task.
  const builds = (id: string) => !(s.agents[id]?.phase === AgentPhase.PLANNING && s.agents[s.agents[id].executorId])
  const jobs = rows.filter((r) => builds(r.agentId)).map((r): Job => {
    const a = s.agents[r.agentId]
    const prompt = s.permissions.find((p) => p.agentId === r.agentId && !heldForLead(p))
    const needs = r.needs || !!prompt
    if (needs) {
      const ask = o.needsYou.find((w) => w.forUser && w.agentId === r.agentId)
      return { ...r, needs, word: 'Needs you', doing: ask?.message?.body || ask?.detail || prompt?.questions[0]?.question || (prompt && [prompt.tool, prompt.summary].filter(Boolean).join(': ')) || r.doing, rank: 0, over: false }
    }
    if (a && !isAlive(a) && !a.pendingReopen) return { ...r, word: lastWord(s, at.lists, a)[0], over: true }
    return { ...r, over: r.kind === 'work' && r.tone === 'done' }
  })
  jobs.sort((a, b) => Number(a.over) - Number(b.over) || a.rank - b.rank)
  // A worker's earlier merged pull request is not a second task beside its own row.
  const merged = recent.filter((m) => !jobs.some((j) => j.agentId === m.agentId)).map((m): Job => ({ agentId: m.agentId, title: m.title, about: '', kind: 'change', steps: [], at: 5, tone: 'merged', word: 'Merged', doing: '', needs: false, rank: 5, over: true, pr: { number: m.number, url: m.url } as PipelineRow['pr'] }))
  return [...jobs, ...merged]
}

function Tasks({ at, lead, o }: { at: HostLists; lead: Lead; o: RunOverview }) {
  const id = at.host.info.id
  const all = tasksOf(at, lead, o)
  const open = all.filter((t) => !t.over)
  const over = all.filter((t) => t.over)
  return (
    <Part title="Tasks" note={all.length > 0 ? `${open.length} of ${all.length} open` : ''}>
      {open.length === 0 && <Nothing>{over.length > 0 ? 'Nothing open' : 'No task yet'}</Nothing>}
      {open.map((t) => {
        const failed = t.tone === 'failed'
        const hot = failed ? 'bg-destructive' : t.needs ? 'bg-state-needs' : undefined
        return (
          <a key={t.agentId} href={href({ at: 'agent', host: id, agent: t.agentId })} title={t.about || undefined} className="-mx-2 flex flex-col gap-[7px] rounded-[10px] px-2 py-1.5 hover:bg-soft">
            <span className="flex items-baseline gap-2.5"><span className="min-w-0 flex-1 truncate text-[14.5px] font-semibold">{t.title}</span><span className={cn('shrink-0 text-[13px] font-semibold', failed ? 'text-destructive' : t.needs && 'text-state-needs')}>{t.word}</span></span>
            {t.steps.length > 0 && <Steps total={t.steps.length} done={t.at} now hot={hot} />}
            {t.doing && <span className={cn('text-[12.5px] text-muted-foreground', t.needs ? 'line-clamp-3' : 'truncate')}>{t.doing}</span>}
          </a>
        )
      })}
      {over.length > 0 && <Fold words={`${over.length} done`} list={over}>{(t) => <Old key={`${t.agentId}/${t.pr?.number}`} title={t.title} note={[t.pr && `#${t.pr.number}`, ['Failed', 'Stopped', 'At a limit'].includes(t.word) && t.word].filter(Boolean).join(' ')} to={t.agentId ? href({ at: 'agent', host: id, agent: t.agentId }) : t.pr?.url || undefined} />}</Fold>}
    </Part>
  )
}

const CHECKS: Record<string, [string, string]> = { failing: ['checks failing', 'text-destructive'], pending: ['checks running', 'text-state-needs'], pass: ['checks passed', 'text-state-done'] }
const named = (p: OverviewPR) => p.about || p.agentName

function Pulls({ o }: { o: RunOverview }) {
  const open = o.openPrs.filter((p) => p.pullRequest)
  const over = o.donePrs.filter((p) => p.pullRequest)
  const merged = over.filter((p) => p.pullRequest!.state === 'merged').length
  // The host lists no more than this many.
  const more = over.length >= 30 ? '+' : ''
  return (
    <Part title="Pull requests" note={open.length > 0 ? `${open.length} open` : ''}>
      {open.length === 0 && <Nothing>{over.length > 0 ? 'None open' : 'None yet'}</Nothing>}
      {open.map((p) => {
        const pr = p.pullRequest!
        const [word, tone] = pr.draft ? ['draft', 'text-muted-foreground'] : (CHECKS[pr.checks] ?? ['open', 'text-muted-foreground'])
        const Icon = pr.draft ? GitPullRequestDraft : GitPullRequest
        return (
          <a key={pr.url || pr.number} href={pr.url || undefined} target="_blank" rel="noreferrer" className="-mx-2 flex items-center gap-3 rounded-[10px] px-2 py-1.5 hover:bg-soft">
            <Icon aria-hidden className={cn('size-[17px] shrink-0', tone)} />
            <span className="min-w-0 flex-1"><span className="block truncate text-sm font-semibold">{named(p)}</span><span className="block text-[12.5px] text-muted-foreground">#{pr.number}, {word}{pr.held && ', held by you'}</span></span>
          </a>
        )
      })}
      {over.length > 0 && <Fold words={[merged > 0 && `${merged}${more} merged`, over.length > merged && `${over.length - merged}${merged === 0 ? more : ''} closed`].filter(Boolean).join(', ')} list={over}>{(p) => <Old key={p.pullRequest!.url || p.pullRequest!.number} title={named(p)} note={`#${p.pullRequest!.number}`} to={p.pullRequest!.url || undefined} />}</Fold>}
    </Part>
  )
}

/** The run's tokens, read again when its events move: the host adds them up at each asking, so not at every event. */
function useCost(host: HostRuntime, runId: string) {
  const epoch = useHost(host, (s) => s.runEpoch[runId] ?? 0)
  const [state, setState] = useState<{ cost?: GetCostResponse; error?: string }>({})
  const read = !!state.cost
  useEffect(() => {
    let alive = true
    const t = setTimeout(() => getCost(host.client, { runId }).then((cost) => alive && setState({ cost }), (e: unknown) => alive && setState((s) => ({ ...s, error: say(e) }))), read ? 4000 : 0)
    return () => {
      alive = false
      clearTimeout(t)
    }
    // What was read only picks the pause.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [host, runId, epoch])
  return state
}

function Used({ host, runId }: { host: HostRuntime; runId: string }) {
  const { cost, error } = useCost(host, runId)
  const [open, setOpen] = useState('')
  const plans = planLines(cost?.plans ?? [])
  const all = plans.reduce((n, p) => n + Number(p.tokens), 0)
  const most = Math.max(1, ...plans.map((p) => Number(p.tokens)))
  return (
    <Part title="Tokens used" note={all > 0 ? `${plans.some((p) => p.tokensText.startsWith('≈')) ? '≈ ' : ''}${tokens(all)}` : ''}>
      {error && <p role="alert" className="text-[13px] text-state-needs">The tokens couldn’t be read: {error}</p>}
      {!cost && !error && <Lines n={2} />}
      {cost && plans.length === 0 && <Nothing>Nothing counted yet</Nothing>}
      {plans.map((p) => (
        <div key={p.plan}>
          <button type="button" aria-expanded={open === p.plan} title={open === p.plan ? undefined : p.percentNote} onClick={() => setOpen(open === p.plan ? '' : p.plan)} className="flex h-[30px] w-full cursor-pointer items-center gap-2.5 text-left coarse:h-11">
            <VendorIcon decorative kind={p.plan.startsWith('opencode') ? 'opencode' : p.plan} className="size-[15px]" />
            <span className="w-[104px] shrink-0 truncate text-sm font-semibold">{p.label}</span>
            <span className="flex h-[5px] flex-1 overflow-hidden rounded-full bg-track"><span className="rounded-full" style={{ width: `${(Number(p.tokens) / most) * 100}%`, background: `var(--vendor-${vendorOfKind(p.plan.startsWith('opencode') ? 'opencode' : p.plan)}, var(--foreground))` }} /></span>
            <span className="w-16 shrink-0 text-right text-[13.5px] font-semibold tabular-nums">{p.tokensText.replace(' tokens', '')}</span>
          </button>
          {open === p.plan && (
            <p className="flex flex-col pb-1.5 pl-[25px] text-[13px] text-muted-foreground">
              <span>{p.roles.map((r) => `${ROLE_NAME[r.role] ?? r.role} ${tokens(r.tokens)}`).join(', ')}</span>
              <span>{p.basis === 'none' ? p.percentNote : `${p.percentText} of its week. ${p.percentNote}`}</span>
              {p.tokensText.startsWith('≈') && <span>An estimate{p.tokensNote && `: ${p.tokensNote}`}</span>}
            </p>
          )}
        </div>
      ))}
    </Part>
  )
}

/** What the lead keeps for later: each piece can be asked for now (the lead is told, and starts it or not) or dropped. Nothing shows while nothing is held. */
function Backlog({ host, runId }: { host: HostRuntime; runId: string }) {
  const locked = useReadOnly(host)
  // The host has no event for the backlog: it is read again when the run's events move, and after a change made here.
  const epoch = useHost(host, (s) => s.runEpoch[runId] ?? 0)
  const [again, setAgain] = useState(0)
  const [items, setItems] = useState<BacklogItem[]>([])
  const [error, setError] = useState('')
  useEffect(() => {
    let alive = true
    listBacklog(host.client, runId).then((r) => alive && (setItems(r.items), setError('')), (e: unknown) => alive && setError(say(e)))
    return () => {
      alive = false
    }
  }, [host, runId, epoch, again])
  const reload = () => setAgain((n) => n + 1)
  if (items.length === 0 && !error) return null
  const button = 'cursor-pointer text-[13px] font-semibold text-muted-foreground hover:text-foreground disabled:cursor-default disabled:opacity-60 coarse:h-11'
  return (
    <>
      <hr className="border-foreground/15" />
      <Part title="Held for later" note={String(items.length || '')}>
        {error && <p role="alert" className="text-[13px] text-state-needs">The held work couldn’t be read or changed: {error}</p>}
        {items.map((i) => (
          <div key={i.id}>
            <p className="line-clamp-3 text-sm whitespace-pre-line">{i.body}</p>
            <p className="text-[12.5px] text-muted-foreground">{[i.area ? `${repoName(i.repo)}, ${i.area}` : repoName(i.repo), i.why].filter(Boolean).join(': ')}</p>
            {!locked && (
              <div className="mt-1 flex gap-4">
                <button type="button" disabled={!!i.requestedAt} onClick={() => requestBacklogStart(host.client, i.id).then(reload, (e: unknown) => setError(say(e)))} className={button}>{i.requestedAt ? 'Asked to start' : 'Start now'}</button>
                <button type="button" onClick={() => ask({ title: 'Remove held work?', text: 'The lead won’t start it, and it can’t be brought back.', action: 'Remove', danger: true, run: () => removeBacklogItem(host.client, i.id).then(reload) })} className={button}>Remove</button>
              </div>
            )}
          </div>
        ))}
      </Part>
    </>
  )
}
