import { FileText, GitPullRequest, MessageSquare, SquarePen } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import { getAgentChanges, getAgentFileDiff, openInEditor } from '@/actions'
import { Skeleton } from '@/components/ui/skeleton'
import { useApp } from '@/context'
import type { GetAgentChangesResponse, GetAgentFileDiffResponse } from '@/gen/agentmesh/v1/mesh_pb'
import { AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { cn } from '@/lib/utils'
import { refusal } from '@/models'
import { say } from '../chat/state'
import type { Lead } from '../lists'
import { go, type Route } from '../router'
import type { HostLists } from '../use'
import { Head, Nothing, Pill } from './parts'
import { t, tn, tr } from '@/lang'

/** How often the worktrees are read again while the panel is open: each reading is a few git commands on the host. */
const PAUSE = 10_000

/** The run's agents that have a worktree of their own to read. */
function worktrees(at: HostLists, lead: Lead | undefined, open: Agent): Agent[] {
  const all = Object.values(at.host.store.getState().agents)
  return all
    .filter((a) => (lead ? a.runId === lead.run.id : a.id === open.id) && (a !== lead?.agent || a.id === open.id) && a.worktree && !a.archived && (a.state !== AgentState.RETIRED || a.id === open.id))
    .sort((a, b) => Number((a.createdAt?.seconds ?? 0n) - (b.createdAt?.seconds ?? 0n)) || a.id.localeCompare(b.id))
}

/** The files the agents changed, and the picked one's diff. The address names the open agent's file, so a diff can be linked to. */
export function Changes({ at, lead, open, route }: { at: HostLists; lead?: Lead; open: Agent; route: Extract<Route, { at: 'agent' }> }) {
  const app = useApp()
  const { client, store, info } = at.host
  const agents = worktrees(at, lead, open)
  const ids = agents.map((a) => a.id).join(' ')
  const [read, setRead] = useState<Record<string, GetAgentChangesResponse>>({})
  const [done, setDone] = useState(false)
  const [failed, setFailed] = useState('')
  const [tick, setTick] = useState(0)
  useEffect(() => {
    let alive = true
    const turn = async () => {
      if (document.hidden) return
      let why = ''
      await Promise.all(ids.split(' ').filter(Boolean).map(async (id) => {
        const name = () => at.lists.views[id]?.name ?? id
        try {
          const r = await getAgentChanges(client, id)
          if (!r.available) why = t('{name}: {reason}', { name: name(), reason: tr(r.reason) })
          if (alive) setRead((x) => ({ ...x, [id]: r }))
        } catch (e) {
          why = t('{name}: {reason}', { name: name(), reason: say(e) })
        }
      }))
      if (alive) (setFailed(why), setDone(true), setTick((n) => n + 1))
    }
    void turn()
    const timer = setInterval(() => void turn(), PAUSE)
    return () => {
      alive = false
      clearInterval(timer)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [client, ids])

  const [picked, setPicked] = useState<{ agent: string; file?: string }>({ agent: open.id })
  useEffect(() => setPicked({ agent: open.id }), [open.id])
  const changed = agents.filter((a) => (read[a.id]?.files.length ?? 0) > 0)
  const agent = changed.find((a) => a.id === picked.agent) ?? changed.find((a) => a.id === open.id) ?? changed[0]
  const files = agent ? read[agent.id]!.files : []
  const wanted = agent?.id === open.id ? route.file : picked.file
  const file = files.find((f) => f.path === wanted) ?? files[0]
  const diff = useDiff(at, agent?.id, file?.path, tick)

  if (!agent || !file)
    return (
      <>
        <Head title={t('Changes')} />
        {!done ? <div role="status" aria-label={t('Reading the worktrees')} className="flex flex-col gap-2">{[0, 1, 2].map((i) => <Skeleton key={i} className="h-7 rounded-lg" />)}</div> : <Nothing>{failed || t('No changes')}</Nothing>}
      </>
    )
  const r = read[agent.id]!
  const s = store.getState()
  const pr = s.pullRequests[agent.id]?.pullRequests.find((p) => p.state === 'open') ?? s.pullRequests[agent.id]?.pullRequests[0]
  const pick = (path: string) => (agent.id === open.id ? go({ ...route, view: 'changes', file: path }, true) : setPicked({ agent: agent.id, file: path }))
  const askAbout = () => {
    app.store.setState({ composerFill: { agentId: open.id, text: `${file.path} ` } })
    if (route.view) go({ at: 'agent', host: info.id, agent: open.id })
  }
  return (
    <>
      <Head title={t('Changes')} note={tn('{count} file', '{count} files', files.length, { count: `${files.length}${r.truncated ? '+' : ''}` })}>
        <Counts add={files.reduce((n, f) => n + f.additions, 0)} del={files.reduce((n, f) => n + f.deletions, 0)} className="text-sm" />
      </Head>
      {failed && <p role="alert" className="shrink-0 text-[13px] text-state-needs">{failed}</p>}
      {(changed.length > 1 || agent.id !== open.id) && <div className="flex shrink-0 flex-wrap gap-2">{changed.map((a) => <Pill key={a.id} on={a.id === agent.id} onClick={() => setPicked({ agent: a.id })}>{at.lists.views[a.id]?.name ?? a.name}</Pill>)}</div>}
      <ul aria-label={t('Changed files')} className="max-h-[203px] shrink-0 overflow-y-auto overscroll-contain coarse:max-h-[220px]">
        {files.map((f) => (
          <li key={f.path}>
            <button type="button" title={f.path} aria-pressed={f === file} onClick={() => pick(f.path)} className={cn('flex h-[29px] w-full cursor-pointer items-center gap-2.5 rounded-[9px] px-2.5 text-left text-[13.5px] coarse:h-11', f === file ? 'bg-foreground/13 font-semibold' : 'font-medium hover:bg-soft')}>
              <FileText aria-hidden className="size-[15px] shrink-0 text-muted-foreground" />
              <span className={cn('min-w-0 flex-1 truncate', f.status === 'deleted' && 'line-through')}>{f.path.split('/').pop()}<span className="ml-2 text-xs font-normal text-muted-foreground">{f.path.split('/').slice(0, -1).join('/')}</span></span>
              <Counts add={f.additions} del={f.deletions} className="text-[12.5px]" />
            </button>
          </li>
        ))}
      </ul>
      <Diff of={`${agent.id}/${file.path}`} {...diff} />
      <div className="flex shrink-0 flex-wrap gap-2">
        {pr?.url && <a href={pr.url} target="_blank" rel="noreferrer" className="flex h-[30px] items-center gap-1.5 rounded-[10px] bg-soft px-3 text-[13.5px] font-semibold hover:bg-hover coarse:h-11"><GitPullRequest aria-hidden className="size-[15px]" />#{pr.number}</a>}
        {s.daemon?.capabilities.includes('editor') && <Pill onClick={() => void openInEditor(client, agent.id, file.status === 'deleted' ? '' : file.path).catch((e: unknown) => app.notify(refusal(e), 'error'))}><SquarePen aria-hidden /> {t('Open in editor')}</Pill>}
        <Pill onClick={askAbout}><MessageSquare aria-hidden /> {t('Ask about this')}</Pill>
      </div>
    </>
  )
}

const Counts = ({ add, del, className }: { add: number; del: number; className?: string }) => (
  <span className={cn('flex shrink-0 gap-2 font-semibold tabular-nums', className)}><span className="text-state-done">+{add}</span><span className="text-destructive">−{del}</span></span>
)

interface Shown { diff?: GetAgentFileDiffResponse; error?: string }
function useDiff(at: HostLists, agent: string | undefined, path: string | undefined, tick: number): Shown {
  const [state, setState] = useState<Shown & { of?: string }>({})
  const of = `${agent}/${path}`
  const { client } = at.host
  useEffect(() => {
    if (!agent || path === undefined) return
    let alive = true
    getAgentFileDiff(client, agent, path).then((diff) => alive && setState((s) => (s.of === of && s.diff?.diff === diff.diff ? s : { of, diff })), (e: unknown) => alive && setState({ of, error: /unimplemented/i.test(String(e)) ? t('The host needs an update to show a file’s diff') : say(e) }))
    return () => void (alive = false)
  }, [client, agent, path, tick, of])
  return state.of === of ? state : {}
}

interface Line { kind: 'add' | 'del' | 'same' | 'hunk'; text: string; old?: number; now?: number }
/** A unified diff's lines, each with its number on either side; git's header lines are left out. */
function linesOf(diff: string): Line[] {
  const out: Line[] = []
  let [old, now, inside] = [0, 0, false]
  for (const l of diff.split('\n')) {
    const hunk = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@ ?(.*)$/.exec(l)
    if (hunk) {
      ;[old, now, inside] = [Number(hunk[1]), Number(hunk[2]), true]
      if (out.length > 0 || hunk[3]) out.push({ kind: 'hunk', text: hunk[3]! })
    } else if (!inside || l.startsWith('\\')) continue
    else if (l[0] === '+') out.push({ kind: 'add', text: l.slice(1), now: now++ })
    else if (l[0] === '-') out.push({ kind: 'del', text: l.slice(1), old: old++ })
    else if (l[0] === ' ') out.push({ kind: 'same', text: l.slice(1), old: old++, now: now++ })
  }
  return out
}
const FILL: Record<Line['kind'], string> = { add: 'bg-state-done/14', del: 'bg-destructive/14', same: '', hunk: 'bg-soft text-muted-foreground' }
/** Of a very long diff this many lines are drawn; the rest on request. */
const DRAWN = 1500

function Diff({ of, diff: d, error }: Shown & { of: string }) {
  const lines = useMemo(() => linesOf(d?.diff ?? ''), [d?.diff])
  const [all, setAll] = useState('')
  const note = error ?? (!d ? t('Reading the diff') : d.binary ? t('A binary file: no diff to show') : d.truncated ? t('Cut at 512 KB') : tr(d.reason))
  const shown = all === of ? lines : lines.slice(0, DRAWN)
  return (
    <div key={of} tabIndex={0} role="region" aria-label={t('Diff')} className="min-h-40 flex-1 overflow-auto overscroll-contain rounded-[14px] bg-term font-mono text-[12.5px] leading-5">
      {note && <p role={error ? 'alert' : 'status'} className="sticky left-0 px-3.5 py-2 font-sans text-[13px] text-muted-foreground">{note}</p>}
      <div className="w-max min-w-full py-1.5">
        {shown.map((l, i) => (
          <div key={i} className={cn('flex pr-4', FILL[l.kind])}>
            <span aria-hidden className="w-11 shrink-0 pr-3 text-right text-muted-foreground select-none">{l.now ?? l.old ?? ''}</span>
            <span aria-hidden className={cn('w-4 shrink-0 select-none', l.kind === 'add' ? 'text-state-done' : 'text-destructive')}>{l.kind === 'add' ? '+' : l.kind === 'del' ? '−' : ''}</span>
            {l.kind === 'del' ? <del className="whitespace-pre no-underline">{l.text || ' '}</del> : l.kind === 'add' ? <ins className="whitespace-pre no-underline">{l.text || ' '}</ins> : <span className="whitespace-pre">{l.text || ' '}</span>}
          </div>
        ))}
      </div>
      {shown.length < lines.length && <button type="button" onClick={() => setAll(of)} className="sticky left-0 h-9 cursor-pointer px-3.5 font-sans text-[13px] font-semibold hover:underline coarse:h-11">{tn('{n} more lines', '{n} more lines', lines.length - shown.length)}</button>}
    </div>
  )
}
