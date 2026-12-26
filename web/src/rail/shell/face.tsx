import { Bell } from 'lucide-react'
import { cn } from '@/lib/utils'
import type { Project } from '../lists'
import { projectIcon, toneStyle } from '../look'
import { Tile } from '../parts/disc'
import type { HostLists } from '../use'

/** The project a run of a computer is in. */
export const projectOfRun = (all: HostLists[], host: string, run: string): Project | undefined =>
  all.find((h) => h.host.info.id === host)?.lists.projects.find((p) => [...p.leads, ...p.earlier].some((l) => l.run.id === run))

/** Whose a notice is, on its row and its card: the tile of its project, with what it asks or what broke. */
export function FaceTile({ project, projects, size, badge }: { project?: Project; projects: Project[]; size: number; badge?: 'asks' | 'failed' }) {
  return (
    <span style={toneStyle(project, projects)} className="relative shrink-0">
      <Tile icon={project ? projectIcon(project, projects) : Bell} size={size} />
      {badge && (
        <span aria-hidden className={cn('absolute -right-1.5 -bottom-1.5 grid size-[18px] place-items-center rounded-full text-[12px] leading-none font-extrabold ring-2 ring-popover', badge === 'asks' ? 'bg-state-needs text-onneed' : 'bg-destructive text-destructive-foreground')}>
          {badge === 'asks' ? '?' : '!'}
        </span>
      )}
    </span>
  )
}
