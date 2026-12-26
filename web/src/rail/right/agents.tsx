import { useEffect, useRef, useState } from 'react'
import { getAgentProgress, readTranscript } from '@/actions'
import { contextMeter, planSummary } from '@/agent-work'
import type { GetAgentProgressResponse } from '@/gen/agentmesh/v1/mesh_pb'
import { TranscriptKind, type TranscriptEntry } from '@/gen/agentmesh/v1/chat_pb'
import { AgentRole, AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { leadAgents, otherRepo, type Lead, type Project } from '../lists'
import { roleIcon, statusOf, stepOf, toneStyle } from '../look'
import { glyphOf } from '../parts/activity'
import { ModelLine } from '../parts/bits'
import { Disc } from '../parts/disc'
import { href } from '../router'
import { Ring } from '../shell/limits'
import { everyProject } from '../shell/rail'
import { useLists, type HostLists } from '../use'
import { deedLine, doing, roleName } from '../words'
import { Head, Nothing, Steps } from './parts'
import { t, tn, tr } from '@/lang'

const LINES = 3
const PAUSE = 3000

interface Read { progress?: GetAgentProgressResponse; lines: string[]; seen: string }
const seenOf = (a: Agent) => `${a.state}/${a.lastActivity?.seconds}/${a.lastActivity?.nanos}`
const first = (t: string) => t.split('\n').map((l) => l.trim()).find(Boolean)?.slice(0, 160)
const lineOf = (e: TranscriptEntry) => (e.kind === TranscriptKind.TOOL_CALL ? deedLine(e.tool, e.toolInput) : e.kind === TranscriptKind.ASSISTANT ? first(e.text)?.replace(/^#+ /, '').replace(/\*\*|`/g, '') : undefined)

/** Reads the agents at work, and those that did something since they were last read, for as long as the panel is open. */
function useReads(at: HostLists, agents: Agent[]): Record<string, Read> {
  const [reads, setReads] = useState<Record<string, Read>>({})
  const now = useRef({ agents, reads })
  now.current = { agents, reads }
  const { client } = at.host
  useEffect(() => {
    let alive = true
    let timer: ReturnType<typeof setTimeout>
    const turn = async () => {
      const due = document.hidden ? [] : now.current.agents.filter((a) => a.state === AgentState.WORKING || now.current.reads[a.id]?.seen !== seenOf(a))
      await Promise.all(due.map(async (a) => {
        const [progress, tail] = await Promise.all([getAgentProgress(client, a.id).catch(() => undefined), readTranscript(client, a.id, -1n, true, 48 << 10).catch(() => undefined)])
        if (alive) setReads((r) => ({ ...r, [a.id]: { progress: progress ?? r[a.id]?.progress, lines: tail ? tail.entries.map(lineOf).filter((l) => l !== undefined).slice(-LINES) : (r[a.id]?.lines ?? []), seen: progress && tail ? seenOf(a) : '' } }))
      }))
      if (alive) timer = setTimeout(() => void turn(), PAUSE)
    }
    void turn()
    return () => {
      alive = false
      clearTimeout(timer)
    }
  }, [client])
  return reads
}

/** The lead's agents as they work: what each does, how far its plan is, and the last it did. */
export function Agents({ at, lead }: { at: HostLists; lead: Lead }) {
  const projects = everyProject(useLists())
  const views = at.lists.views
  const status = (a: Agent) => statusOf(a, views[a.id], false)
  const rank = (a: Agent) => (status(a).badge === 'need' ? 0 : status(a).working ? 1 : 2)
  const agents = leadAgents(lead).filter((a) => a !== lead.agent).sort((a, b) => rank(a) - rank(b))
  const reads = useReads(at, agents)
  const working = agents.filter((a) => status(a).working).length
  return (
    <>
      <Head title={t('Agents')} note={working > 0 ? tn('{n} working', '{n} working', working) : ''} />
      <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto overscroll-contain">
        {agents.length === 0 && <Nothing>{t('No agent at work')}</Nothing>}
        {agents.map((a) => <Card key={a.id} at={at} agent={a} repo={otherRepo(at.lists, a, lead)} projects={projects} read={reads[a.id]} />)}
      </div>
    </>
  )
}

function Card({ at, agent: a, repo, projects, read }: { at: HostLists; agent: Agent; /** Its repo, when that is not its lead's. */ repo?: Project; projects: Project[]; read?: Read }) {
  const s = at.host.store.getState()
  const v = at.lists.views[a.id]
  const p = read?.progress
  const context = p && contextMeter(p.contextTokens, p.contextWindow)
  const plan = p && planSummary(p.plan)
  return (
    <a href={href({ at: 'agent', host: at.host.info.id, agent: a.id })} aria-label={t('{name}, {role}, {doing}', { name: v?.name ?? a.name, role: tr(roleName(a)), doing: tr(doing(s, at.lists, a)) })} style={repo && toneStyle(repo, projects)} className="flex shrink-0 flex-col gap-[11px] rounded-2xl bg-background/50 max-md:bg-card px-4 py-[15px] transition-colors hover:bg-background">
      <span className="flex items-center gap-3">
        <Disc icon={roleIcon(a)} size={46} status={statusOf(a, v, false)} does={a.role === AgentRole.ROOT ? undefined : glyphOf(doing(s, at.lists, a))} says={doing(s, at.lists, a)} step={stepOf(a)} />
        <span className="min-w-0 flex-1"><span className="block truncate text-[15px] font-bold">{v?.name ?? a.name}</span><span className="mt-0.5 flex min-w-0 items-center gap-2 text-[12.5px]">{repo && <span className="shrink-0 font-semibold text-tone">{repo.name}</span>}<ModelLine agent={a} className="shrink text-[12.5px]" /></span></span>
        {context && <span title={t('Context: {text}', { text: context.text })} className="flex items-center gap-1.5 text-[12.5px] text-muted-foreground tabular-nums"><Ring percent={context.pct} size={18} />{context.pct}%</span>}
      </span>
      <span className="line-clamp-3 text-sm"><b>{tr(doing(s, at.lists, a))}</b> {plan?.current}</span>
      {plan && plan.total > 0 && <span className="flex items-center gap-2.5"><Steps total={plan.total} done={plan.done} now={!!plan.current} /><span className="text-[12.5px] font-semibold text-muted-foreground tabular-nums">{t('{done} of {total}', { done: plan.done, total: plan.total })}</span></span>}
      {read && read.lines.length > 0 && <span className="flex flex-col rounded-[10px] bg-term px-3 py-2 font-mono text-xs leading-5 text-muted-foreground">{read.lines.map((l, i) => <span key={i} className="truncate">{l}</span>)}</span>}
    </a>
  )
}
