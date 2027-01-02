import { Search } from 'lucide-react'
import { useEffect, useState } from 'react'
import { Skeleton } from '@/components/ui/skeleton'
import { needsOf, type Project } from '../lists'
import { projectIcon, rank, toneStyle } from '../look'
import { cn } from '@/lib/utils'
import { GroupTile, Tile } from '../parts/disc'
import { Empty } from '../parts/bits'
import { href, projectRoute } from '../router'
import type { HostLists } from '../use'
import { everyProject, allLeads, useRail } from './rail'
import { LeadRow, useHeldOrder } from './tree'
import { t, tn } from '@/lang'

/** Every project, with a filter: by computer when there are several. */
export function AllProjects({ all }: { all: HostLists[] }) {
  const [filter, setFilter] = useState('')
  // A project may show here by its finished runs alone.
  useEffect(() => all.forEach((at) => at.host.readOlderRuns()), [all.length])
  const projects = everyProject(all)
  const { tiles } = useRail(all)
  const words = filter.toLowerCase().split(/\s+/).filter(Boolean)
  const fits = (p: Project) => words.every((w) => `${p.name} ${p.repo} ${p.parts.map((x) => x.name).join(' ')}`.toLowerCase().includes(w))
  return (
    <section aria-label={t("All projects")} className="flex min-h-0 flex-1 flex-col gap-3 px-3.5 pt-4">
      <h1 className="px-2 text-[26px] leading-tight font-bold tracking-tight">{t('All projects')}</h1>
      <label className="flex h-11 shrink-0 items-center gap-2 rounded-xl border border-input bg-card px-3 focus-within:ring-2 focus-within:ring-ring">
        <Search aria-hidden className="size-4 text-muted-foreground" />
        <input type="search" aria-label={t("Filter projects")} placeholder={t("Filter projects")} value={filter} onChange={(e) => setFilter(e.target.value)} className="min-w-0 flex-1 bg-transparent outline-none placeholder:text-muted-foreground" />
      </label>
      <div className="min-h-0 flex-1 overflow-y-auto pb-28">
        {all.map((at) => {
          const rows = at.lists.projects.filter((p) => !p.within && fits(p))
          return (
            <section key={at.host.info.id}>
              {all.length > 1 && <h2 className="px-2 pt-3 pb-1 text-[13px] font-semibold text-muted-foreground">{at.host.info.name}</h2>}
              {at.loading && [0, 1, 2].map((i) => <Skeleton key={i} className="my-2 h-12 rounded-xl" />)}
              <ul>
                {rows.map((p) => (
                  <li key={p.key} style={toneStyle(p, projects)}>
                    <a href={href(projectRoute(p))} className="flex min-h-14 items-center gap-3 rounded-xl px-2 py-1.5 hover:bg-soft">
                      {p.group ? <GroupTile project={p} projects={projects} size={38} /> : <Tile icon={projectIcon(p, projects)} size={38} />}
                      <span className="min-w-0 flex-1">
                        <span className="block truncate font-semibold">{p.name}</span>
                        {p.parts.length > 0 && <span className="block truncate text-[13px] text-muted-foreground">{p.parts.map((x) => x.name).join(', ')}</span>}
                        <span className={cn('block truncate text-[13px]', needsOf(p) > 0 ? 'font-medium text-needtx' : 'text-muted-foreground')}>{counts(at, p)}</span>
                      </span>
                      {!p.general && !tiles.some((x) => x.project === p) && <span className="shrink-0 text-[12px] text-muted-foreground">{t('Not on the rail')}</span>}
                    </a>
                  </li>
                ))}
              </ul>
            </section>
          )
        })}
        {projects.length > 0 && !projects.some(fits) && <p className="px-2 py-6 text-sm text-muted-foreground">{t('No project matches “{filter}”.', { filter })}</p>}
        {projects.every((p) => p.general) && !all.some((h) => h.loading) && <Empty title={t("No projects yet")}>{t('A project appears once a lead has worked in it.')}</Empty>}
      </div>
    </section>
  )
}

/** "1 needs you · 2 working", else how it was left. */
function counts(at: HostLists, p: Project): string {
  const by = [0, 0, 0, 0]
  for (const l of allLeads(p)) by[rank(l, at.lists.views[l.agent?.id ?? ''])]!++
  const [needs = 0, idle = 0, working = 0] = by
  const said = [needs && tn('{n} needs you', '{n} need you', needs), working && tn('{n} working', '{n} working', working), idle && tn('{n} idle', '{n} idle', idle)].filter(Boolean)
  if (said.length > 0) return said.join(' · ')
  const n = allLeads(p).length
  return n > 0 ? tn('{n} lead', '{n} leads', n) : p.earlier.length > 0 ? t('{n} finished', { n: p.earlier.length }) : t('No lead yet')
}

/** Every lead of every project, beside the list of projects: what needs the user first, then by when the user
 * last wrote to its lead, newest first — the same key as a project's own list. */
export function AllLeads({ all }: { all: HostLists[] }) {
  const projects = everyProject(all)
  const rows = all.flatMap((at) => at.lists.projects.flatMap((project) => project.leads.map((lead) => ({ at, project, lead }))))
  const needs = (r: (typeof rows)[number]) => Number(rank(r.lead, r.at.lists.views[r.lead.agent?.id ?? '']) !== 0)
  rows.sort((a, b) => needs(a) - needs(b) || b.lead.wrote - a.lead.wrote || b.lead.created - a.lead.created)
  const [held, hold] = useHeldOrder(rows, (r) => `${r.lead.hostId}:${r.lead.run.id}`)
  if (rows.length === 0) return <Empty title={t('No lead is running')} />
  return (
    <section aria-label={t('All leads')} className="min-h-0 flex-1 overflow-y-auto px-6 pt-4 pb-6">
      <h2 className="max-w-2xl px-4 pb-2 text-[18px] font-bold">{t('All leads')}</h2>
      <ul {...hold} className="flex max-w-2xl flex-col gap-1">
        {held.map(({ at, project, lead }) => (
          <li key={`${lead.hostId}:${lead.run.id}`} style={toneStyle(project, projects)}><LeadRow at={at} project={project} lead={lead} named /></li>
        ))}
      </ul>
    </section>
  )
}
