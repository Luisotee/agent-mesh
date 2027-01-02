import { ChevronDown, ChevronUp, FolderPlus, LayoutGrid, Plus, Waypoints } from 'lucide-react'
import { useRef, useState, type DragEvent, type KeyboardEvent, type ReactNode } from 'react'
import { useApp, useAppState } from '@/context'
import { RowContextMenu } from '@/components/ui/menu'
import { cn } from '@/lib/utils'
import { MANY, addToGroup, fold, groupAndName, setLook, shelf, takeOut, tell, useFolded } from '../groups'
import { isUnread, needsOf, type Project } from '../lists'
import { isQuiet, projectIcon, toneStyle } from '../look'
import { hiddenKey, useProjectMenu } from '../menus'
import { LeadBadges } from '../parts/activity'
import { cards, signOf } from '../cards'
import { Count, GroupTile, Says, Tile, Working } from '../parts/disc'
import { MORE } from '../parts/lead-lights'
import { useStarting } from '../new/starts'
import { canStartProject } from '../new/where'
import { href, projectRoute } from '../router'
import type { HostLists } from '../use'
import { t } from '@/lang'

/** Every lead of a super project's tile: those across it and those of its repos. */
export const allLeads = (p: Project) => [...p.leads, ...p.parts.flatMap((x) => x.leads)]
/** New for the user, with no lead of it asking: the badge says that. */
export const isNew = (p: Project) => needsOf(p) === 0 && isUnread(p)

export interface OnRail { at: HostLists; project: Project }

/** The projects with a place, beside General, which has its own: what waits for the user always; else what the user pinned, first, then what has a lead. The repos of a super project are in its frame. */
export function useRail(all: HostLists[], /** The open project's key: its tile stays, whatever goes on there. */ open?: string): { tiles: OnRail[]; others: OnRail[] } {
  const hidden = useAppState((s) => s.hidden)
  const rows = all.flatMap((at) => at.lists.projects.filter((p) => !p.within && !p.general).map((project) => ({ at, project })))
  const on = ({ project: p }: OnRail) => needsOf(p) > 0 || ((!isQuiet(p) || p.key === open) && !hidden[p.hostId]?.includes(hiddenKey(p)))
  const tiles = rows.filter(on).sort((a, b) => Number(b.project.shown) - Number(a.project.shown))
  return { tiles, others: rows.filter((r) => !on(r)) }
}

/** What a tile says while a card of one of these leads is up: a question that still waits wins over its news. */
const useSign = (host: string, leads: Project['leads'], needs: number) => {
  const sign = cards((s) => signOf(s.list, host, leads.map((l) => l.run.id)))
  return sign && needs > 0 ? 'asks' : sign
}

/** The computer from before General whose Operator has a place of its own: a connected one first. */
export const operatorHost = (all: HostLists[]) => {
  const old = all.filter((h) => !h.lists.general && (!!h.lists.operator || !!h.host.store.getState().daemon))
  return old.find((h) => h.up) ?? old[0]
}
export const hasOperator = (all: HostLists[]) => !!operatorHost(all)

/** Every project of the computers, for what is given out among them (colours, icons). */
export const everyProject = (all: HostLists[]) => all.flatMap((h) => h.lists.projects)

/** What is dragged over the rail, and what it is over. */
interface Drag { from: OnRail; over?: string }

export function Rail({ all, open, page }: { all: HostLists[]; /** The open project's key. */ open?: string; page?: 'operator' | 'all' | 'new' | 'new-project' }) {
  const app = useApp()
  const { tiles, others } = useRail(all, open)
  const projects = everyProject(all)
  const homes = all.flatMap((at) => (at.lists.general ? [{ at, project: at.lists.general }] : []))
  const lead = all.find((h) => h.lists.operator?.agent)?.lists.operator
  const starting = useStarting()
  const [drag, setDrag] = useState<Drag>()
  const nav = useRef<HTMLElement>(null)

  /** A repo is dropped on another, or on a super project or a repo of it; beside them all it leaves the one it is in. */
  const drop = (to?: OnRail) => {
    const from = drag?.from
    setDrag(undefined)
    if (!from) return
    const p = from.project
    const group = to && (to.project.group ? to.project : to.project.within)
    if (group ? group === p.within : !to && !p.within) return
    if (group) void tell(app, addToGroup(from.at.host, group.group!, [p.repo]))
    else if (to) void tell(app, groupAndName(from.at.host, [to.project, p]))
    else void tell(app, takeOut(from.at.host, p.repo))
  }
  const dnd: Dnd = {
    drag,
    start: (from) => setDrag({ from }),
    end: () => setDrag(undefined),
    over: (key) => drag && drag.over !== key && setDrag({ ...drag, over: key }),
    drop,
  }
  const arrows = (e: KeyboardEvent) => {
    if ((e.key !== 'ArrowDown' && e.key !== 'ArrowUp') || e.target instanceof HTMLInputElement) return
    const stops = [...(nav.current?.querySelectorAll<HTMLElement>('a[href]') ?? [])]
    const next = stops[stops.indexOf(document.activeElement as HTMLElement) + (e.key === 'ArrowDown' ? 1 : -1)]
    if (next) (e.preventDefault(), next.focus())
  }
  return (
    <nav
      ref={nav}
      aria-label={t("Projects")}
      onKeyDown={arrows}
      onDragOver={(e) => (drag?.from.project.within ? (e.preventDefault(), dnd.over(undefined)) : undefined)}
      onDrop={(e) => (e.preventDefault(), drop())}
      className="flex w-[118px] shrink-0 flex-col items-center overflow-y-auto px-1.5 pt-2 pb-4 [scrollbar-width:none]"
    >
      {homes.length > 0 && <ul className="flex w-full flex-col gap-1">{homes.map((h) => <ProjectTile key={h.project.key} {...h} projects={projects} picked={h.project.key === open} dnd={dnd} host={homes.length > 1 ? h.at.host.info.name : undefined} />)}</ul>}
      {hasOperator(all) && <Fixed to={lead?.agent ? href({ at: 'agent', host: lead.hostId, agent: lead.agent.id }) : href({ at: 'page', page: 'operator' })} label={t("Operator")} on={page === 'operator'}>
        <span className="relative grid size-[46px] place-items-center rounded-full bg-disc text-foreground">
          <Waypoints aria-hidden className="size-5" />
          <Count n={lead?.needs ?? 0} className="absolute -top-1 -right-1.5" />
        </span>
      </Fixed>}
      <Fixed to={href({ at: 'new' })} label={t("New lead")} on={page === 'new'}>
        <span className="relative grid size-[46px] place-items-center rounded-[14px] bg-disc text-foreground">{starting && <Working size={62} />}<Plus aria-hidden className="size-5" strokeWidth={2.4} /></span>
      </Fixed>
      <span aria-hidden className="my-2 h-px w-16 shrink-0 bg-border" />
      <ul className="flex w-full flex-col gap-1">
        {tiles.map((t) => (t.project.group ? <Shelf key={t.project.key} {...t} projects={projects} open={open} dnd={dnd} /> : <ProjectTile key={t.project.key} {...t} projects={projects} picked={t.project.key === open} dnd={dnd} />))}
      </ul>
      <Fixed to={href({ at: 'all' })} label={others.length > 0 ? t('{n} more', { n: others.length }) : t('All')} on={page === 'all'} quiet mark={MORE}>
        <span className="grid size-11 place-items-center rounded-[13px] bg-soft"><LayoutGrid aria-hidden className="size-5" /></span>
      </Fixed>
      {all.some((h) => h.up && canStartProject(h.host)) && (
        <Fixed to={href({ at: 'new-project' })} label={t('New project')} on={page === 'new-project'} quiet>
          <span className="grid size-11 place-items-center rounded-[13px] bg-soft"><FolderPlus aria-hidden className="size-5" /></span>
        </Fixed>
      )}
    </nav>
  )
}

const Fixed = ({ to, label, on, quiet, mark, children }: { to: string; label: string; on: boolean; quiet?: boolean; /** What the lights between leads find it by. */ mark?: string; children: ReactNode }) => (
  <a href={to} data-project={mark} aria-current={on ? 'page' : undefined} className={cn('flex w-full shrink-0 flex-col items-center gap-1.5 rounded-2xl pt-2 pb-1.5 text-[12.5px] font-semibold transition-colors', on ? 'bg-secondary' : 'hover:bg-soft', quiet && !on && 'mt-1 text-muted-foreground hover:text-foreground')}>
    {children}
    {label}
  </a>
)

interface Dnd {
  drag?: Drag
  start: (from: OnRail) => void
  end: () => void
  over: (key?: string) => void
  drop: (to?: OnRail) => void
}

/** Whether what is dragged can go on this one: another project of the same computer that it isn't with already. */
function takes(drag: Drag | undefined, to: OnRail): boolean {
  const p = drag?.from.project
  if (!p || p === to.project || to.project.general || p.hostId !== to.project.hostId || !(to.project.repo || to.project.group)) return false
  const group = to.project.group ? to.project : to.project.within
  return !group || group !== p.within
}

const onto = (dnd: Dnd, to: OnRail) => ({
  onDragOver: (e: DragEvent) => {
    if (!takes(dnd.drag, to)) return
    e.preventDefault()
    e.stopPropagation()
    dnd.over(to.project.key)
  },
  onDrop: (e: DragEvent) => {
    if (!takes(dnd.drag, to)) return
    e.preventDefault()
    e.stopPropagation()
    dnd.drop(to)
  },
})

/** What a drop here would do, beside the pointer's target. */
function DropWord({ dnd, to }: { dnd: Dnd; to: Project }) {
  const p = dnd.drag?.from.project
  if (!p || dnd.drag!.over !== to.key) return null
  const group = to.group ? to : to.within
  return <span role="status" className="pointer-events-none fixed left-[124px] z-50 mt-4 rounded-[10px] bg-foreground px-3 py-2 text-sm font-semibold whitespace-nowrap text-background shadow-lg">{group ? t('Add {name} to {group}', { name: p.name, group: group.name }) : t('Group {name} with {other}', { name: p.name, other: to.name })}</span>
}

function ProjectTile({ at, project: p, projects, picked, dnd, small = false, inFrame = false, host }: OnRail & { projects: Project[]; picked: boolean; dnd: Dnd; /** Its computer's name, where several have one of this name. */ host?: string; /** One of many in a frame: two stand side by side. */ small?: boolean; inFrame?: boolean }) {
  const { entries, keys } = useProjectMenu(at, p)
  const sign = useSign(p.hostId, p.leads, p.needs)
  const over = dnd.drag?.over === p.key
  const lifted = dnd.drag?.from.project === p
  const size = small ? 38 : inFrame ? 46 : 52
  return (
    <li style={toneStyle(p, projects)} {...onto(dnd, { at, project: p })} className="min-w-0">
      <DropWord dnd={dnd} to={p} />
      <RowContextMenu entries={entries}>
        <a
          href={href(projectRoute(p))}
          data-project={p.key}
          title={p.name}
          aria-current={picked ? 'page' : undefined}
          onKeyDown={keys}
          draggable={!!p.repo && !p.general}
          onDragStart={(e) => {
            const mark = e.currentTarget.firstElementChild!
            e.dataTransfer.setDragImage(mark, size / 2, size / 2)
            e.dataTransfer.effectAllowed = 'move'
            dnd.start({ at, project: p })
          }}
          onDragEnd={dnd.end}
          className={cn('flex flex-col items-center rounded-2xl px-1 transition-colors', small ? 'gap-1 pt-2 pb-1.5' : 'gap-2 pt-3 pb-2', picked ? 'bg-tint' : 'hover:bg-soft', over && 'ring-2 ring-foreground', lifted && 'opacity-35')}
        >
          <Tile icon={projectIcon(p, projects)} size={size} unread={isNew(p)} sign={sign} />
          <LeadBadges at={at} leads={p.leads} />
          <span className={cn('max-w-full text-center', small ? 'truncate text-[11.5px]' : 'line-clamp-2 text-[12.5px] leading-4 break-words', picked ? 'font-bold text-tone' : inFrame ? 'text-muted-foreground' : 'font-semibold')}>{p.name}</span>
          {host && <span className="max-w-full truncate text-[11.5px] leading-3 text-muted-foreground">{host}</span>}
        </a>
      </RowContextMenu>
    </li>
  )
}

/** A super project: its repos' tiles in one named frame, or folded to a single tile. Its name opens the leads across them. */
function Shelf({ at, project: p, projects, open, dnd }: OnRail & { projects: Project[]; open?: string; dnd: Dnd }) {
  const { entries, keys } = useProjectMenu(at, p)
  const folded = useFolded(p)
  const naming = shelf((s) => s.naming === p.key)
  const picked = p.key === open
  const over = dnd.drag?.over === p.key
  const unread = p.leads.some((l) => l.unread)
  // Folded, its frame speaks for its repos too; open, their own tiles do.
  const sign = useSign(p.hostId, folded && !naming ? allLeads(p) : p.leads, folded && !naming ? p.needs + p.parts.reduce((n, x) => n + x.needs, 0) : p.needs)
  if (folded && !naming) {
    const inside = p.parts.some((x) => x.key === open)
    return (
      <li style={toneStyle(p, projects)} {...onto(dnd, { at, project: p })}>
        <DropWord dnd={dnd} to={p} />
        <RowContextMenu entries={entries}>
          <div className={cn('group relative rounded-2xl transition-colors', picked || inside ? 'bg-tint' : 'hover:bg-soft', over && 'ring-2 ring-foreground')}>
            <a href={href(projectRoute(p))} data-project={p.key} title={p.name} aria-current={picked ? 'page' : undefined} onKeyDown={keys} className="flex flex-col items-center gap-2 rounded-2xl px-1 pt-3 pb-1">
              <GroupTile project={p} projects={projects} size={52} unread={isNew(p)} sign={sign} />
              <LeadBadges at={at} leads={allLeads(p)} />
              <span className={cn('line-clamp-2 max-w-full text-center text-[12.5px] leading-4 break-words', picked || inside ? 'font-bold text-tone' : 'font-semibold')}>{p.name}</span>
            </a>
            <button type="button" aria-label={t('Show the projects of {name}', { name: p.name })} onClick={() => fold(p, false)} className="mx-auto grid h-5 w-full cursor-pointer place-items-center rounded-b-2xl text-muted-foreground hover:text-foreground coarse:h-8"><ChevronDown aria-hidden className="size-4" /></button>
          </div>
        </RowContextMenu>
      </li>
    )
  }
  const many = p.parts.length > MANY
  return (
    <li style={toneStyle(p, projects)} {...onto(dnd, { at, project: p })} className={cn('rounded-2xl bg-card', over && 'ring-2 ring-foreground')}>
      <DropWord dnd={dnd} to={p} />
      <RowContextMenu entries={entries}>
        <div data-project={p.key} className={cn('flex items-center rounded-2xl transition-colors', picked ? 'bg-tint' : 'hover:bg-soft')}>
          {naming ? (
            <Naming at={at} project={p} />
          ) : (
            <a href={href(projectRoute(p))} title={p.name} aria-current={picked ? 'page' : undefined} aria-label={t('{name}, leads across its projects', { name: p.name })} onKeyDown={keys} className="flex h-9 min-w-0 flex-1 items-center gap-1.5 rounded-2xl pl-2.5 text-[12.5px] font-bold text-tone">
              <span className="truncate">{p.name}</span>
              {sign ? <Says sign={sign} className="static shrink-0" /> : p.needs === 0 && unread && <span className="size-2 shrink-0 rounded-full bg-foreground" />}
              <LeadBadges at={at} leads={p.leads} />
            </a>
          )}
          <button type="button" aria-label={t('Fold {name}', { name: p.name })} onClick={() => fold(p, true)} className="grid h-9 w-7 shrink-0 cursor-pointer place-items-center rounded-xl text-muted-foreground hover:text-foreground coarse:w-9"><ChevronUp aria-hidden className="size-4" /></button>
        </div>
      </RowContextMenu>
      <ul aria-label={t('Projects of {name}', { name: p.name })} className={cn('pb-1', many ? 'grid grid-cols-2' : 'flex flex-col')}>
        {p.parts.map((x) => <ProjectTile key={x.key} at={at} project={x} projects={projects} picked={x.key === open} dnd={dnd} small={many} inFrame />)}
      </ul>
    </li>
  )
}

/** The super project's name, to type over: Enter keeps it, Escape leaves it as it was. */
function Naming({ at, project: p }: OnRail) {
  const app = useApp()
  const done = useRef(false)
  const end = (name?: string) => {
    if (done.current) return
    done.current = true
    shelf.setState({ naming: undefined })
    if (name && name !== p.name) void tell(app, setLook(at.host, p, { name: name === p.group ? '' : name }))
  }
  return (
    <input
      autoFocus
      aria-label={t("Name of the super project")}
      defaultValue={p.name}
      maxLength={60}
      onFocus={(e) => e.target.select()}
      onBlur={(e) => end(e.target.value.trim())}
      onKeyDown={(e) => {
        e.stopPropagation()
        if (e.key === 'Enter') end(e.currentTarget.value.trim())
        if (e.key === 'Escape') end()
      }}
      className="mx-1.5 my-1 h-7 min-w-0 flex-1 rounded-lg border-2 border-tone bg-transparent px-1.5 text-[12.5px] font-bold outline-none"
    />
  )
}

