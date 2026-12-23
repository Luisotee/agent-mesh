import { CircleCheck, CircleX, Copy, ExternalLink, Hand, LoaderCircle, MessageSquarePlus, PanelRightClose, Terminal, ChevronRight } from 'lucide-react'
import { MarkdownField } from '@/components/ui/markdown-field'
import { useMemo, useState } from 'react'
import { holdPullRequest, sendMessage } from '@/actions'
import { accountName } from '@/accounts'
import { RUN_LEVEL_LABEL, runLevelOf } from '@/autonomy'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Fold } from '@/components/ui/collapsible'
import { Tip } from '@/components/ui/tooltip'
import { ModelControl } from './model-control'
import { RunPanel } from './run-panel'
import { Progress, WorktreeActions } from './agent-work'
import { MessageType, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { useApp, useHostState } from '@/context'
import { repoName, roleLabel } from '@/derive'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { isLead, prRows, type PrRow } from '@/side-panel'

/**
 * Beside the open agent: its whole tree first (the lead, its workers and their reviewers and askers; a click opens
 * one), then the pull requests of the run (for a lead) or of the agent, what it is doing and its details.
 * On top, the run's part (`RunPanel`): what it does now, its mode and what it used of each subscription. What the host
 * derives is read from the host (`GetCost`, `ListPullRequests`). Autonomy is in the project's settings, the quota in the
 * sidebar's footer.
 */
export function SidePanel({ host, agentId, sheet }: { host: HostRuntime; agentId?: string; sheet?: boolean }) {
  const app = useApp()
  const agent = useHostState(host, (s) => (agentId ? s.agents[agentId] : undefined))
  const run = useHostState(host, (s) => (agent ? s.runs[agent.runId] : undefined))
  return (
    <aside aria-label="Side panel" className={cn('flex flex-col overflow-y-auto bg-surface', sheet ? 'min-h-0 w-full flex-1' : 'w-72 shrink-0 border-l')}>
      <header className="flex items-center gap-2 border-b px-3 py-2">
        <h2 className="min-w-0 flex-1 truncate text-[13px] font-semibold">{agent ? run?.title || agent.name : 'Details'}</h2>
        <Tip label="Hide the side panel">
          <Button size="icon" variant="ghost" className="size-6" aria-label="Hide the side panel" onClick={() => app.setPanel(false)}>
            <PanelRightClose className="size-3.5" />
          </Button>
        </Tip>
      </header>
      {agent?.about && <p className="border-b px-3 py-1 text-xs text-muted-foreground">{agent.about}</p>}
      {agent ? <ForAgent host={host} agentId={agent.id} /> : <p className="p-3 text-xs text-muted-foreground">Open an agent to see its tree, pull requests and cost here.</p>}
    </aside>
  )
}

function Section({ title, children, count }: { title: string; children: React.ReactNode; count?: number }) {
  return (
    <section aria-label={title} className="border-b px-3 py-2.5">
      <h3 className="mb-1.5 flex items-center gap-1.5 text-xs font-semibold text-muted-foreground">
        {title}
        {count !== undefined && <span className="font-normal tabular-nums">{count}</span>}
      </h3>
      {children}
    </section>
  )
}

/** The project the run works in: its lead's repo (the run has one), else the open agent's own. */
const repoOf = (agents: Record<string, Agent>, agent: Agent): string => Object.values(agents).find((a) => a.runId === agent.runId && isLead(a))?.repo || agent.repo

function ForAgent({ host, agentId }: { host: HostRuntime; agentId: string }) {
  const agent = useHostState(host, (s) => s.agents[agentId])!
  const agents = useHostState(host, (s) => s.agents)
  const pullRequests = useHostState(host, (s) => s.pullRequests)
  const lead = isLead(agent)
  const prs = useMemo(() => prRows(pullRequests, agents, lead ? (a) => a.runId === agent.runId || a.parentId === agent.id : (a) => a.id === agent.id), [pullRequests, agents, lead, agent.runId, agent.id])
  return (
    <>
      <RunPanel key={`${host.info.id}/${agent.runId}`} host={host} runId={agent.runId} repo={repoOf(agents, agent)} openId={agent.id} />
      <PullRequests prs={prs} lead={lead} host={host} />
      <Progress host={host} agent={agent} />
      <div className="border-b px-3 pb-2.5 empty:hidden"><WorktreeActions key={agent.id} host={host} agent={agent} /></div>
      <Details host={host} agent={agent} />
    </>
  )
}


/** Where the agent is and what it is, folded: project, host, branch, worktree, session and ids, its model, its terminal. */
function Details({ host, agent }: { host: HostRuntime; agent: Agent }) {
  const app = useApp()
  const run = useHostState(host, (s) => s.runs[agent.runId])
  const accounts = useHostState(host, (s) => s.accounts)
  const canTerminal = useHostState(host, (s) => !!s.daemon?.capabilities.includes('terminals'))
  const own = runLevelOf(run?.autonomy)
  const rows: Array<[string, string, boolean?]> = [
    ['Project', repoName(agent.repo)],
    ['Host', host.info.name],
    ['Role', roleLabel(agent)],
    ['Branch', agent.branch, true],
    ['Worktree', agent.worktree, true],
    ['Session', agent.sessionId, true],
    ['Experiment', agent.atis ? `atis ${agent.atis}` : '', true],
    ['Agent id', agent.id, true],
    ['Run id', agent.runId, true],
  ]
  return (
    <Fold title="Details">
      <dl className="grid grid-cols-[4.5rem_1fr] gap-x-2 gap-y-1 text-xs">
        {rows.filter(([, v]) => v).map(([k, v, mono]) => (
          <div key={k} className="contents">
            <dt className="text-muted-foreground">{k}</dt>
            <dd className={cn('truncate', mono && 'font-mono')} title={v}>{v}</dd>
          </div>
        ))}
        {own && (
          <>
            <dt className="text-muted-foreground">Autonomy</dt>
            <dd>{RUN_LEVEL_LABEL[own]} <span className="text-muted-foreground">(this run's own)</span></dd>
          </>
        )}
        {run?.autonomy && run.autonomy.askBefore.length > 0 && (
          <>
            <dt className="text-muted-foreground">Asks before</dt>
            <dd>{run.autonomy.askBefore.join('; ')}</dd>
          </>
        )}
      </dl>
      <ModelControl agent={agent} account={accountName(accounts, agent.kind, agent.account)} className="mt-1.5" />
      <div className="mt-2 flex gap-1.5">
        {canTerminal && agent.terminalId && (
          <Button size="sm" variant="outline" onClick={() => app.selectAgent(host.info.id, agent.id, 'terminal')}>
            <Terminal /> Terminal
          </Button>
        )}
        {agent.worktree && (
          <Button size="sm" variant="outline" onClick={() => void app.copyText(agent.worktree, 'the worktree path')}>
            <Copy /> Copy path
          </Button>
        )}
      </div>
    </Fold>
  )
}

/** A comment on a PR goes to the agent that wrote it, as a task: it works in the same conversation, on the same branch. */
function CommentBox({ host, pr, onDone }: { host: HostRuntime; pr: PrRow; onDone: () => void }) {
  const [text, setText] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function send() {
    const body = text.trim()
    if (!body || busy) return
    setBusy(true)
    setError('')
    try {
      await sendMessage(host.client, pr.agentId, MessageType.TASK, `Comment on ${pr.url || `PR #${pr.number}`}:\n\n${body}`)
      onDone()
    } catch (e) {
      setError(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <form
      className="mt-1 flex flex-col gap-1 px-1"
      onSubmit={(e) => {
        e.preventDefault()
        void send()
      }}
    >
      <MarkdownField aria-label={`Comment on #${pr.number} for ${pr.agentName}`} className="min-h-16" autoFocus value={text} onValueChange={setText} placeholder={`Tell ${pr.agentName} what to change`} />
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      <div className="flex justify-end gap-1">
        <Button size="sm" variant="ghost" onClick={onDone}>Cancel</Button>
        <Button size="sm" type="submit" disabled={busy || !text.trim()}>Send to {pr.agentName}</Button>
      </div>
    </form>
  )
}

/** A PR's checks as one icon (✓ ✗ ◐) with the word in its hint, so a row says it without a badge of words. */
const CHECKS: Record<string, { icon: typeof CircleCheck; tone: string; label: string }> = {
  pass: { icon: CircleCheck, tone: 'text-state-done', label: 'Checks pass' },
  failing: { icon: CircleX, tone: 'text-destructive', label: 'Checks failing' },
  pending: { icon: LoaderCircle, tone: 'text-state-needs', label: 'Checks running' },
}

/**
 * The open pull requests of the agent (of the whole run for a lead) first, as they are the ones to act on; the merged and
 * closed ones are folded under a count, since a stack of finished PRs would bury them.
 */
function PullRequests({ prs, lead, host }: { prs: PrRow[]; lead: boolean; host: HostRuntime }) {
  const [showDone, setShowDone] = useState(false)
  const open = prs.filter((p) => p.state !== 'merged' && p.state !== 'closed')
  // Only what finished is folded: a PR whose state was never read (`unknown`) stays with the open ones.
  const done = prs.filter((p) => p.state === 'merged' || p.state === 'closed')
  const item = (p: PrRow) => <PrItem key={p.url || `${p.agentId}#${p.number}`} pr={p} showAgent={lead} host={host} />
  return (
    <Section title="Pull requests" count={prs.length}>
      {prs.length === 0 && <p className="text-xs text-muted-foreground">None yet.</p>}
      {open.length === 0 && done.length > 0 && <p className="text-xs text-muted-foreground">None open.</p>}
      {open.length > 0 && <ul aria-label="Open pull requests" className="space-y-1">{open.map(item)}</ul>}
      {done.length > 0 && (
        <>
          <button type="button" aria-expanded={showDone} onClick={() => setShowDone(!showDone)} className="mt-1.5 flex w-full items-center gap-1 rounded text-left text-xs text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring">
            <ChevronRight className={cn('size-3 transition-transform motion-reduce:transition-none', showDone && 'rotate-90')} />
            Merged and closed <span className="tabular-nums">{done.length}</span>
          </button>
          {showDone && <ul aria-label="Merged and closed pull requests" className="mt-1 space-y-1">{done.map(item)}</ul>}
        </>
      )}
    </Section>
  )
}

function PrItem({ pr, showAgent, host }: { pr: PrRow; showAgent: boolean; host: HostRuntime }) {
  const [commenting, setCommenting] = useState(false)
  const [holdError, setHoldError] = useState('')
  async function toggleHold() {
    setHoldError('')
    try {
      await holdPullRequest(host.client, pr.url, pr.held)
    } catch (e) {
      setHoldError(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
    }
  }
  return (
    <li className="text-xs">
      <button
        type="button"
        disabled={!pr.url}
        title={pr.url}
        onClick={() => window.desktop?.openExternal(pr.url)}
        className="flex w-full items-center gap-1.5 rounded px-1 py-0.5 text-left hover:bg-accent disabled:opacity-60"
      >
        <span className="font-medium">#{pr.number}</span>
        <Badge className={cn(pr.state === 'open' && !pr.draft && 'border-primary text-primary')}>{pr.draft && pr.state === 'open' ? 'draft' : pr.state}</Badge>
        {pr.checks && CHECKS[pr.checks] && (
          <Tip label={CHECKS[pr.checks]!.label}>
            <span role="img" aria-label={CHECKS[pr.checks]!.label} className={CHECKS[pr.checks]!.tone}>
              {(() => { const I = CHECKS[pr.checks]!.icon; return <I className={cn('size-3.5', pr.checks === 'pending' && 'animate-spin motion-reduce:animate-none')} /> })()}
            </span>
          </Tip>
        )}
        {pr.held && <Badge className="border-state-needs text-state-needs">held</Badge>}
        {pr.stale && <Tip label="GitHub couldn't be read the last time: this is what was seen before"><span className="text-muted-foreground">stale</span></Tip>}
        <ExternalLink className="ml-auto size-3 shrink-0 text-muted-foreground" />
      </button>
      <div className="flex items-center gap-1 px-1">
        {showAgent && <p className="min-w-0 flex-1 truncate text-xs text-muted-foreground">{pr.agentName}</p>}
        {pr.state === 'open' && (
<Tip label={pr.held ? 'Let a root merge it again' : 'No root merges it until you release it'}>
                    <Button size="sm" variant="ghost" className="h-5 gap-1 px-1 text-xs" aria-pressed={pr.held} aria-label={`${pr.held ? 'Release' : 'Hold'} the merge of #${pr.number}`} onClick={() => void toggleHold()}>
            <Hand className="size-3" /> {pr.held ? 'Release' : 'Hold merge'}
          </Button>
          </Tip>
        )}
        {pr.state === 'open' && (
          <Button size="sm" variant="ghost" className="ml-auto h-5 gap-1 px-1 text-xs" aria-expanded={commenting} aria-label={`Comment on #${pr.number}`} onClick={() => setCommenting(!commenting)}>
            <MessageSquarePlus className="size-3" /> Comment
          </Button>
        )}
      </div>
      {holdError && <p role="alert" className="px-1 text-xs text-destructive">{holdError}</p>}
      {commenting && <CommentBox host={host} pr={pr} onDone={() => setCommenting(false)} />}
    </li>
  )
}
