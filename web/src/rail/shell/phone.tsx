import { Crown, FolderPlus, LayoutGrid, Plus, Waypoints } from 'lucide-react'
import { useEffect, useRef, type ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { cards, signOf } from '../cards'
import { MANY } from '../groups'
import { isAlive, leadAgents, type Lead, type Project } from '../lists'
import { leadAt, leadIcon, projectIcon, statusOf, teamWorks, toneStyle } from '../look'
import { LeadBadges } from '../parts/activity'
import { Count, Disc, GroupTile, NewDot, Tile, Working } from '../parts/disc'
import { LeadSaid, MORE } from '../parts/lead-lights'
import { useStarting } from '../new/starts'
import { canStartProject } from '../new/where'
import { href, projectRoute, type Route } from '../router'
import { SetupCard, useSetupCard } from '../setup'
import { TrustCard, TRUST } from '../trust'
import type { HostRuntime } from '@/model'
import type { HostLists } from '../use'
import { doing, leadLine, leadTitle, shortTime } from '../words'
import { allLeads, everyProject, isNew, useRail } from './rail'
import { Finished, atWork } from './tree'
import { currentLanguage, t, tn } from '@/lang'

const DAY = 86_400_000
const locale = () => (currentLanguage() === 'en' ? 'en-GB' : currentLanguage())
/** When something last happened in a list: the clock today, then the day. */
function listTime(ms: number): string {
  const days = Math.round((new Date().setHours(0, 0, 0, 0) - new Date(ms).setHours(0, 0, 0, 0)) / DAY)
  if (days <= 0) return new Date(ms).toLocaleTimeString(locale(), { hour: '2-digit', minute: '2-digit' })
  return days === 1 ? t('Yesterday') : days < 7 ? new Date(ms).toLocaleDateString(locale(), { weekday: 'short' }) : shortTime(ms)
}

/** The projects across the top, all leads first; the open one's tab stands on the page under it. */
export function PhoneTabs({ all, route, open }: { all: HostLists[]; route: Route; open?: string }) {
  const { tiles: shown, others } = useRail(all, open)
  const homes = all.flatMap((at) => (at.lists.general ? [{ at, project: at.lists.general }] : []))
  const tiles = [...homes, ...shown]
  const projects = everyProject(all)
  const needs = all.reduce((n, h) => n + h.lists.asking.size, 0)
  const here = useRef<HTMLAnchorElement>(null)
  const up = cards((s) => s.list)
  // A question that still waits wins over the news on a card.
  const sign = (host: string, leads: Lead[], waits: number) => {
    const s = signOf(up, host, leads.map((l) => l.run.id))
    return s && waits > 0 ? 'asks' as const : s
  }
  useEffect(() => void here.current?.scrollIntoView({ block: 'nearest', inline: 'center' }), [open])
  const tab = (picked: boolean) => cn('flex w-[88px] shrink-0 flex-col items-center gap-2.5 rounded-t-[22px] px-1 pt-3.5 pb-3.5', picked && 'bg-(--under)')
  const name = 'max-w-full truncate text-[12.5px] font-semibold'
  return (
    <nav aria-label={t("Projects")} className="flex shrink-0 overflow-x-auto overscroll-x-contain px-3.5 [scrollbar-width:none]">
      <a href="#/" ref={route.at === 'home' ? here : undefined} aria-current={route.at === 'home' ? 'page' : undefined} className={tab(route.at === 'home')}>
        <span className={cn('relative grid size-[52px] place-items-center rounded-[15px]', route.at === 'home' ? 'bg-foreground text-background' : 'bg-accent')}><Crown aria-hidden className="size-6" /><Count n={needs} className="absolute -top-2 -right-2" /></span>
        <span className={cn(name, route.at !== 'home' && 'text-muted-foreground')}>{t('Leads')}</span>
      </a>
      {tiles.map(({ at, project: p }) => {
        const inside = p.key === open || p.parts.some((x) => x.key === open)
        // A super project of many is one tab until one is in it.
        const spread = p.group && (inside || p.parts.length <= MANY)
        const one = (x: Project, mark: ReactNode) => {
          const picked = x.key === open
          return (
            <a key={x.key} href={href(projectRoute(x))} data-project={x.key} ref={picked ? here : undefined} style={toneStyle(x, projects)} aria-current={picked ? 'page' : undefined} className={tab(picked)}>
              {mark}
              <span className={cn(name, picked ? 'text-tone' : 'text-muted-foreground')}>{x.general && homes.length > 1 ? all.find((h) => h.host.info.id === x.hostId)?.host.info.name : x.name}</span>
            </a>
          )
        }
        const tile = (x: Project) => one(x, <><Tile icon={projectIcon(x, projects)} size={52} unread={isNew(x)} sign={sign(x.hostId, x.leads, x.needs)} /><LeadBadges at={at} leads={x.leads} /></>)
        if (!p.group) return tile(p)
        if (!spread) return one(p, <><GroupTile project={p} projects={projects} size={52} unread={isNew(p)} sign={sign(p.hostId, allLeads(p), p.needs + p.parts.reduce((n, x) => n + x.needs, 0))} /><LeadBadges at={at} leads={allLeads(p)} /></>)
        return (
          <div key={p.key} role="group" aria-label={p.name} className="flex shrink-0 rounded-t-[22px] bg-card/55">
            {one(p, <><Tile hollow icon={LayoutGrid} size={52} unread={p.needs === 0 && p.leads.some((l) => l.unread)} sign={sign(p.hostId, p.leads, p.needs)} /><LeadBadges at={at} leads={p.leads} /></>)}
            {p.parts.map(tile)}
          </div>
        )
      })}
      <a href={href({ at: 'all' })} data-project={MORE} aria-current={route.at === 'all' ? 'page' : undefined} className={tab(route.at === 'all')}>
        <span className="grid size-[52px] place-items-center rounded-[15px] bg-soft text-muted-foreground"><LayoutGrid aria-hidden className="size-6" /></span>
        <span className={cn(name, 'text-muted-foreground')}>{others.length > 0 ? t('{n} more', { n: others.length }) : t('All')}</span>
      </a>
      {all.some((h) => h.up && canStartProject(h.host)) && (
        <a href={href({ at: 'new-project' })} aria-current={route.at === 'new-project' ? 'page' : undefined} className={tab(route.at === 'new-project')}>
          <span className={cn('grid size-[52px] place-items-center rounded-[15px]', route.at === 'new-project' ? 'bg-foreground text-background' : 'bg-soft text-muted-foreground')}><FolderPlus aria-hidden className="size-6" /></span>
          <span className={cn(name, route.at === 'new-project' ? 'text-foreground' : 'text-muted-foreground')}>{t('New project')}</span>
        </a>
      )}
    </nav>
  )
}

/** Starts a lead: over the list's end, where a thumb is. */
export function NewLeadButton({ route }: { route: Route }) {
  const starting = useStarting()
  return (
    <a href={href(route)} className={`absolute right-4 bottom-[calc(1rem+env(safe-area-inset-bottom))] z-10 flex h-14 items-center gap-2.5 rounded-[20px] px-6 text-[17px] font-bold text-ink ${route.at === 'new' && route.project ? 'bg-tone' : 'bg-foreground'} shadow-lg shadow-black/40 transition-[scale] duration-150 active:scale-[0.97]`}>
      <span className="relative grid size-5 place-items-center">{starting && <Working size={32} className="stroke-ink" />}<Plus aria-hidden className="size-5" strokeWidth={2.6} /></span> {t('New lead')}
    </a>
  )
}

/** Every lead of every project, what waits for the user first, then by when the user last wrote to its lead. */
export function LeadsList({ all }: { all: HostLists[] }) {
  const projects = everyProject(all)
  const rows = all.flatMap((at) => [
    ...at.lists.projects.flatMap((project) => project.leads.map((lead) => ({ at, project: project as Project | undefined, lead }))),
    ...(at.lists.operator?.agent && !at.lists.operator.earlier ? [{ at, project: undefined, lead: at.lists.operator }] : []),
  ])
  rows.sort((a, b) => Number(b.lead.needs > 0) - Number(a.lead.needs > 0) || b.lead.wrote - a.lead.wrote || b.lead.created - a.lead.created)
  // One answer counts for all the user's computers, so one card asks.
  const asks = all.find((h) => h.up && h.host.store.getState().settings[TRUST]?.isSet === false)
  const setup = all.find((h) => h.up && !h.lists.general && !h.lists.operator?.agent)
  // The leads that are over, of every project: a project with nothing running has no tab of its own.
  const earlier = all.flatMap((at) => at.lists.projects.flatMap((project) => project.earlier.map((lead) => ({ at, project, lead })))).sort((a, b) => b.lead.last - a.lead.last)
  return (
    <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain pt-3 pb-28">
      {all.map((h) => h.up && <PhoneSetup key={h.host.info.id} host={h.host} />)}
      {asks && <TrustCard host={asks.host} className="mx-3 mb-3 w-auto" />}
      <ul aria-label={t("Leads")}>
        {rows.map((r) => <Row key={r.lead.run.id} {...r} projects={projects} />)}
      </ul>
      <Finished older={all.reduce((n, at) => n + at.older, 0)} onOpen={() => all.forEach((at) => at.host.readOlderRuns())}>{earlier.map((r) => <Row key={r.lead.run.id} {...r} projects={projects} />)}</Finished>
      {setup && (
        <a href={href({ at: 'page', page: 'operator' })} className="flex items-center gap-4 px-4 py-3">
          <span className="grid size-[50px] place-items-center rounded-full bg-foreground text-background"><Waypoints aria-hidden className="size-6" /></span>
          <span><span className="block font-semibold">{t('Operator')}</span><span className="block text-sm text-muted-foreground">{t('Sets up projects, computers and accounts')}</span></span>
        </a>
      )}
    </div>
  )
}

/** The phone lands on the leads: what its computer lacks is said there. */
function PhoneSetup({ host }: { host: HostRuntime }) {
  const setup = useSetupCard(host)
  return setup && <SetupCard host={host} setup={setup} className="mx-3 mb-3 w-auto" />
}

function Row({ at, project, lead, projects }: { at: HostLists; project?: Project; lead: Lead; projects: Project[] }) {
  const s = at.host.store.getState()
  const a = lead.agent
  if (!a) return null
  const view = at.lists.views[a.id]
  const need = lead.needs > 0
  // The agent that asks: the lead's own question first, then one of an agent under it.
  const asker = at.lists.asking.has(a.id) ? a : leadAgents(lead).find((x) => at.lists.asking.has(x.id))
  const question = asker && s.permissions.find((p) => p.agentId === asker.id && p.forUser)?.questions[0]?.question
  const who = asker && asker !== a ? (at.lists.views[asker.id]?.name ?? asker.name) : t('Lead')
  const line = asker && asker !== a ? question || t('Needs you') : question || leadLine(s, at.lists, lead)
  const { working, waiting } = atWork(at, lead)
  // In a list every lead says where it is; one at work has no badge of its own anywhere else.
  const status = statusOf(a, view, true)
  const badge = need ? undefined : (status.badge ?? (leadAt(lead, at.lists) === 'working' ? 'working' : undefined))
  const agents = waiting > 0 ? tn('{n} agent waiting', '{n} agents waiting', waiting) : working > 0 ? tn('{n} agent at work', '{n} agents at work', working) : ''
  return (
    <li style={toneStyle(project, projects)}>
      <a href={href({ at: 'agent', host: lead.hostId, agent: a.id })} data-lead={a.id} className="flex items-center gap-4 px-4 py-2.5 active:bg-soft">
        <Disc icon={leadIcon(lead, project)} size={56} lead lit={teamWorks(lead, at.lists)} status={{ ...status, badge }} says={doing(s, at.lists, a)} />
        <span className="min-w-0 flex-1">
          <span className="flex items-baseline gap-2">
            <span className={cn('min-w-0 flex-1 truncate text-[16px]', lead.unread ? 'font-extrabold' : 'font-bold')}>{leadTitle(lead, at.lists)}</span>
            <time dateTime={new Date(lead.last).toISOString()} className={cn('shrink-0 text-[13px]', need ? 'text-needtx' : 'text-muted-foreground')}>{listTime(lead.last)}</time>
          </span>
          <span className="mt-0.5 flex items-center gap-2">
            <span className={cn('min-w-0 flex-1 truncate text-[14.5px]', !need && 'text-muted-foreground')}><span className={cn('font-semibold', need && 'text-needtx')}>{who}:</span> {line}</span>
            {need ? <Count n={lead.needs} /> : lead.unread && <NewDot className="mr-1.5 size-2.5" />}
          </span>
          <span className="mt-0.5 flex min-w-0 gap-2 text-[13px]">
            <span className="truncate font-semibold text-tone">{project?.name ?? at.host.info.name}</span>
            {agents && isAlive(a) && <span className="shrink-0 text-muted-foreground">{agents}</span>}
            <LeadSaid agent={a.id} className="max-w-[55%] px-[7px] text-[11px] leading-[18px]" />
          </span>
        </span>
      </a>
    </li>
  )
}
