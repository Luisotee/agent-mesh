import { Archive, ArchiveRestore, Bot, Circle, CircleCheck, CircleDot, Crown, Gauge, Gavel, GitBranch, Hourglass, Mail, MessageSquare, SquarePen, Trash2 } from 'lucide-react'
import { cancelHeldTask, getAgentChanges, getAgentProgress, getCost, getRunOverview, openInEditor, renameRun, resumeAgent, sendHeldTask } from '@/actions'
import { canArchive, contextMeter } from '@/agent-work'
import { ArchiveDialog } from '@/components/agent-work'
import { leadEntries } from '@/components/hand-over'
import { useEffect, useMemo, useState } from 'react'
import { useApp, useHostState } from '@/context'
import { repoName, waitSentence } from '@/derive'
import { AgentRole, type Agent } from '@/gen/agentmesh/v1/types_pb'
import type { AgentWait, HeldTask } from '@/gen/agentmesh/v1/mesh_pb'
import type { HostRuntime } from '@/model'
import { modelLabel } from '@/models'
import { tokens } from '@/usage'
import { ask } from '../ask'
import { titled } from '../bell'
import { deleteOne } from '../entries'
import { go } from '../router'
import { useLists, useOlderRuns, type HostLists } from '../use'
import { roleName, titleOf, waitedOn } from '../words'
import { ago, Blank, Btn, Column, Fact, Group, Nothing, Page, Problem, Row, RowsSkeleton, Section, Tag, useAct, useRead, useReadOnly, useUnreached } from './kit'
import { PullRow } from './pulls'
import { t, tn, tr } from '@/lang'

const FILES = 30
/** The newest messages and decisions shown; a run's whole history is its agents' conversations. */
const SHOWN = 30
const stamp = (host: HostRuntime, t?: { seconds: bigint }) => ago(host, Number(t?.seconds ?? 0n) * 1000)

/** `sub` is `<host>:<agent>`. A lead's details are its run's too. */
export function DetailsPage({ sub }: { sub?: string }) {
  const lists = useLists()
  const at = lists.find((h) => sub?.startsWith(`${h.host.info.id}:`))
  if (!at) return <Page id="details">{lists.some((h) => h.loading) ? <Column><RowsSkeleton /></Column> : <Gone />}</Page>
  return <Of key={sub} at={at} agentId={sub!.slice(at.host.info.id.length + 1)} />
}

const Gone = () => <Blank icon={Bot} action={<Btn onClick={() => go({ at: 'all' })}>{t('See the projects')}</Btn>}>{t('This agent isn’t there any more')}</Blank>

function Of({ at, agentId }: { at: HostLists; agentId: string }) {
  const app = useApp()
  const { host } = at
  const unreached = useUnreached(host)
  const agent = useHostState(host, (s) => s.agents[agentId])
  // A lead goes by its run's title: drawn again when that changes.
  useHostState(host, (s) => s.runs[agent?.runId ?? '']?.title)
  const older = useOlderRuns(at, at.up && !agent)
  const editor = useHostState(host, (s) => !!s.daemon?.capabilities.includes('editor'))
  const canDelete = useHostState(host, (s) => !!s.daemon?.capabilities.includes('delete_run'))
  const locked = useReadOnly(host)
  const { act } = useAct()
  const [archiving, setArchiving] = useState(false)
  const actions = agent && <>
    <Btn icon={MessageSquare} onClick={() => go({ at: 'agent', host: host.info.id, agent: agent.id })}>{t('Chat')}</Btn>
    {!locked && editor && agent.worktree && <Btn icon={SquarePen} className="max-md:hidden" onClick={() => act(() => openInEditor(host.client, agent.id))}>{t('Open in editor')}</Btn>}
    {!locked && agent.archived && <Btn icon={ArchiveRestore} onClick={() => act(() => resumeAgent(host.client, agent.id))}>{t('Restore')}</Btn>}
    {!locked && !agent.archived && canArchive(agent) && <Btn icon={Archive} onClick={() => setArchiving(true)}>{t('Archive')}</Btn>}
    {!locked && canDelete && <Btn icon={Trash2} aria-label={t("Delete")} className="text-destructive" onClick={() => deleteOne(app, at, agent)} />}
  </>
  return (
    <Page id="details" note={agent && titled(host.store.getState(), agent)} actions={actions}>
      {unreached ?? (!agent ? (older ? <Column><RowsSkeleton /></Column> : <Gone />) : (
        <Column>
          {agent.role === AgentRole.ROOT && <Run host={host} runId={agent.runId} />}
          {agent.archived && <Group><Row icon={Archive} name={t('Archived')} lines={[t('Its worktree was removed and its branch {branch} kept', { branch: agent.branch })]} /></Group>}
          <ArchiveDialog host={host} agent={agent} open={archiving} onOpenChange={setArchiving} />
          <Facts host={host} agent={agent} />
          <Progress host={host} agent={agent} />
          <Work host={host} agent={agent} />
          <Pulls host={host} agent={agent} />
        </Column>
      ))}
    </Page>
  )
}

/** A lead's run: what it is called, who leads it, what it holds back, decided and said. */
function Run({ host, runId }: { host: HostRuntime; runId: string }) {
  const app = useApp()
  const locked = useReadOnly(host)
  const epoch = useHostState(host, (s) => s.runEpoch[runId] ?? 0)
  const run = useHostState(host, (s) => s.runs[runId])
  const agents = useHostState(host, (s) => s.agents)
  const messages = useHostState(host, (s) => s.messages)
  useEffect(() => host.loadMessages(runId), [host, runId])
  const said = useMemo(() => Object.values(messages).filter((m) => m.runId === runId).sort((a, b) => Number((b.createdAt?.seconds ?? 0n) - (a.createdAt?.seconds ?? 0n))), [messages, runId])
  const overview = useRead(host, `overview/${runId}`, () => getRunOverview(host.client, runId), epoch)
  const cost = useRead(host, `cost/${runId}`, () => getCost(host.client, { runId }), '', 30_000)
  /** The name an agent is known by everywhere else; `name` is for one no longer here. */
  const known = (id: string | undefined, name: string) => (id && agents[id] ? titled(host.store.getState(), agents[id]) : name)
  const o = overview.value?.overview
  if (!o) return overview.error ? <Problem why={overview.error} onRetry={overview.again} /> : <RowsSkeleton />
  const borrowed = run?.leadId ? agents[run.leadId] : undefined
  const entries = run && !locked ? leadEntries(app, host.info.id, run) : []
  const rename = () => ask({ title: t('Rename'), action: t('Rename'), line: { label: t('Title'), value: o.title }, run: (title) => renameRun(host.client, runId, title).then(overview.again) })
  const used = cost.value?.totalTokens
  return (
    <>
      <Group>
        <Row icon={Crown} name={o.title || t('New run')} lines={[o.headline]} actions={!locked && <Btn onClick={rename}>{t('Rename')}</Btn>} />
        <Row icon={Bot} name={borrowed && borrowed.runId !== runId ? t('Led by {name}', { name: known(borrowed.id, borrowed.name) }) : t('Led by its own lead')} actions={entries.map((e) => <Btn key={e.label} disabled={e.disabled} onClick={e.onSelect}>{e.label.replace(/ to…$|…$/, '')}</Btn>)} />
        {!!used && <Row icon={Gauge} name={t('Tokens used')} lines={[tokens(used)]} />}
      </Group>
      {o.held.length > 0 && <Section name={t('Held work')} count={o.held.length}><Group>{o.held.map((h) => <Held key={h.id} host={host} h={h} locked={locked} onDone={overview.again} />)}</Group></Section>}
      {o.decisions.length > 0 && <Section name={t('Decided')} count={o.decisions.length}><Group>{o.decisions.slice(-SHOWN).reverse().map((d, i) => <Row key={i} icon={Gavel} name={<span className="font-normal">{d.text}</span>} chips={<Tag>{stamp(host, d.at)}</Tag>} />)}</Group></Section>}
      {said.length > 0 && (
        <Section name={t('Messages')} count={said.length}>
          <Group>{said.slice(0, SHOWN).map((m) => <Row key={m.id} icon={Mail} name={`${known(m.from?.id, m.from?.name || t('you'))} → ${known(m.toId, m.toName)}`} chips={<Tag>{stamp(host, m.createdAt)}</Tag>} lines={[m.body.split('\n').find((l) => l.trim())?.slice(0, 150)]} />)}</Group>
        </Section>
      )}
    </>
  )
}

function Held({ host, h, locked, onDone }: { host: HostRuntime; h: HeldTask; locked: boolean; onDone: () => void }) {
  const { busy, act } = useAct()
  const spawn = h.spawnRequest.length > 0
  return (
    <Row
      icon={Hourglass} name={spawn ? h.spawnName : h.about || h.body.split('\n')[0]!.slice(0, 120)} lines={[spawn ? h.waitWhy : t('For {to}, after {after}', { to: h.to, after: h.after })]} chips={h.paused && <Tag tone="need">{t('paused')}</Tag>}
      actions={!locked && <>
        <Btn disabled={busy} onClick={() => act(() => cancelHeldTask(host.client, h.id).then(onDone))}>{t('Drop')}</Btn>
        <Btn disabled={busy} onClick={() => act(() => sendHeldTask(host.client, h.id).then(onDone))}>{t('Send now')}</Btn>
      </>}
    />
  )
}

function Facts({ host, agent }: { host: HostRuntime; agent: Agent }) {
  const facts: [string, string][] = [
    [t('Role'), roleName(agent)],
    [t('Model'), [modelLabel(agent.observedModel || agent.model), agent.observedEffort || agent.effort].filter(Boolean).join(' ')],
    [t('Project'), repoName(agent.repo)],
    [t('Host'), host.info.name],
    [t('Branch'), agent.branch],
    [t('Worktree'), agent.worktree],
    [t('Session'), agent.sessionId],
    [t('Agent id'), agent.id],
    [t('Run id'), agent.runId],
  ]
  return <Group>{facts.filter(([, v]) => v).map(([n, v]) => <Fact key={n} name={n} value={v} />)}</Group>
}

/** What the agent it waits on is called. */
function waitName(host: HostRuntime, w: AgentWait): string | undefined {
  const s = host.store.getState()
  const on = waitedOn(s, w)
  return on && titleOf(s, on)
}

/** What it is doing: how full its conversation is, what it waits for, and its own list. */
function Progress({ host, agent }: { host: HostRuntime; agent: Agent }) {
  const read = useRead(host, `progress/${agent.id}`, () => getAgentProgress(host.client, agent.id), agent.state, 10_000)
  const p = read.value
  if (!p) return read.error ? <Problem why={read.error} onRetry={read.again} /> : <RowsSkeleton rows={2} />
  const ctx = p.supported ? contextMeter(p.contextTokens, p.contextWindow) : undefined
  const done = p.plan.filter((i) => i.status === 'completed').length
  return (
    <>
      {(p.wait || ctx) && <Group>
        {p.wait && <Row icon={Hourglass} name={waitSentence(p.wait, waitName(host, p.wait))} />}
        {ctx && <Row icon={Gauge} name={t('Conversation')} lines={[ctx.text]} />}
      </Group>}
      {p.plan.length > 0 && (
        <Section name={t('Its list')} count={t('{done} of {total}', { done, total: p.plan.length })}>
          <Group>{p.plan.map((i, n) => <Row key={n} mark={i.status === 'completed' ? <CircleCheck aria-hidden className="text-state-done" /> : i.status === 'in_progress' ? <CircleDot aria-hidden className="text-foreground" /> : <Circle aria-hidden />} name={<span className="font-normal">{i.content}</span>} />)}</Group>
        </Section>
      )}
    </>
  )
}

function Work({ host, agent }: { host: HostRuntime; agent: Agent }) {
  const read = useRead(host, `changes/${agent.id}`, () => getAgentChanges(host.client, agent.id), agent.state, 10_000)
  const c = read.value
  if (!c) return read.error ? <Problem why={read.error} onRetry={read.again} /> : <RowsSkeleton rows={2} />
  const summary = !c.available ? (c.reason ? tr(c.reason) : t('No git work to show')) : c.commits === 0 && c.files.length === 0 ? t('No changes yet') : [tn('{n} commit', '{n} commits', c.commits), c.unpushed > 0 && t('{n} not pushed', { n: c.unpushed }), c.uncommitted > 0 && t('{n} not committed', { n: c.uncommitted })].filter(Boolean).join(', ')
  const more = c.files.length - FILES
  return (
    <Section name={t('Changes')}>
      <Group>
        <Row icon={GitBranch} name={<span className="font-normal">{summary}</span>} />
        {c.files.slice(0, FILES).map((f) => (
          <li key={f.path} className="flex min-h-11 items-center gap-3.5 py-1.5 pr-4 pl-4 text-sm">
            <span className="w-[22px] shrink-0 text-center text-[12.5px] font-bold text-muted-foreground">{f.status}</span>
            <a href={`#/${encodeURIComponent(host.info.id)}/a/${encodeURIComponent(agent.id)}/changes/${f.path.split('/').map(encodeURIComponent).join('/')}`} className="min-w-0 flex-1 break-all hover:underline">{f.path}</a>
            <span className="shrink-0 tabular-nums"><span className="text-state-done">+{f.additions}</span> <span className="text-destructive">-{f.deletions}</span></span>
            {f.uncommitted && <Tag>{t('not committed')}</Tag>}
          </li>
        ))}
        {(more > 0 || c.truncated) && <Nothing>{c.truncated ? t('More files than are listed') : tn('{n} more file', '{n} more files', more)}</Nothing>}
      </Group>
    </Section>
  )
}

/** Its pull requests; a lead's are its whole run's. */
function Pulls({ host, agent }: { host: HostRuntime; agent: Agent }) {
  const byAgent = useHostState(host, (s) => s.pullRequests)
  const agents = useHostState(host, (s) => s.agents)
  const lead = agent.role === AgentRole.ROOT
  const all = Object.values(byAgent)
    .filter((a) => a.agentId === agent.id || (lead && agents[a.agentId]?.runId === agent.runId))
    .flatMap((a) => a.pullRequests.map((p) => ({ p, agentId: a.agentId, agent: a.agentName })))
    .sort((a, b) => Number(b.p.number - a.p.number))
  if (all.length === 0) return null
  return <Section name={t('Pull requests')} count={all.length}><Group>{all.map((x) => <PullRow key={`${x.agentId}/${x.p.url || x.p.number}`} host={host} {...x} />)}</Group></Section>
}
