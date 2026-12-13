import { Check, TriangleAlert } from 'lucide-react'
import { getAgentProgress } from '@/actions'
import { Tip } from '@/components/ui/tooltip'
import { useApp, useHostState } from '@/context'
import type { RunOverview, Waiting } from '@/gen/agentmesh/v1/mesh_pb'
import { AgentState } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { cn } from '@/lib/utils'
import { mergedText, type Pipeline, type PipelineRow, type RowTone } from '@/pipeline'
import { usePolled } from '@/polled'
import { STAGE_TONE, todoBar } from '@/stage'
import { ModelBadge } from './model-badge'
import { shownEffort, shownModel } from '../models'
import { accountName } from '@/accounts'
import { useOnScreen } from './agent-card'

/**
 * The run's workers as a pipeline: for each change worker the road to a merged pull request (Plan, Build, Review, Checks, Merged),
 * a line on what it does there, and its model as a footnote. Read from the host's overview (`pipeline.ts`); a click opens the
 * worker. The colour is never the only sign: the stage is a word, a passed step a check, the current step a ring.
 */

/** A stage's classes from the one table (`STAGE_TONE`), and its ring's border (written out: Tailwind reads class names whole). */
const BORDER: Record<RowTone, string> = {
  planning: 'border-primary',
  building: 'border-state-working',
  review: 'border-state-unknown',
  checks: 'border-state-idle',
  needs: 'border-state-needs',
  done: 'border-state-done',
  failed: 'border-destructive',
  merged: 'border-state-done',
  rest: 'border-muted-foreground',
}
const TONE: Record<RowTone, { text: string; bg: string; border: string }> = Object.fromEntries(
  (Object.keys(BORDER) as RowTone[]).map((t) => [t, { ...(t === 'merged' ? STAGE_TONE.done : t === 'rest' ? { text: 'text-muted-foreground', bg: 'bg-muted-foreground' } : STAGE_TONE[t]), border: BORDER[t] }]),
) as Record<RowTone, { text: string; bg: string; border: string }>

const firstLine = (s: string) => (s.split('\n').find((l) => l.trim()) ?? '').trim()

/** The run's header: how many changes are merged, what waits in the backlog, one segment per change on a bar, and the lead's headline while it is fresh. */
export function RunHeader({ pipeline, overview, since }: { pipeline: Pipeline; overview: RunOverview; since: string }) {
  const stale = overview.headline.trim() && overview.eventsSinceHeadline > 0
  const merged = mergedText(pipeline)
  const backlog = pipeline.backlog > 0 ? `+${pipeline.backlog} in backlog` : ''
  const title = [merged, backlog].filter(Boolean).join(' · ')
  return (
    <section aria-label="Run" className="border-b px-3 py-2.5">
      <p className="text-[13px] font-semibold" data-testid="run-progress">{title || 'No changes yet'}</p>
      {pipeline.segments.length > 0 && (
        <ol aria-label="Changes of the run" className="mt-1.5 flex gap-0.5">
          {pipeline.segments.map((tone, i) => (
            <li key={i} className={cn('h-1.5 min-w-0 flex-1 rounded-full', TONE[tone].bg, tone === 'building' && 'animate-working motion-reduce:animate-none')}>
              <span className="sr-only">{tone === 'merged' ? 'merged' : tone}</span>
            </li>
          ))}
        </ol>
      )}
      {overview.headline.trim() && (
        <p className={cn('mt-1.5 line-clamp-3 text-xs whitespace-pre-line', stale ? 'text-muted-foreground' : 'text-foreground')} data-testid="run-headline">
          {overview.headline.trim()}
          {stale && ' '}
          {stale && <span className="text-state-needs">({overview.eventsSinceHeadline} {overview.eventsSinceHeadline === 1 ? 'event' : 'events'} since)</span>}
        </p>
      )}
      {!overview.headline.trim() && merged === '' && overview.working.length === 0 && overview.trouble.length === 0 && <p className="mt-1.5 text-xs text-muted-foreground" data-testid="run-headline">Nothing is running.</p>}
      {since && <p className="mt-1.5 text-xs text-primary" data-testid="run-since">{since}</p>}
    </section>
  )
}

/** What waits on the user, first: each item opens the agent it is for. */
export function NeedsYou({ host, items }: { host: HostRuntime; items: Waiting[] }) {
  const app = useApp()
  const mine = items.filter((w) => w.forUser)
  if (mine.length === 0) return null
  return (
    <section aria-label="Needs you" className="border-b px-3 py-2">
      <ul className="space-y-1">
        {mine.slice(0, 3).map((w, i) => (
          <li key={`${w.agentId}-${i}`}>
            <button
              type="button"
              onClick={() => w.agentId && app.selectAgent(host.info.id, w.agentId)}
              className="flex w-full items-baseline gap-1.5 rounded px-1 py-0.5 text-left text-xs outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring"
            >
              <TriangleAlert aria-hidden className="size-3 shrink-0 translate-y-0.5 text-state-needs" />
              <span className="shrink-0 font-semibold text-state-needs">Needs you</span>
              <span className="min-w-0 truncate">· {firstLine(w.message?.body ?? '') || w.detail || 'waiting for you'}</span>
            </button>
          </li>
        ))}
        {mine.length > 3 && <li className="px-1 text-xs text-muted-foreground">and {mine.length - 3} more</li>}
      </ul>
    </section>
  )
}

/** The track: passed steps filled with a check, the current step a ring, the rest empty; the words are what a screen reader gets, too. */
function Track({ row }: { row: PipelineRow }) {
  const tone = TONE[row.tone]
  return (
    <span role="list" className="flex items-start" aria-label={`${row.steps.join(', ')}: ${row.at >= row.steps.length ? 'all passed' : `now at ${row.steps[row.at]}`}`}>
      {row.steps.map((step, i) => {
        const passed = i < row.at
        const current = i === row.at
        return (
          <span role="listitem" key={step} aria-current={current ? 'step' : undefined} className="relative flex min-w-0 flex-1 flex-col items-center">
            {i > 0 && <span aria-hidden className={cn('absolute right-1/2 top-[7px] h-px w-full', i <= row.at ? tone.bg : 'bg-border')} />}
            <span
              aria-hidden
              className={cn(
                'relative z-10 flex size-3.5 items-center justify-center rounded-full border',
                passed ? cn(tone.bg, 'border-transparent text-background') : current ? cn('border-2 bg-surface', tone.border) : 'border-border bg-surface',
                current && row.tone === 'building' && 'animate-working motion-reduce:animate-none',
              )}
            >
              {passed && <Check className="size-2.5" strokeWidth={3} />}
            </span>
            <span className={cn('mt-0.5 truncate text-xs', current ? cn('font-semibold', tone.text) : passed ? 'text-foreground' : 'text-muted-foreground')}>{step}</span>
            <span className="sr-only">{passed ? ', passed' : current ? ', now' : ', to come'}</span>
          </span>
        )
      })}
    </span>
  )
}

/** How far the worker's todo list is ("3 of 5 · Run the tests"), read for a building row on screen; no line for a CLI the host can't read. */
function RowTodo({ host, row }: { host: HostRuntime; row: PipelineRow }) {
  const agent = useHostState(host, (s) => s.agents[row.agentId])
  const [ref, seen] = useOnScreen<HTMLSpanElement>()
  const on = !!agent && row.tone === 'building' && seen && agent.state === AgentState.WORKING && !agent.archived
  const got = usePolled(async () => getAgentProgress(host.client, row.agentId), `pipeline/${host.info.id}/${row.agentId}`, 20_000, on, String(agent?.state))
  const bar = got.value?.supported ? todoBar(got.value.plan) : undefined
  return (
    <span ref={ref} className="block min-w-0 empty:hidden">
      {bar && (
        <span className="flex min-w-0 items-center gap-1.5 text-xs">
          <progress aria-label="Plan progress" max={bar.total} value={bar.done} className="h-1 w-16 shrink-0 overflow-hidden rounded bg-muted accent-primary" />
          <span className="shrink-0 tabular-nums">{bar.done} of {bar.total}</span>
          {bar.current && <span className="min-w-0 truncate text-muted-foreground" title={bar.current}>· {bar.current}</span>}
        </span>
      )}
    </span>
  )
}

function Row({ host, row, current }: { host: HostRuntime; row: PipelineRow; current: boolean }) {
  const app = useApp()
  const agent = useHostState(host, (s) => s.agents[row.agentId])
  const accounts = useHostState(host, (s) => s.accounts)
  const tone = TONE[row.tone]
  return (
    <li>
      <button
        type="button"
        aria-current={current ? 'true' : undefined}
        onClick={() => app.selectAgent(host.info.id, row.agentId)}
        className={cn('flex w-full flex-col gap-1 rounded-md px-1.5 py-1.5 text-left outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring', current && 'bg-accent')}
      >
        <span className="flex min-w-0 items-baseline gap-1.5">
          <Tip label={row.about || row.title}>
            <span className="min-w-0 flex-1 truncate text-[13px] font-medium">{row.title}</span>
          </Tip>
          <span aria-hidden className={cn('shrink-0 text-[10px]', tone.text)}>●</span>
          <span data-stage={row.tone} className={cn('shrink-0 text-xs font-semibold', tone.text)}>{row.word}</span>
        </span>
        {row.kind === 'change' && <Track row={row} />}
        {row.doing && <span className="truncate text-xs text-muted-foreground" title={row.doing}>{row.doing}</span>}
        <RowTodo host={host} row={row} />
        {agent && (
          <span className="flex min-w-0 items-center gap-1.5 text-[11px] text-muted-foreground">
            <ModelBadge kind={agent.kind} model={shownModel(agent)} effort={shownEffort(agent)} atis={agent.atis} account={accountName(accounts, agent.kind, agent.account)} className="text-xs" iconClassName="size-3" />
            {agent.hostName && <span className="min-w-0 truncate" title={`Runs on the paired host ${agent.hostName}`}>· on {agent.hostName}</span>}
          </span>
        )}
      </button>
    </li>
  )
}

/**
 * The workers' rows, most urgent first (what needs the user, then what is on its way to them, then what works), and the
 * newest few merged pull requests as one line each. The rest of the merged ones are only in the run's count.
 */
export function PipelineRows({ host, pipeline, openId }: { host: HostRuntime; pipeline: Pipeline; openId?: string }) {
  const recent = pipeline.recent.slice(0, 3)
  if (pipeline.rows.length === 0 && recent.length === 0) return null
  return (
    <section aria-label="Workers" className="border-b px-2 py-2">
      <ul aria-label="Workers of the run" className="space-y-1">
        {pipeline.rows.map((r) => <Row key={r.agentId} host={host} row={r} current={r.agentId === openId} />)}
      </ul>
      {recent.length > 0 && (
        <ul aria-label="Merged" className="mt-1.5 space-y-0.5 px-1.5">
          {recent.map((m) => (
            <li key={m.url || `${m.agentId}#${m.number}`} className="flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground">
              <Check aria-hidden className={cn('size-3 shrink-0', TONE.merged.text)} />
              <button type="button" disabled={!m.url} onClick={() => window.desktop?.openExternal(m.url)} className="shrink-0 rounded text-foreground underline-offset-2 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring">#{m.number} merged</button>
              <span className="truncate">{m.title}</span>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}
