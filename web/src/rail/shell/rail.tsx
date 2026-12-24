import { LayoutGrid, Waypoints } from 'lucide-react'
import { useAppState } from '@/context'
import { RowContextMenu } from '@/components/ui/menu'
import { cn } from '@/lib/utils'
import type { Lists, Project } from '../lists'
import { isQuiet, projectIcon, statusOf, toneStyle } from '../look'
import { hiddenKey, useProjectMenu } from '../menus'
import { Count, Tile, Working } from '../parts/disc'
import { href, projectRoute } from '../router'
import type { HostLists } from '../use'

/** A lead of it is at work. */
export const projectWorks = (p: Project, lists: Lists) => p.leads.some((l) => l.agent && statusOf(l.agent, lists.views[l.agent.id], true).working)

export interface OnRail { at: HostLists; project: Project }

/** The projects with a tile: what waits for the user always; else what the user pinned, first, then what has a lead. */
export function useRail(all: HostLists[]): { tiles: OnRail[]; others: OnRail[] } {
  const hidden = useAppState((s) => s.hidden)
  const rows = all.flatMap((at) => at.lists.projects.map((project) => ({ at, project })))
  const on = ({ project: p }: OnRail) => p.needs > 0 || (!isQuiet(p) && !hidden[p.hostId]?.includes(hiddenKey(p)))
  const tiles = rows.filter(on).sort((a, b) => Number(b.project.shown) - Number(a.project.shown))
  return { tiles, others: rows.filter((r) => !on(r)) }
}

/** Every project of the computers, for what is given out among them (colours, icons). */
export const everyProject = (all: HostLists[]) => all.flatMap((h) => h.lists.projects)

export function Rail({ all, open, page }: { all: HostLists[]; /** The open project's key. */ open?: string; page?: 'operator' | 'all' }) {
  const { tiles, others } = useRail(all)
  const projects = everyProject(all)
  const operator = all.find((h) => h.lists.operator?.agent)
  const lead = operator?.lists.operator
  const working = !!lead?.agent && statusOf(lead.agent, operator!.lists.views[lead.agent.id], true).working
  return (
    <nav aria-label="Projects" className="flex w-[118px] shrink-0 flex-col items-center overflow-y-auto px-1.5 pt-3 pb-4 [scrollbar-width:none]">
      <a href={lead?.agent ? href({ at: 'agent', host: lead.hostId, agent: lead.agent.id }) : href({ at: 'page', page: 'operator' })} aria-current={page === 'operator' ? 'page' : undefined} className={cn('flex w-full flex-col items-center gap-2 rounded-2xl pt-3 pb-2 transition-colors', page === 'operator' ? 'bg-secondary' : 'hover:bg-soft')}>
        <span className="relative grid size-14 place-items-center rounded-full bg-foreground text-background">
          {working && <Working size={68} />}
          <Waypoints aria-hidden className="size-6" />
          <Count n={lead?.needs ?? 0} className="absolute -top-1 -right-1.5" />
        </span>
        <span className="text-[12.5px] font-semibold">Operator</span>
      </a>
      <span aria-hidden className="my-3 h-px w-12 shrink-0 bg-border" />
      <ul className="flex w-full flex-col gap-1">
        {tiles.map((t) => <ProjectTile key={t.project.key} {...t} projects={projects} picked={t.project.key === open} />)}
      </ul>
      <a href={href({ at: 'all' })} aria-current={page === 'all' ? 'page' : undefined} className={cn('mt-1 flex w-full flex-col items-center gap-1.5 rounded-2xl pt-2.5 pb-2 text-muted-foreground transition-colors hover:text-foreground', page === 'all' ? 'bg-secondary text-foreground' : 'hover:bg-soft')}>
        <span className="grid size-11 place-items-center rounded-[13px] bg-soft"><LayoutGrid aria-hidden className="size-5" /></span>
        <span className="text-[12.5px] font-semibold">{others.length > 0 ? `${others.length} more` : 'All'}</span>
      </a>
    </nav>
  )
}

function ProjectTile({ at, project: p, projects, picked }: OnRail & { projects: Project[]; picked: boolean }) {
  const { entries } = useProjectMenu(at, p)
  return (
    <li style={toneStyle(p, projects)}>
      <RowContextMenu entries={entries}>
        <a href={href(projectRoute(p))} aria-current={picked ? 'page' : undefined} className={cn('flex flex-col items-center gap-2 rounded-2xl px-1 pt-3 pb-2 transition-colors', picked ? 'bg-tint' : 'hover:bg-soft')}>
          <Tile icon={projectIcon(p, projects)} size={52} needs={p.needs} working={projectWorks(p, at.lists)} />
          <span className={cn('line-clamp-2 max-w-full text-center text-[12.5px] leading-4 break-words', picked ? 'font-bold text-tone' : 'font-semibold')}>{p.name}</span>
        </a>
      </RowContextMenu>
    </li>
  )
}
