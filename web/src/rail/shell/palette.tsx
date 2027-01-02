import { Dialog } from '@base-ui/react/dialog'
import { Command, useCommandState } from 'cmdk'
import { ArrowRight, Bell, Download, FolderPlus, Plus, Search, SquareTerminal, Trash2, Waypoints } from 'lucide-react'
import type { ReactNode } from 'react'
import { create } from 'zustand'
import { useApp } from '@/context'
import { isLead, repoName } from '@/derive'
import { install, installOffer } from '@/web/install'
import { canStartProject } from '../new/where'
import { deleteOne, hasTerminal } from '../entries'
import { shortName } from '../lists'
import { leadIcon, projectIcon, roleIcon, toneStyle } from '../look'
import { PAGES } from '../pages/list'
import { GroupTile, Tile } from '../parts/disc'
import { go, newRoute, projectRoute, type Route } from '../router'
import { useLists, type HostLists, type Place } from '../use'
import { leadTitle } from '../words'
import { bellOpen } from './bell'
import { everyProject, hasOperator } from './rail'
import { ranked } from './tree'
import { t, tr } from '@/lang'

export const palette = create<{ open?: 'search' }>(() => ({}))
const close = () => palette.setState({ open: undefined })

/** Go to a project, a lead or an agent, open a page, or do something. */
export function Palette({ route, place }: { route: Route; place: Place }) {
  const open = palette((s) => s.open)
  return (
    <Dialog.Root open={!!open} onOpenChange={(o) => !o && close()}>
      <Dialog.Portal>
        <Dialog.Backdrop className="fixed inset-0 z-50 bg-black/50" />
        <Dialog.Popup className="fixed z-50 flex flex-col overflow-hidden bg-popover outline-none max-md:inset-0 max-md:pt-[env(safe-area-inset-top)] max-md:pb-[max(env(safe-area-inset-bottom),var(--keyboard-inset,0px))] md:top-[12dvh] md:left-1/2 md:max-h-[70dvh] md:w-[620px] md:max-w-[calc(100vw-2rem)] md:-translate-x-1/2 md:rounded-2xl md:border md:shadow-2xl md:shadow-black/50">
          <Dialog.Title className="sr-only">{t('Search')}</Dialog.Title>
          <List route={route} place={place} />
        </Dialog.Popup>
      </Dialog.Portal>
    </Dialog.Root>
  )
}

const GROUP = '[&_[cmdk-group-heading]]:px-3 [&_[cmdk-group-heading]]:pt-3 [&_[cmdk-group-heading]]:pb-1 [&_[cmdk-group-heading]]:text-xs [&_[cmdk-group-heading]]:font-bold [&_[cmdk-group-heading]]:text-muted-foreground'

function List({ route, place }: { route: Route; place: Place }) {
  const app = useApp()
  const all = useLists()
  const projects = everyProject(all)
  const run = (f: () => void) => () => (close(), f())
  const to = (r: Route) => run(() => go(r))
  const at = place.at ?? all[0]
  const agent = route.at === 'agent' ? place.at?.host.store.getState().agents[route.agent] : undefined
  const waiting = all.flatMap((h) => [...h.lists.asking].map((id) => ({ h, id })))
  const offer = installOffer()
  const project = place.project
  return (
    <Command loop label={t("Search")} className="flex min-h-0 flex-1 flex-col">
      <div className="flex h-13 shrink-0 items-center gap-3 border-b px-4 max-md:h-15">
        <Search aria-hidden className="size-[18px] text-muted-foreground" />
        <Command.Input autoFocus placeholder={t("Go to or run")} className="min-w-0 flex-1 bg-transparent text-base outline-none placeholder:text-muted-foreground" />
        <button type="button" onClick={close} className="cursor-pointer px-1 text-sm font-semibold md:hidden coarse:min-h-11">{t('Cancel')}</button>
      </div>
      <Command.List className="min-h-0 flex-1 overflow-y-auto overscroll-contain p-1.5">
        <Command.Empty className="px-3 py-8 text-center text-sm text-muted-foreground">{t('Nothing matches.')}</Command.Empty>
        {waiting.length > 0 && (
          <Command.Group heading={t("Waiting for you")} className={GROUP}>
            {waiting.map(({ h, id }) => {
              const a = h.host.store.getState().agents[id]!
              return <Item key={id} value={`waiting ${h.host.info.id} ${id}`} /* lang:ok: command id */ words={[shortName(a), h.host.store.getState().runs[a.runId]?.title ?? '']} mark={<span className="grid size-5 place-items-center rounded-full bg-state-needs text-xs font-extrabold text-onneed">!</span>} name={(isLead(a) && h.host.store.getState().runs[a.runId]?.title) || shortName(a)} note={repoName(a.repo)} onSelect={to({ at: 'agent', host: h.host.info.id, agent: id })} />
            })}
          </Command.Group>
        )}
        <Command.Group heading={t("Projects")} className={GROUP}>
          {projects.map((p) => <Item key={p.key} value={`project ${p.key}`} /* lang:ok: command id */ words={p.general ? [p.name, t('Operator')] : [p.name]} mark={<span style={toneStyle(p, projects)}>{p.group ? <GroupTile project={p} projects={projects} size={22} /> : <Tile icon={projectIcon(p, projects)} size={22} />}</span>} name={p.name} note={several(all, p.hostId)} onSelect={to(projectRoute(p))} />)}
        </Command.Group>
        <Command.Group heading={t("Leads")} className={GROUP}>
          {all.flatMap((h) => h.lists.projects.flatMap((p) => ranked(h, p).filter((l) => l.agent).map((l) => {
            const Icon = leadIcon(l, p)
            return <Item key={l.run.id} value={`lead ${l.run.id}`} /* lang:ok: command id */ words={[leadTitle(l, h.lists), p.name, ...l.run.pastTitles]} mark={<Icon aria-hidden style={toneStyle(p, projects)} className="size-[17px] text-tone" />} name={leadTitle(l, h.lists)} note={<LeadNote project={p.name} title={leadTitle(l, h.lists)} past={l.run.pastTitles} />} onSelect={to({ at: 'agent', host: l.hostId, agent: l.agent!.id })} />
          })))}
        </Command.Group>
        <Command.Group heading={t("Actions")} className={GROUP}>
          <Item value="act new lead" /* lang:ok: command id */ words={[t('New lead')]} mark={<Plus />} name={t('New lead')} onSelect={to(newRoute(project))} />
          {all.some((h) => h.up && canStartProject(h.host)) && <Item value="act new project" /* lang:ok: command id */ words={[t('New project')]} mark={<FolderPlus />} name={t('New project')} onSelect={to({ at: 'new-project' })} />}
          {hasOperator(all) && <Item value="act operator" /* lang:ok: command id */ words={[t('Operator')]} mark={<Waypoints />} name={t('Operator')} onSelect={to(operatorRoute(all))} />}
          {agent && hasTerminal(agent) && route.at === 'agent' && <Item value="act terminal" /* lang:ok: command id */ words={[t('Terminal'), t('Chat')]} mark={<SquareTerminal />} name={route.view === 'terminal' ? t('Chat') : t('Terminal')} onSelect={to({ ...route, view: route.view === 'terminal' ? undefined : 'terminal' })} />}
          <Item value="act notifications" /* lang:ok: command id */ words={[t('Notifications')]} mark={<Bell />} name={t('Notifications')} onSelect={run(() => bellOpen.setState({ open: true }))} />
          {offer && <Item value="act install" /* lang:ok: command id */ words={[t('Install'), t('home screen')]} mark={<Download />} name={offer === 'ios' ? t('Add to the Home Screen') : t('Install as an app')} onSelect={run(() => (offer === 'ios' ? app.notify(t('In Safari, tap Share, then Add to Home Screen. It opens without the browser’s bars.')) : void install()))} />}
          {agent && place.at && !(place.lead && place.lead.run.id === place.at.lists.operator?.run.id) && place.at.host.store.getState().daemon?.capabilities.includes('delete_run') && <Item value="act delete" /* lang:ok: command id */ words={[t('Delete')]} danger mark={<Trash2 />} name={isLead(agent) ? t('Delete this lead') : t('Delete this agent')} onSelect={run(() => deleteOne(app, place.at!, agent))} />}
        </Command.Group>
        <Command.Group heading={t("Pages")} className={GROUP}>
          {PAGES.filter((p) => !p.of || (p.of === 'agent' ? agent : project && (!project.general || p.id === 'history'))).map((p) => <Item key={p.id} value={`page ${p.id}`} /* lang:ok: command id */ words={[tr(p.name)]} mark={<p.icon />} name={tr(p.name)} note={p.of === 'project' ? project!.name : ''} onSelect={to({ at: 'page', page: p.id, sub: p.of === 'agent' ? `${at!.host.info.id}:${agent!.id}` : p.of ? project!.key : undefined })} />)}
        </Command.Group>
        <Agents all={all} to={to} />
      </Command.List>
    </Command>
  )
}

/** A lead's project, or, when only a title it had matches what is typed, that title: how a renamed run is found. */
function LeadNote({ project, title, past }: { project: string; title: string; past: string[] }) {
  const query = useCommandState((s) => s.search).trim().toLowerCase()
  const has = (s: string) => s.toLowerCase().includes(query)
  const was = query && !has(title) && !has(project) ? past.findLast(has) : undefined
  return <>{was ? t('was: {title}', { title: was }) : project}</>
}

const several = (all: HostLists[], id: string) => (all.length > 1 ? (all.find((h) => h.host.info.id === id)?.host.info.name ?? '') : '')
export const operatorRoute = (all: HostLists[]): Route => {
  const lead = all.map((h) => h.lists.operator).find((l) => l?.agent)
  return lead?.agent ? { at: 'agent', host: lead.hostId, agent: lead.agent.id } : { at: 'page', page: 'operator' }
}

/** Every other agent, the finished ones too, once something is typed: a list of them all helps nobody. */
function Agents({ all, to }: { all: HostLists[]; to: (r: Route) => () => void }) {
  const rows = all.flatMap((h) => {
    const s = h.host.store.getState()
    return Object.values(s.agents).filter((a) => !isLead(a) || a.plain).map((a) => ({ h, a, run: s.runs[a.runId]?.title ?? '' }))
  })
  if (rows.length === 0) return null
  return (
    <Command.Group heading={t("Agents")} className={GROUP}>
      {rows.slice(0, 200).map(({ h, a, run }) => {
        const Icon = roleIcon(a)
        return <Item key={a.id} value={`agent ${a.id}`} /* lang:ok: command id */ words={[shortName(a), a.name, run, repoName(a.repo)]} mark={<Icon aria-hidden />} name={shortName(a)} note={run || repoName(a.repo)} onSelect={to({ at: 'agent', host: h.host.info.id, agent: a.id })} />
      })}
    </Command.Group>
  )
}

function Item({ value, words, mark, name, note, danger, onSelect }: { value: string; words: string[]; mark: ReactNode; name: string; note?: ReactNode; danger?: boolean; onSelect: () => void }) {
  return (
    <Command.Item value={value} keywords={words} onSelect={onSelect} className={`group flex min-h-10 cursor-pointer items-center gap-3 rounded-[10px] px-3 text-[14.5px] data-[selected=true]:bg-soft max-md:min-h-12 [&_svg]:shrink-0 ${danger ? 'text-destructive' : ''}`}>
      <span className="grid w-6 shrink-0 place-items-center [&>svg]:size-[17px]">{mark}</span>
      <span className="min-w-0 flex-1 truncate font-medium">{name}</span>
      {note && <span className="max-w-[40%] shrink-0 truncate text-[13px] text-muted-foreground">{note}</span>}
      <ArrowRight aria-hidden className="size-3.5 text-muted-foreground opacity-0 group-data-[selected=true]:opacity-100" />
    </Command.Item>
  )
}
