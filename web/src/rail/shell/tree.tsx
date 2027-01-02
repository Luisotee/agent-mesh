import { ChevronRight, Ellipsis, Plus, SlidersHorizontal } from 'lucide-react'
import { useRef, useState, type FocusEvent, type PointerEvent } from 'react'
import { repoName } from '@/derive'
import { AgentRole, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { ActionMenu, RowContextMenu } from '@/components/ui/menu'
import { cn } from '@/lib/utils'
import { useLeadMenu, useAgentMenu, useProjectMenu } from '../menus'
import { leadAgents, otherRepo, type Lead, type Project, type Worker } from '../lists'
import { leadIcon, rank, roleIcon, statusOf, stepOf, teamWorks, toneStyle } from '../look'
import { Lights, glyphOf } from '../parts/activity'
import { Disc, NewDot } from '../parts/disc'
import { LeadSaid } from '../parts/lead-lights'
import { IconButton, ModelLine } from '../parts/bits'
import { href, newRoute } from '../router'
import type { HostLists } from '../use'
import { doing, endedWords, lastWord, leadLine, leadTitle } from '../words'
import { t, tn, tr } from '@/lang'

/** A project's leads in their list order: what needs the user first, then by when the user last wrote to its lead
 * (its start when they have not, as on an older host), newest first. */
export const ranked = (at: HostLists, p: Project): Lead[] => [...p.leads].sort((a, b) => Number(rank(a, at.lists.views[a.agent?.id ?? '']) !== 0) - Number(rank(b, at.lists.views[b.agent?.id ?? '']) !== 0) || b.wrote - a.wrote || b.created - a.created)

/** A project's leads by when the user last wrote to them, newest first, for where it opens: a run nobody asked
 * for goes last while another lead is here — but only until the user has written to it (`userWroteAt` set),
 * whatever its `unattended` rights still are. */
export const latest = (p: Project): Lead[] => {
  const last = (l: Lead) => l.run.unattended && !l.run.userWroteAt
  const attended = p.leads.some((l) => !last(l))
  return [...p.leads].sort((a, b) => Number(attended && last(a)) - Number(attended && last(b)) || b.wrote - a.wrote || b.created - a.created)
}

/**
 * A list's order, held while the pointer or the keyboard is in it, so no row moves away from under a click: new rows go to
 * the end, gone ones leave, and the order updates once it is left.
 */
export function useHeldOrder<T>(rows: T[], key: (row: T) => string) {
  const [pointer, setPointer] = useState(false)
  const [keyboard, setKeyboard] = useState(false)
  const shown = useRef<string[]>([])
  const at = (r: T) => (shown.current.indexOf(key(r)) + 1 || Infinity)
  const ordered = pointer || keyboard ? [...rows].sort((a, b) => (at(a) === at(b) ? 0 : at(a) - at(b))) : rows
  shown.current = ordered.map(key)
  const hold = {
    onPointerEnter: (e: PointerEvent) => e.pointerType === 'mouse' && setPointer(true),
    onPointerLeave: () => setPointer(false),
    onFocus: (e: FocusEvent) => setKeyboard(e.target.matches(':focus-visible')),
    onBlur: (e: FocusEvent) => !e.currentTarget.contains(e.relatedTarget) && setKeyboard(false),
  }
  return [ordered, hold] as const
}

/** A project: its name, then each lead with the agents under it. The project pane on a wide window, a tab on a phone. */
export function ProjectPane({ at, project, projects, open, phone = false }: { at: HostLists; project: Project; /** Every project, for their colours. */ projects: Project[]; /** The agent whose chat is open. */ open?: string; phone?: boolean }) {
  const menu = useProjectMenu(at, project)
  // One that is over keeps its row while its chat is open.
  const kept = project.earlier.filter((l) => open && l.agent?.id === open)
  const [leads, hold] = useHeldOrder(ranked(at, kept.length > 0 ? { ...project, leads: [...project.leads, ...kept] } : project), (l) => l.run.id)
  // Leads of other projects with an agent here, under the project they are of.
  const from = new Map<Project | undefined, Lead[]>() // lang:ok: generic type
  for (const l of project.also) {
    const p = at.lists.projects.find((x) => x.leads.includes(l))
    from.set(p, [...(from.get(p) ?? []), l])
  }
  return (
    <section aria-label={project.name} className={cn('flex min-h-0 flex-1 flex-col', phone ? 'px-3 pt-4' : 'px-3 pt-4 pl-3.5')}>
      <header className="flex items-start gap-1 pb-2 pl-3">
        <div className="min-w-0 flex-1">
          <h1 className={cn('truncate leading-tight font-bold tracking-tight text-tone', phone ? 'text-[28px]' : 'text-[26px]')}>{project.name}</h1>
          {project.parts.length > 0 && <p className="mt-0.5 text-[13px] text-muted-foreground">{leadsAcross(project.parts.length)}</p>}
        </div>
        {!project.general && (
          <>
            <IconButton icon={SlidersHorizontal} label={t("Project settings")} onClick={menu.settings} />
            <ActionMenu align="end" entries={menu.entries} trigger={<IconButton icon={Ellipsis} label={t("More")} />} />
          </>
        )}
      </header>
      <div className={cn('min-h-0 flex-1 overflow-y-auto overscroll-contain', phone ? '-mx-1 px-1 pb-28' : '-mr-2 pr-2 pb-4')}>
        {!phone && (
          <a href={href(newRoute(project))} className="mb-3 flex h-[42px] items-center justify-center gap-2 rounded-[13px] bg-tone text-[15px] font-bold text-ink transition-[filter,scale] duration-150 hover:brightness-105 active:scale-[0.98]">
            <Plus aria-hidden className="size-[18px]" strokeWidth={2.6} /> {t('New lead')}
          </a>
        )}
        <div className="relative">
          <ul {...hold} className="flex flex-col gap-2">
            {leads.map((l) => <LeadRows key={l.run.id} at={at} project={project} projects={projects} lead={l} open={open} />)}
          </ul>
          <Lights at={at} />
        </div>
        {leads.length === 0 && <p className="px-3 py-4 text-sm leading-relaxed text-muted-foreground">{nothing(project)}</p>}
        {/* A super project with no lead of its own shows those of its projects. */}
        {leads.length === 0 && project.parts.filter((x) => x.leads.length > 0).map((x) => (
          <Slim key={x.key} label={x.name}>
            {ranked(at, x).map((l) => <div key={l.run.id} style={toneStyle(x, projects)}><LeadRow at={at} project={x} lead={l} open={open} /></div>)}
          </Slim>
        ))}
        {[...from].map(([p, rows]) => (
          <Slim key={p?.key ?? ''} label={p ? t('Works here from {name}', { name: p.name }) : t('Also working here')}>
            {rows.map((l) => <div key={l.run.id} style={p && toneStyle(p, projects)}><LeadRow at={at} project={p ?? project} lead={l} open={open} /></div>)}
          </Slim>
        ))}
        <Finished older={at.older} onOpen={at.host.readOlderRuns}>{project.earlier.filter((l) => !kept.includes(l)).map((l) => <LeadRow key={l.run.id} at={at} project={project} lead={l} open={open} />)}</Finished>
      </div>
    </section>
  )
}

function leadsAcross(n: number): string {
  switch (n) {
    case 2: return t('Leads across both projects')
    case 3: return t('Leads across all three projects')
    case 4: return t('Leads across all four projects')
    case 5: return t('Leads across all five projects')
    case 6: return t('Leads across all six projects')
    case 7: return t('Leads across all seven projects')
    case 8: return t('Leads across all eight projects')
    case 9: return t('Leads across all nine projects')
    case 10: return t('Leads across all ten projects')
    default: return tn('Leads across {n} project', 'Leads across all {n} projects', n)
  }
}

function nothing(p: Project): string {
  if (p.general && p.earlier.length === 0) return t('For work that belongs to no project: a search, your browser or mail, this computer, agent-mesh itself.')
  if (p.group) return t('No lead works across these projects yet.')
  return p.earlier.length > 0 ? t('Nothing is running here.') : t('No lead yet. A lead takes a task, splits it and hands parts to other agents.')
}

/** A folded group of rows under a slim header; a long one opens ten at a time. */
function Slim({ label, children, closed = false, max = Infinity, onOpen }: { label: string; children: React.ReactNode[]; closed?: boolean; max?: number; onOpen?: () => void }) {
  const [shown, setShown] = useState(closed ? 0 : max)
  return (
    <div className="mt-3">
      <button type="button" aria-expanded={shown > 0} onClick={() => (shown > 0 ? setShown(0) : (onOpen?.(), setShown(max)))} className="flex h-9 w-full cursor-pointer items-center gap-2 rounded-lg px-3 text-left text-sm text-muted-foreground hover:text-foreground coarse:h-11">
        <ChevronRight aria-hidden className={cn('size-4 transition-transform duration-150 motion-reduce:transition-none', shown > 0 && 'rotate-90')} />
        {label}
      </button>
      <ul className="flex flex-col gap-1">{children.slice(0, shown)}</ul>
      {shown > 0 && children.length > shown && <button type="button" onClick={() => setShown(shown + max)} className="h-9 cursor-pointer px-3 text-sm text-muted-foreground hover:text-foreground coarse:h-11">{t('{n} more', { n: children.length - shown })}</button>}
    </div>
  )
}

/** The leads that are over. The older runs are read when it is opened; until then whose they are is unknown, so none are counted. */
export function Finished({ older, onOpen, children }: { older: number; onOpen: () => void; children: React.ReactNode[] }) {
  const n = children.length
  if (n === 0 && older === 0) return null
  return <Slim label={older === 0 ? t('{n} finished', { n }) : n > 0 ? t('Finished') : t('Older runs')} max={10} closed onOpen={onOpen}>{children}</Slim>
}

/** Where each row's line comes from: one step in for each level. */
const STEP = 36

function LeadRows({ at, project, projects, lead, open }: { at: HostLists; project: Project; projects: Project[]; lead: Lead; open?: string }) {
  const under: { agent: Agent; level: number; last: boolean; elsewhere?: boolean; /** The row it hangs under, for the lights. */ parent?: string }[] = []
  const add = (workers: Worker[], helpers: Agent[], level: number, parent?: string) => {
    const n = workers.length + helpers.length
    helpers.forEach((agent, i) => under.push({ agent, level, last: i === n - 1, parent }))
    workers.forEach((w, i) => {
      under.push({ agent: w.agent, level, last: helpers.length + i === n - 1, elsewhere: w.elsewhere, parent })
      add(w.workers, w.helpers, level + 1, w.agent.id)
    })
  }
  add(lead.workers, lead.helpers, 0, lead.agent?.id)
  // One that ended keeps its row while its chat is open.
  const kept = lead.finished.find((a) => a.id === open)
  if (kept) under.push({ agent: kept, level: 0, last: true })
  const done = lead.finished.filter((a) => a !== kept)
  const [more, setMore] = useState(0)
  const rows = done.slice(0, more)
  return (
    <li data-tree>
      <LeadRow at={at} project={project} lead={lead} open={open} />
      {(under.length > 0 || done.length > 0) && (
        <ul aria-label={t('Agents under {title}', { title: leadTitle(lead, at.lists) })}>
          {under.map((u, i) => <AgentRow key={u.agent.id} at={at} agent={u.agent} repo={otherRepo(at.lists, u.agent, lead)} projects={projects} level={u.level} parent={u.parent} open={open} elsewhere={u.elsewhere} last={u.level > 0 ? u.last : done.length === 0 && !under.slice(i + 1).some((x) => x.level === 0)} through={u.level > 0 && (done.length > 0 || under.slice(i + 1).some((x) => x.level === 0))} />)}
          {done.length > 0 && (
            <li className="relative">
              <Elbow level={0} last={rows.length === 0} half={20} />
              <button type="button" aria-expanded={more > 0} onClick={() => setMore(more > 0 ? 0 : 10)} style={{ marginLeft: STEP + 34 }} className="flex h-10 cursor-pointer items-center gap-2 rounded-lg pr-3 text-sm text-muted-foreground hover:text-foreground coarse:h-11">
                <ChevronRight aria-hidden className={cn('size-4 transition-transform duration-150 motion-reduce:transition-none', more > 0 && 'rotate-90')} />
                {endedWords(done.length, done.filter((a) => lastWord(at.host.store.getState(), at.lists, a)[0] === 'Failed').length)}
              </button>
            </li>
          )}
          {rows.map((a, i) => <AgentRow key={a.id} at={at} agent={a} repo={otherRepo(at.lists, a, lead)} projects={projects} level={0} open={open} last={i === rows.length - 1 && done.length <= more} ended />)}
          {rows.length > 0 && done.length > more && (
            <li className="relative"><Elbow level={0} last half={20} /><button type="button" onClick={() => setMore(more + 10)} style={{ marginLeft: STEP + 34 }} className="h-10 cursor-pointer text-sm text-muted-foreground hover:text-foreground coarse:h-11">{t('{n} more', { n: done.length - more })}</button></li>
          )}
        </ul>
      )}
    </li>
  )
}

/** The line from a row to the one it is under. */
function Elbow({ level, last, half, bright = false }: { level: number; last: boolean; half: number; bright?: boolean }) {
  const x = 41 + level * STEP
  const stroke = bright ? 'border-tone' : 'border-tone/32'
  return (
    <span aria-hidden className="pointer-events-none">
      <span className={cn('absolute top-0 w-5 rounded-bl-lg border-b-2 border-l-2', stroke)} style={{ left: x, height: half }} />
      {!last && <span className="absolute top-0 bottom-0 border-l-2 border-tone/32" style={{ left: x }} />}
    </span>
  )
}

export function LeadRow({ at, project, lead, open, named = false }: { at: HostLists; project: Project; lead: Lead; open?: string; /** Say its project, in a list of several. */ named?: boolean }) {
  const menu = useLeadMenu(at, lead)
  const s = at.host.store.getState()
  const a = lead.agent
  const view = a && at.lists.views[a.id]
  const title = leadTitle(lead, at.lists)
  const status = a ? statusOf(a, view, true) : { working: false }
  const picked = !!a && a.id === open
  const body = (
    <>
      <Disc icon={leadIcon(lead, project)} size={52} lead lit={teamWorks(lead, at.lists)} status={status} questions={lead.needs} says={a && doing(s, at.lists, a)} />
      <span className="min-w-0 flex-1">
        <span className="flex items-start gap-1.5">
          <span className={cn('line-clamp-2 min-w-0 flex-1 text-[15px] leading-5', lead.unread ? 'font-extrabold' : 'font-semibold')}>{title}</span>
          {lead.unread && <NewDot className="mt-1.5" />}
        </span>
        <span className={cn('mt-0.5 block truncate text-[13.5px]', status.badge === 'need' ? 'font-medium text-needtx' : 'text-muted-foreground')}>{a ? leadLine(s, at.lists, lead) : t('No agent yet')}</span>
        {a && <span className="mt-0.5 flex min-w-0 items-center gap-1.5">{named && <span className="shrink-0 text-[13px] font-semibold text-tone">{project.name}</span>}<ModelLine agent={a} /><LeadSaid agent={a.id} /></span>}
      </span>
    </>
  )
  const look = cn('flex min-h-[76px] items-center gap-3 rounded-2xl py-2 pr-3 pl-4 transition-colors', picked ? 'bg-picked' : a && 'hover:bg-picked/50')
  if (!a) return <div className={look}>{body}</div>
  return (
    <RowContextMenu entries={menu}>
      <a href={href({ at: 'agent', host: lead.hostId, agent: a.id })} data-agent={a.id} data-lead={a.id} aria-current={picked ? 'page' : undefined} className={look}>{body}</a>
    </RowContextMenu>
  )
}

function AgentRow({ at, agent: a, repo, projects, level, last, through = false, open, elsewhere = false, ended = false, parent }: { at: HostLists; agent: Agent; parent?: string; /** Its repo, when that is not its lead's. */ repo?: Project; projects?: Project[]; level: number; last: boolean; /** The line of the level above goes on past it. */ through?: boolean; open?: string; elsewhere?: boolean; ended?: boolean }) {
  const menu = useAgentMenu(at, a)
  const s = at.host.store.getState()
  const view = at.lists.views[a.id]
  const status = ended ? { working: false } : statusOf(a, view, false)
  const picked = a.id === open
  const word = ended ? lastWord(s, at.lists, a)[0] : doing(s, at.lists, a)
  return (
    <li className="relative">
      <Elbow level={level} last={last} half={repo ? 27 : 30} bright={status.working} />
      {through && <span aria-hidden className="absolute top-0 bottom-0 border-l-2 border-tone/32" style={{ left: 41 }} />}
      <RowContextMenu entries={menu}>
        <a href={href({ at: 'agent', host: at.host.info.id, agent: a.id })} data-agent={a.id} data-parent={parent} data-level={level} aria-current={picked ? 'page' : undefined} style={{ ...(repo && toneStyle(repo, projects ?? [])), marginLeft: STEP + 24 + level * STEP }} className={cn('flex min-h-[60px] gap-2.5 rounded-xl py-1.5 pr-2.5 pl-2 transition-colors', repo ? 'items-start' : 'items-center', picked ? 'bg-picked' : 'hover:bg-picked/50', ended && 'opacity-75')}>
          <Disc icon={roleIcon(a)} size={42} status={status} does={a.role === AgentRole.ROOT ? undefined : glyphOf(word)} says={word} step={stepOf(a)} />
          <span className="min-w-0 flex-1">
            <span className="block truncate text-[15px] leading-5 font-semibold">{view?.name ?? a.name}</span>
            {repo ? (
              <>
                <span className="mt-0.5 flex min-w-0 items-center gap-2 text-[13px]">
                  <span className="shrink-0 font-semibold text-tone">{repo.name}</span>
                  <span className={cn('min-w-0 flex-1 truncate', status.badge === 'need' ? 'text-needtx' : 'text-muted-foreground')}>{tr(word)}</span>
                </span>
                <ModelLine agent={a} className="mt-0.5" />
              </>
            ) : (
              <span className="mt-0.5 flex min-w-0 items-center gap-2 text-[13px]">
                <span className={cn('max-w-[70%] shrink-0 truncate', status.badge === 'need' ? 'text-needtx' : 'text-muted-foreground')}>{tr(word)}</span>
                <ModelLine agent={a} className="shrink" />
              </span>
            )}
            {elsewhere && !repo && <span className="block truncate text-xs text-muted-foreground">{t('in {repo}', { repo: repoName(a.repo) })}</span>}
          </span>
        </a>
      </RowContextMenu>
    </li>
  )
}

/** How many agents under a lead are at work, and how many wait for the user. */
export function atWork(at: HostLists, lead: Lead): { working: number; waiting: number } {
  const under = leadAgents(lead).filter((a) => a !== lead.agent)
  return { working: under.filter((a) => statusOf(a, at.lists.views[a.id], false).working).length, waiting: under.filter((a) => at.lists.asking.has(a.id)).length }
}
