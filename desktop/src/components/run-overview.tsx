import { ArrowUpRight, Check, Pencil, X } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { getCost, getRunOverview, setAgentAbout, setRunHeadline } from '@/actions'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Chip, Chips } from '@/components/ui/chip'
import { Input } from '@/components/ui/input'
import { SkeletonLines } from '@/components/ui/skeleton'
import { Tip } from '@/components/ui/tooltip'
import { useApp, useHostState } from '@/context'
import { ago } from '@/dock'
import { ROLE_LABEL } from '@/derive'
import { WaitingKind, type HeldTask, type OverviewAgent, type OverviewPR, type RunOverview } from '@/gen/agentmesh/v1/mesh_pb'
import { AgentState, MessageType, type RunDecision } from '@/gen/agentmesh/v1/types_pb'
import { useNow } from '@/hooks'
import { loadOverviewSeen, saveOverviewSeen } from '@/layout'
import type { HostRuntime } from '@/model'
import { countsLine, overviewCounts, sinceText, staleText } from '@/overview'
import { tokens } from '@/usage'
import { StateIcon } from './state-icon'

/**
 * One run as the user who comes back to it needs it: what waits on them, what broke, the lead's headline, who works
 * now and on what, what finished, what is next and what the lead decided. Everything comes from the host's
 * `GetRunOverview` (stored rows only: no GitHub or transcript reads), read again, debounced, when the run's events
 * move it.
 */
export function RunOverview({ host, runId }: { host: HostRuntime; runId: string }) {
  const app = useApp()
  const { overview, error, loading, since, sinceAt, reload } = useRunOverview(host, runId)
  const agents = useHostState(host, (s) => s.agents)
  const now = useNow(10_000)
  const cost = useRunCost(host, runId, overview?.seq)
  if (error && !overview) return <p role="alert" className="p-4 text-sm text-destructive">Couldn't read the run overview: {error}</p>
  if (!overview) return <div className="p-4"><SkeletonLines label="Reading the run overview" lines={8} /></div>
  const counts = overviewCounts(overview)
  const sinceLine = sinceText(since, sinceAt)
  const open = (agentId: string, kind?: WaitingKind) => app.selectAgent(host.info.id, agentId, kind === WaitingKind.INPUT ? 'terminal' : 'chat')
  return (
    <article aria-label={`Run overview of ${overview.title || runId}`} className="flex min-h-0 flex-1 flex-col overflow-y-auto">
      <header className="flex flex-col gap-1 border-b px-4 py-3">
        <div className="flex items-center gap-2">
          <h1 className="min-w-0 flex-1 truncate text-sm font-semibold">{overview.title || runId}</h1>
          {loading && <span className="text-xs text-muted-foreground">Reading…</span>}
          {error && <span className="text-xs text-destructive" title={error}>Couldn't refresh</span>}
          <Chips>
            {countsLine(counts) && <Chip>{countsLine(counts)}</Chip>}
            {cost !== undefined && cost > 0n && <Chip>{`${tokens(cost)} tokens`}</Chip>}
          </Chips>
        </div>
        {sinceLine && <p className="text-xs text-primary" data-testid="overview-since">{sinceLine}</p>}
        <Headline host={host} runId={runId} overview={overview} now={now} onChanged={reload} />
      </header>
      {overview.needsYou.length > 0 && (
        <Section title="Needs you" count={overview.needsYou.length}>
          <ul className="space-y-1">
            {overview.needsYou.map((w) => {
              const a = agents[w.agentId]
              const what = w.kind === WaitingKind.INPUT ? 'is waiting in its terminal' : w.kind === WaitingKind.PLAN ? 'sent a plan' : 'asked a question'
              return (
                <li key={`${w.agentId}:${w.kind}:${w.message?.id ?? ''}`} className="text-xs">
                  <button type="button" onClick={() => open(w.agentId, w.kind)} className="flex w-full items-start gap-2 rounded px-1 py-0.5 text-left outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring">
                    {a && <StateIcon agent={a} />}
                    <span className="min-w-0 flex-1">
                      <span className="font-medium">{a?.name ?? w.agentId}</span> {what}
                      {w.detail && w.kind === WaitingKind.INPUT ? `: ${w.detail}` : ''}
                      {w.message && w.message.body && <span className="block truncate text-muted-foreground">{firstLine(w.message.body)}</span>}
                    </span>
                    {!w.forUser && <Badge>the lead decides</Badge>}
                    {w.forUser && <Badge className="border-glow text-glow">you</Badge>}
                  </button>
                </li>
              )
            })}
          </ul>
        </Section>
      )}
      {overview.trouble.length > 0 && (
        <Section title="Trouble" count={overview.trouble.length}>
          <ul className="space-y-1">{overview.trouble.map((a) => <AgentLine key={a.agentId} host={host} row={a} onOpen={() => open(a.agentId)} />)}</ul>
        </Section>
      )}
      {overview.working.length > 0 && (
        <Section title="Working now" count={overview.working.length}>
          <ul className="space-y-1">{overview.working.map((a) => <AgentLine key={a.agentId} host={host} row={a} onOpen={() => open(a.agentId)} />)}</ul>
        </Section>
      )}
      {overview.idle.length > 0 && (
        <Section title="Idle" count={overview.idle.length}>
          <ul className="space-y-1">{overview.idle.map((a) => <AgentLine key={a.agentId} host={host} row={a} onOpen={() => open(a.agentId)} />)}</ul>
        </Section>
      )}
      {(overview.donePrs.length > 0 || overview.doneReports.length > 0) && (
        <Section title="Done" count={overview.donePrs.length + overview.doneReports.length}>
          {overview.donePrs.length > 0 && (
            <ul className="space-y-1" aria-label="Pull requests done">
              {overview.donePrs.map((p) => <PrLine key={p.pullRequest?.url || `${p.agentName}#${p.pullRequest?.number ?? ''}`} pr={p} onOpen={(agentId) => open(agentId)} />)}
            </ul>
          )}
          {overview.doneReports.length > 0 && (
            <ul className="mt-1 space-y-1" aria-label="Agents done">
              {overview.doneReports.map((a) => (
                <li key={a.agentId} className="text-xs">
                  <button type="button" onClick={() => open(a.agentId)} className="w-full rounded px-1 py-0.5 text-left outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring">
                    <span className="font-medium">{a.name}</span>
                    {a.about && <span className="text-muted-foreground"> · {a.about}</span>}
                    {a.report && <span className="block truncate text-muted-foreground">{a.report}</span>}
                  </button>
                </li>
              ))}
            </ul>
          )}
        </Section>
      )}
      {(overview.held.length > 0 || overview.openPrs.length > 0) && (
        <Section title="Up next" count={overview.held.length + overview.openPrs.length}>
          {overview.openPrs.length > 0 && (
            <ul className="space-y-1" aria-label="Pull requests open">
              {overview.openPrs.map((p) => <PrLine key={p.pullRequest?.url || `${p.agentName}#${p.pullRequest?.number ?? ''}`} pr={p} onOpen={(agentId) => open(agentId)} />)}
            </ul>
          )}
          {overview.held.length > 0 && (
            <ul className="mt-1 space-y-1" aria-label="Held tasks">
              {overview.held.map((h) => <HeldLine key={h.id} held={h} onOpen={() => open(h.to)} />)}
            </ul>
          )}
        </Section>
      )}
      {overview.decisions.length > 0 && (
        <Section title="Decisions" count={overview.decisions.length}>
          <DecisionList decisions={overview.decisions} />
        </Section>
      )}
    </article>
  )
}

/** The lead's headline with its age, and an inline editor (a device may write it too). */
function Headline({ host, runId, overview, now, onChanged }: { host: HostRuntime; runId: string; overview: RunOverview; now: number; onChanged: () => void }) {
  const [editing, setEditing] = useState(false)
  const [text, setText] = useState(overview.headline)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const stale = staleText(overview.eventsSinceHeadline)
  const at = overview.headlineAt ? Number(overview.headlineAt.seconds) * 1000 : undefined
  async function save() {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await setRunHeadline(host.client, runId, text.trim())
      setEditing(false)
      onChanged()
    } catch (e) {
      setError(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <section aria-label="The lead says" className="flex flex-col gap-1">
      {editing ? (
        <form className="flex flex-col gap-1" onSubmit={(e) => { e.preventDefault(); void save() }}>
          <textarea
            aria-label="Run headline"
            autoFocus
            rows={3}
            className="min-h-16 w-full resize-y rounded-md border bg-background px-2 py-1 text-[13px] outline-none focus-visible:ring-2 focus-visible:ring-ring"
            value={text}
            onChange={(e) => setText(e.target.value)}
          />
          <div className="flex items-center gap-2">
            <Button type="submit" size="sm" disabled={busy || !text.trim()}>Save</Button>
            <Button type="button" size="sm" variant="ghost" onClick={() => { setText(overview.headline); setEditing(false) }}>Cancel</Button>
            {error && <span role="alert" className="text-xs text-destructive">{error}</span>}
          </div>
        </form>
      ) : (
        <div className="group flex items-start gap-2">
          <div className="min-w-0 flex-1">
            {overview.headline ? (
              <p className="text-[13px] whitespace-pre-line" data-testid="overview-headline">{overview.headline}</p>
            ) : (
              <p className="text-xs text-muted-foreground">The lead hasn't written a headline yet.</p>
            )}
            <p className="mt-0.5 flex flex-wrap items-center gap-1 text-xs text-muted-foreground">
              {at ? `The lead says this, ${ago(at, now)} ago` : ''}
              {stale && <Badge className="border-state-needs text-state-needs">{stale}</Badge>}
            </p>
          </div>
          <Tip label="Write the headline">
            <Button size="icon" variant="ghost" className="size-6 shrink-0" aria-label="Write the headline" onClick={() => { setText(overview.headline); setEditing(true) }}><Pencil className="size-3.5" /></Button>
          </Tip>
        </div>
      )}
    </section>
  )
}

function Section({ title, count, children }: { title: string; count?: number; children: React.ReactNode }) {
  return (
    <section aria-label={title} className="border-b px-4 py-2.5">
      <h2 className="mb-1.5 flex items-center gap-1.5 text-xs font-semibold text-muted-foreground">
        {title}
        {count !== undefined && <span className="font-normal tabular-nums">{count}</span>}
      </h2>
      {children}
    </section>
  )
}

/** One agent of the overview: its state, name, about, what it does now, its newest report and pull requests. */
function AgentLine({ host, row, onOpen }: { host: HostRuntime; row: OverviewAgent; onOpen: () => void }) {
  const [editing, setEditing] = useState(false)
  const agent = useHostState(host, (s) => s.agents[row.agentId])
  const about = row.about || agent?.about || ''
  // The overview row carries no exit code; the store's record does, so a failed exit is not drawn as finished.
  const glyph = agent ?? { state: row.state, exitCode: row.state === AgentState.EXITED ? 1 : 0 }
  return (
    <li className="flex items-start gap-2 text-xs">
      <StateIcon agent={glyph} className="mt-0.5" />
      <div className="min-w-0 flex-1">
        <button type="button" onClick={onOpen} className="block w-full truncate rounded text-left outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring">
          <span className="font-medium">{row.name}</span>
          <span className="text-muted-foreground"> · {ROLE_LABEL[row.role] ?? 'agent'}</span>
        </button>
        {editing ? (
          <AboutEditor host={host} agentId={row.agentId} text={about} onDone={() => setEditing(false)} />
        ) : (
          <span className="flex items-center gap-1">
            {about && <span className="min-w-0 truncate text-muted-foreground" data-testid={`about-${row.name}`}>{about}</span>}
            <Tip label="Edit what this agent is for">
              <Button size="icon" variant="ghost" className="size-5 shrink-0 text-muted-foreground" aria-label={`Edit the about of ${row.name}`} onClick={() => setEditing(true)}><Pencil className="size-3" /></Button>
            </Tip>
          </span>
        )}
        <p className="truncate">{row.now}</p>
        {row.report && (
          <p className="truncate text-muted-foreground">
            <span className="font-medium text-foreground">{row.reportType === MessageType.FAILED ? 'Failed:' : 'Reported:'}</span> {row.report}
          </p>
        )}
        {row.pullRequests.length > 0 && (
          <Chips className="mt-0.5 flex-wrap">
            {row.pullRequests.map((p) => <Chip key={p.url || p.number} className={p.state === 'open' && p.checks === 'failing' ? 'border-destructive text-destructive' : ''}>{`#${p.number} ${p.state}${p.checks ? ` · ${p.checks}` : ''}`}</Chip>)}
          </Chips>
        )}
      </div>
    </li>
  )
}

/** The agent's about line, edited in place: Enter or Save writes it, Escape keeps it; empty clears it (the derived line returns). */
function AboutEditor({ host, agentId, text, onDone }: { host: HostRuntime; agentId: string; text: string; onDone: () => void }) {
  const [value, setValue] = useState(text)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function save() {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await setAgentAbout(host.client, agentId, value.trim())
      onDone()
    } catch (e) {
      setError(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <form className="flex items-center gap-1 py-0.5" onSubmit={(e) => { e.preventDefault(); void save() }}>
      <Input aria-label="What the agent is for" autoFocus value={value} maxLength={80} className="h-6 text-xs" onChange={(e) => setValue(e.target.value)} onKeyDown={(e) => { if (e.key === 'Escape') { e.stopPropagation(); onDone() } }} />
      <Tip label="Save">
        <Button type="submit" size="icon" variant="ghost" className="size-5" aria-label="Save the about" disabled={busy}><Check className="size-3" /></Button>
      </Tip>
      <Tip label="Cancel">
        <Button type="button" size="icon" variant="ghost" className="size-5" aria-label="Cancel the about" onClick={onDone}><X className="size-3" /></Button>
      </Tip>
      {error && <span role="alert" className="text-xs text-destructive">{error}</span>}
    </form>
  )
}

function PrLine({ pr, onOpen }: { pr: OverviewPR; onOpen: (agentId: string) => void }) {
  const p = pr.pullRequest
  if (!p) return null
  const failing = p.state === 'open' && p.checks === 'failing'
  return (
    <li className="flex items-center gap-1.5 text-xs">
      <button type="button" onClick={() => onOpen(p.agentId)} className="min-w-0 flex-1 truncate rounded text-left outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring">
        <span className="font-medium">#{p.number}</span>
        <span className="text-muted-foreground"> · {pr.agentName}{pr.about ? ` · ${pr.about}` : ''}</span>
      </button>
      <Badge className={failing ? 'border-destructive text-destructive' : ''}>{p.state}{p.checks ? ` · ${p.checks}` : ''}{p.held ? ' · held' : ''}</Badge>
      {p.url && (
        <Tip label="Open on GitHub">
          <Button size="icon" variant="ghost" className="size-5" aria-label={`Open pull request ${p.number}`} onClick={() => window.desktop?.openExternal(p.url)}><ArrowUpRight className="size-3" /></Button>
        </Tip>
      )}
    </li>
  )
}

function HeldLine({ held, onOpen }: { held: HeldTask; onOpen: () => void }) {
  return (
    <li className="text-xs">
      <button type="button" onClick={onOpen} className="w-full rounded px-1 py-0.5 text-left outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring">
        <span className="line-clamp-2">{firstLine(held.body)}</span>
      </button>
    </li>
  )
}

function DecisionList({ decisions }: { decisions: RunDecision[] }) {
  const now = useNow(60_000)
  return (
    <ul className="space-y-1">
      {decisions.map((d) => {
        const at = d.at ? Number(d.at.seconds) * 1000 : 0
        return (
          <li key={d.id} className="text-xs">
            <p className="whitespace-pre-line">{d.text}</p>
            <p className="text-muted-foreground">{d.by?.name ? `${d.by.name}, ` : ''}{at ? `${ago(at, now)} ago` : ''}</p>
          </li>
        )
      })}
    </ul>
  )
}

const firstLine = (body: string) => body.split('\n').find((l) => l.trim()) ?? ''

/**
 * Reads one run's overview, again (debounced) when its events move. The device's cursor is taken once when the panel
 * opens: the first read counts what happened since then, and the cursor is saved when the panel closes (not in between,
 * so leaving for the chat and coming back to a still-open panel never labels later events as "since you looked").
 */
function useRunOverview(host: HostRuntime, runId: string) {
  const epoch = useHostState(host, (s) => s.runEpoch[runId] ?? 0)
  const snapshots = useHostState(host, (s) => s.snapshots)
  const [state, setState] = useState<{ overview?: RunOverview; error?: string; loading: boolean }>({ loading: true })
  const [since, setSince] = useState<RunOverview['since']>()
  // The look before this panel was opened, read once (not re-read on a reload: then it would be this look's own writes).
  const [openedWith] = useState(() => loadOverviewSeen(host.info.id, runId))
  const lastSeq = useRef(openedWith?.seq ?? 0n)
  const firstScan = useRef(true)
  const [again, setAgain] = useState(0)
  useEffect(() => {
    return () => {
      if (lastSeq.current > 0n) saveOverviewSeen(host.info.id, runId, { seq: lastSeq.current, at: Date.now() })
    }
  }, [host.info.id, runId])
  useEffect(() => {
    let alive = true
    const first = firstScan.current
    firstScan.current = false
    const t = setTimeout(() => {
      setState((s) => ({ ...s, loading: true }))
      // An older host has no GetRunOverview: its refusal shows in the panel instead of throwing out of the timer.
      void (async () => {
        try {
          const res = await getRunOverview(host.client, runId, lastSeq.current)
          const ov = res.overview
          if (!alive || !ov) return
          // Only the opening read says what happened since the user last looked; a reload is the same look.
          if (first && openedWith) setSince(ov.since)
          lastSeq.current = ov.seq
          setState({ overview: ov, error: undefined, loading: false })
        } catch (e) {
          if (alive) setState((s) => ({ ...s, error: e instanceof Error ? e.message : String(e), loading: false }))
        }
      })()
    }, first ? 0 : 250)
    return () => {
      alive = false
      clearTimeout(t)
    }
  }, [host, runId, epoch, snapshots, again, openedWith])
  return { ...state, since, sinceAt: openedWith?.at, reload: () => setAgain((n) => n + 1) }
}

/** The run's spend in tokens, read with the overview (one line; `GetCost` is the host's own). */
function useRunCost(host: HostRuntime, runId: string, seq: bigint | undefined): bigint | undefined {
  const [total, setTotal] = useState<bigint>()
  useEffect(() => {
    let alive = true
    void (async () => {
      try {
        const r = await getCost(host.client, { runId }, false)
        if (alive) setTotal(r.totalTokens)
      } catch {
        // The cost is one line: a host that can't give it leaves it out.
      }
    })()
    return () => {
      alive = false
    }
  }, [host, runId, seq])
  return total
}
