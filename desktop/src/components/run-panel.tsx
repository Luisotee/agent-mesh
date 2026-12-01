import { useEffect, useState, type ReactElement } from 'react'
import { getCost, setMode, setReserve } from '@/actions'
import { Button } from '@/components/ui/button'
import { Chip, Chips } from '@/components/ui/chip'
import { Fold } from '@/components/ui/collapsible'
import { Select } from '@/components/ui/input'
import { Skeleton, SkeletonLines } from '@/components/ui/skeleton'
import { Segment, Segments } from '@/components/ui/toggle-group'
import { Tip } from '@/components/ui/tooltip'
import { useApp, useHostState } from '@/context'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import type { RunOverview, SetModeResponse, SetReserveResponse } from '@/gen/agentmesh/v1/mesh_pb'
import type { GetCostResponse } from '@/gen/agentmesh/v1/report_pb'
import type { HostRuntime } from '@/model'
import { repoName } from '@/derive'
import { jsonOf } from '@/prefs'
import { cn } from '@/lib/utils'
import { isMode, MODES, modeSourceText, planLines, projectModeValue, ROLE_NAME, runSummary, type Mode, type PlanLine } from '@/run-summary'
import { useRunOverview } from '@/use-run-overview'
import { BacklogList } from './backlog-list'
import { DecisionList } from './decision-list'
import { VendorIcon } from './vendor-icon'

/**
 * The run's part of the side panel, in a few lines: what it is doing now, which mode it runs in (and the project's), and
 * what it cost each subscription by role, whether it may pass the quota reserve, the work the lead holds for later, and
 * what the lead decided (read-only). Everything is the host's (`GetRunOverview`, `SetMode`, `GetCost`, `SetReserve`,
 * `ListBacklog`), read again when the run's events move it, never on a timer.
 */
export function RunPanel({ host, runId, repo }: { host: HostRuntime; runId: string; repo: string }) {
  const setup = useHostState(host, (s) => !!s.runs[runId]?.setup)
  // A read-only device may list the held work but neither act on it nor read the reserve (`SetReserve` refuses it).
  const readOnly = useHostState(host, (s) => s.daemon?.actor?.class === ActorClass.READ_ONLY_DEVICE)
  const read = useRunOverview(host, runId)
  return (
    <>
      <Now host={host} read={read} />
      <BacklogList host={host} runId={runId} readOnly={readOnly} />
      {!setup && <ModeSection host={host} runId={runId} repo={repo} />}
      <Usage host={host} runId={runId} />
      {!readOnly && <Reserve host={host} runId={runId} />}
      <Decisions overview={read.overview} />
    </>
  )
}

function Block({ title, children, className }: { title: string; children: React.ReactNode; className?: string }) {
  return (
    <section aria-label={title} className={cn('border-b px-3 py-2.5', className)}>
      <h3 className="mb-1.5 text-xs font-semibold text-muted-foreground">{title}</h3>
      {children}
    </section>
  )
}

function Now({ host, read: { overview, error, since, sinceAt } }: { host: HostRuntime; read: ReturnType<typeof useRunOverview> }) {
  const app = useApp()
  if (!overview) {
    return (
      <Block title="Now">
        {error ? <p role="alert" className="text-xs text-destructive">Couldn't read the run: {error}</p> : <SkeletonLines label="Reading the run" lines={3} />}
      </Block>
    )
  }
  const s = runSummary(overview, since, sinceAt)
  return (
    <Block title="Now">
      <p className="text-[13px] whitespace-pre-line" data-testid="run-headline">{s.headline}</p>
      {(s.counts || s.stale || s.needs > 0) && (
        <Chips className="mt-1.5">
          {s.counts && <Chip>{s.counts}</Chip>}
          {s.stale && <Chip className="text-state-needs">{s.stale}</Chip>}
        </Chips>
      )}
      {s.working.length > 0 && (
        <ul className="mt-1.5 space-y-0.5" aria-label="Working now">
          {s.working.map((w) => (
            <li key={w.agentId}>
              <button type="button" onClick={() => app.selectAgent(host.info.id, w.agentId)} className="flex w-full flex-col rounded px-1 py-0.5 text-left text-xs outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring">
                <span className="font-medium">{w.name}</span>
                {w.now && <span className="truncate text-muted-foreground">{w.now}</span>}
              </button>
            </li>
          ))}
          {s.more > 0 && <li className="px-1 text-xs text-muted-foreground">and {s.more} more</li>}
        </ul>
      )}
      {s.since && <p className="mt-1.5 text-xs text-primary" data-testid="run-since">{s.since}</p>}
    </Block>
  )
}

/** The effective mode of the run and its project, read again when either, or the host's default, changes. */
function useMode(host: HostRuntime, runId: string, repo: string) {
  const own = useHostState(host, (s) => s.runs[runId]?.mode ?? '')
  const epoch = useHostState(host, (s) => s.modeEpoch)
  const hostMode = useHostState(host, (s) => String(jsonOf(s.settings.mode) ?? ''))
  const [run, setRun] = useState<SetModeResponse>()
  const [project, setProject] = useState<SetModeResponse>()
  const [error, setError] = useState('')
  const [again, setAgain] = useState(0)
  useEffect(() => {
    let alive = true
    void (async () => {
      try {
        const r = await setMode(host.client, { runId })
        const p = repo ? await setMode(host.client, { repo }) : undefined
        if (!alive) return
        setRun(r)
        setProject(p)
        setError('')
      } catch (e) {
        if (alive) setError(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
      }
    })()
    return () => {
      alive = false
    }
  }, [host, runId, repo, own, epoch, hostMode, again])
  return { run, project, error, reload: () => setAgain((n) => n + 1) }
}

function ModeSection({ host, runId, repo }: { host: HostRuntime; runId: string; repo: string }) {
  const { run, project, error, reload } = useMode(host, runId, repo)
  const [failed, setFailed] = useState('')
  async function pick(scope: { runId: string } | { repo: string }, mode: string) {
    setFailed('')
    try {
      await setMode(host.client, scope, mode)
      reload()
    } catch (e) {
      setFailed(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
    }
  }
  if (!run) {
    return (
      <Block title="Mode">
        {error ? <p role="alert" className="text-xs text-destructive">Couldn't read the mode: {error}</p> : <div role="status" aria-label="Reading the mode" className="flex flex-col gap-2"><Skeleton className="h-6 w-full" /><Skeleton className="w-2/3" /></div>}
      </Block>
    )
  }
  const mode: Mode | undefined = isMode(run.mode) ? run.mode : undefined
  const own = run.source === 'run'
  return (
    <Block title="Mode">
      <p className="mb-1 text-xs text-muted-foreground">This run: the lead and its workers</p>
      <Segments<Mode> label="Mode of this run" value={mode} onValueChange={(m) => void pick({ runId }, m)}>
        {MODES.map((m) => (
          <Tip key={m.id} label={m.hint}>
            <Segment value={m.id}>{m.label}</Segment>
          </Tip>
        ))}
      </Segments>
      <p className="mt-1 flex items-center gap-1 text-xs text-muted-foreground">
        {modeSourceText(run.source, run.mode, repo ? repoName(repo) : '')}
        {own && (
          <button type="button" onClick={() => void pick({ runId }, 'inherit')} className="rounded px-1 text-primary underline-offset-2 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring">
            Follow the project
          </button>
        )}
      </p>
      {repo && (
        <label className="mt-2 flex items-center gap-2 text-xs text-muted-foreground">
          <span className="flex min-w-0 flex-1 flex-col">
            <span className="truncate">{repoName(repo)} project's default</span>
            <span>All its runs without their own mode</span>
          </span>
          <Select
            aria-label={`Default mode of the ${repoName(repo)} project`}
            className="h-6 w-32 shrink-0 px-1.5 text-xs"
            value={projectModeValue(project?.projectMode ?? '')}
            onChange={(e) => void pick({ repo }, e.target.value)}
          >
            <option value="inherit">Host default</option>
            {MODES.map((m) => <option key={m.id} value={m.id}>{m.label}</option>)}
          </Select>
        </label>
      )}
      {(failed || error) && <p role="alert" className="mt-1 text-xs text-destructive">{failed || error}</p>}
    </Block>
  )
}

const ROLE_BAR: Record<string, string> = { root: 'bg-primary', worker: 'bg-state-done', reviewer: 'bg-state-needs', asker: 'bg-glow', peer: 'bg-muted-foreground', other: 'bg-border' }

/** The run's cost read again (debounced) when its events move it: the daemon tallies calls, so it is not free to ask on each. */
function useRunCost(host: HostRuntime, runId: string) {
  const epoch = useHostState(host, (s) => s.runEpoch[runId] ?? 0)
  const [state, setState] = useState<{ cost?: GetCostResponse; error?: string }>({})
  useEffect(() => {
    let alive = true
    const t = setTimeout(() => {
      void (async () => {
        try {
          const cost = await getCost(host.client, { runId })
          if (alive) setState({ cost })
        } catch (e) {
          if (alive) setState((s) => ({ ...s, error: e instanceof Error ? e.message : String(e) }))
        }
      })()
    }, state.cost ? 2000 : 0)
    return () => {
      alive = false
      clearTimeout(t)
    }
    // `state.cost` only picks the first read's delay.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [host, runId, epoch])
  return state
}

function Usage({ host, runId }: { host: HostRuntime; runId: string }) {
  const { cost, error } = useRunCost(host, runId)
  if (!cost) {
    return (
      <Block title="Usage">
        {error ? <p role="alert" className="text-xs text-destructive">Couldn't read the usage: {error}</p> : <SkeletonLines label="Reading the usage" lines={2} />}
      </Block>
    )
  }
  const lines = planLines(cost.plans)
  return (
    <Block title="Usage">
      {lines.length === 0 ? (
        <p className="text-xs text-muted-foreground">Nothing used yet.</p>
      ) : (
        <ul className="space-y-2.5" aria-label="Usage per subscription">
          {lines.map((l) => <PlanRow key={l.plan} line={l} />)}
        </ul>
      )}
    </Block>
  )
}

const VENDOR_KIND = (plan: string) => (plan.startsWith('opencode') ? 'opencode' : plan)

/** A figure's note on hover; with no note (an older daemon sends none) the figure stands alone, with no empty box. */
function NoteTip({ note, children }: { note: string; children: ReactElement<Record<string, unknown>> }) {
  return note ? <Tip label={note} side="left">{children}</Tip> : children
}

function PlanRow({ line: l }: { line: PlanLine }) {
  return (
    <li className="text-xs">
      <div className="flex items-center gap-1.5">
        <VendorIcon kind={VENDOR_KIND(l.plan)} />
        <span className="min-w-0 flex-1 truncate font-medium">{l.label}</span>
        <NoteTip note={l.tokensNote}>
          <span className="tabular-nums" data-testid={`plan-tokens-${l.plan}`}>{l.tokensText}</span>
        </NoteTip>
        <NoteTip note={l.percentNote}>
          <span className={cn('w-12 text-right tabular-nums', l.basis === 'none' && 'text-muted-foreground')} data-testid={`plan-${l.plan}`}>{l.percentText}</span>
        </NoteTip>
      </div>
      {l.roles.length > 0 && (
        <>
          <div role="img" aria-label={`Where it went: ${l.roles.map((r) => `${ROLE_NAME[r.role] ?? r.role} ${Math.round(r.share * 100)}%`).join(', ')}`} className="mt-1 flex h-1.5 overflow-hidden rounded-full bg-muted">
            {l.roles.map((r) => <span key={r.role} style={{ width: `${r.share * 100}%` }} className={ROLE_BAR[r.role] ?? ROLE_BAR.other} />)}
          </div>
          <Chips className="mt-1 flex-wrap">
            {l.roles.map((r) => (
              <Chip key={r.role}>
                <span aria-hidden className={cn('mr-1 inline-block size-1.5 rounded-full', ROLE_BAR[r.role] ?? ROLE_BAR.other)} />
                {ROLE_NAME[r.role] ?? r.role} {Math.round(r.share * 100)}%
              </Chip>
            ))}
          </Chips>
        </>
      )}
    </li>
  )
}

/** Whether the run may go past the plans' quota reserve: the host's own summary of where it stands, and one button to flip it. */
function Reserve({ host, runId }: { host: HostRuntime; runId: string }) {
  const epoch = useHostState(host, (s) => s.runEpoch[runId] ?? 0)
  const [res, setRes] = useState<SetReserveResponse>()
  const [error, setError] = useState('')
  const [again, setAgain] = useState(0)
  useEffect(() => {
    let alive = true
    void (async () => {
      try {
        const r = await setReserve(host.client, runId)
        if (!alive) return
        setRes(r)
        setError('')
      } catch (e) {
        if (alive) setError(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
      }
    })()
    return () => {
      alive = false
    }
  }, [host, runId, epoch, again])
  async function flip(over: boolean) {
    try {
      await setReserve(host.client, runId, over ? 'on' : 'off')
      setAgain((n) => n + 1)
    } catch (e) {
      setError(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
    }
  }
  return (
    <Block title="Quota reserve">
      {!res ? (
        error ? <p role="alert" className="text-xs text-destructive">Couldn't read the reserve: {error}</p> : <SkeletonLines label="Reading the reserve" lines={1} />
      ) : (
        <>
          <p className="text-xs text-muted-foreground" data-testid="reserve-summary">{res.summary}</p>
          <Button size="sm" variant="outline" className="mt-1.5" onClick={() => void flip(res.overReserve)}>
            {res.overReserve ? 'Hold to the reserve' : 'Let past the reserve'}
          </Button>
          {error && <p role="alert" className="mt-1 text-xs text-destructive">{error}</p>}
        </>
      )}
    </Block>
  )
}

/** What the lead decided in the run and why: read-only, since the lead records them (the user tells the lead). */
function Decisions({ overview }: { overview?: RunOverview }) {
  const list = overview?.decisions ?? []
  if (list.length === 0) return null
  return (
    <Fold title="Decisions" summary={list.length}>
      <DecisionList decisions={list} />
    </Fold>
  )
}
