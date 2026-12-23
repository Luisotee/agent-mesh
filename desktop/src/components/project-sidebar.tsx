import { Code, ConnectError } from '@connectrpc/connect'
import { Bot, ChevronRight, Filter, Layers, PanelLeftClose, PanelLeftOpen, Plus, Search, Server, SquareTerminal, Wand2 } from 'lucide-react'
import { AnimatePresence, m, useReducedMotion } from 'motion/react'
import { memo, useEffect, useMemo, useState, type KeyboardEvent } from 'react'
import { deleteRun, renameRun, retireAgent, setSetting, stopAgent, stopRun } from '@/actions'
import { jsonOf } from '@/prefs'
import type { JsonValue } from '@bufbuild/protobuf'
import { LiveRow } from './live-row'
import { Button } from '@/components/ui/button'
import { Chip, Chips } from '@/components/ui/chip'
import { ConfirmDialog } from '@/components/ui/confirm'
import { Input } from '@/components/ui/input'
import { ActionMenu, MoreButton, RowContextMenu, type MenuEntry } from '@/components/ui/menu'
import { Skeleton } from '@/components/ui/skeleton'
import { Tip } from '@/components/ui/tooltip'
import { useApp, useAppState, useHostState } from '@/context'
import { canArchive } from '@/agent-work'
import { githubNote } from '@/buckets'
import { withoutLead } from '@/leads'
import { isLead, repoName, roleLabel, statusSentence } from '@/derive'
import { AgentState, RunStatus, type Agent, type Run } from '@/gen/agentmesh/v1/types_pb'
import { useAccountName, useAgentWait, useKeys, useSidebarHosts, useWorkersBusy } from '@/hooks'
import { hueStyle } from '@/hue'
import { displayChord } from '@/keys'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { buildHosts, filterSections, groupsOf, helpersLabel, anyWorking, sameAgents, sameLead, sameProject, rowEnded, sameWorker, type GroupRow, type HostSection, type LeadRow, type ProjectRow, type WorkerRow } from '@/sidebar'
import { ArchiveDialog } from './agent-work'
import { AddProjectDialog } from './add-project'
import { RecordControl } from './record-control'
import { SidebarFooter } from './sidebar-footer'
import { leadEntries, resume, stopped } from './hand-over'
import { cliChoices, cliName, cliUnavailable } from '@/cli'
import { AgentStateIcon } from './state-icon'
import { ModelBadge } from './model-badge'
import { shownEffort, shownModel } from '../models'
import { WaitingList } from './waiting-list'

const NO_HIDDEN: Record<string, string[]> = {}

/**
 * The one sidebar: the projects of every connected host in one list, each with its runs as their leads and the
 * workers under a lead (folded until opened). Reviewers and askers are a chip on the agent they work for (the run's own are in the Live tray's background cards). Right-click,
 * the hover ⋯ and Shift+F10 open a row's menu. The footer holds the quota, settings and what adds things.
 */
export function ProjectSidebar({ mode }: { mode?: 'rail' | 'drawer' } = {}) {
  const app = useApp()
  const hosts = useAppState((s) => s.hosts)
  const pins = useAppState((s) => s.pins)
  const hidden = useAppState((s) => s.hidden) ?? NO_HIDDEN
  const folded = useAppState((s) => s.sidebarCollapsed)
  // The window's layout can fix which sidebar this is: the strip of icons (a tablet) or the full one (the drawer).
  const collapsed = mode ? mode === 'rail' : folded
  const side = useSidebarHosts(hosts)
  const built = useMemo(() => buildHosts(side, pins), [side, pins])
  // The filter box narrows the tree in place; it is not kept, and Esc clears it.
  const [query, setQuery] = useState('')
  const filtering = query.trim() !== ''
  const sections = useMemo(() => filterSections(built, query), [built, query])
  // A super project's repos are one tree: they are never taken off the sidebar one by one.
  const projects = useMemo(() => sections.flatMap((h) => [...h.groups.flatMap((g) => [...(g.own ? [g.own] : []), ...g.projects]), ...h.projects]), [sections])
  // A project taken off the sidebar comes back while something in it waits on the user.
  // A filter finds a project taken off the sidebar too, in its place.
  const isShown = (p: ProjectRow) => filtering || p.needs > 0 || !(hidden[p.hostId] ?? []).includes(p.repo)
  const hiddenRows = sections.flatMap((h) => h.projects.filter((p) => !isShown(p)))
  const shown = projects.filter((p) => !hiddenRows.includes(p))
  const many = hosts.length > 1
  const keys = useKeys(hosts)
  const loading = side.some((h) => h.loading)
  // The host a project is being added on.
  const [adding, setAdding] = useState<string>()
  const addHost = hosts.find((h) => h.info.id === adding)
  const setups = sections.filter((h) => h.setup)
  // A rename (F2, the palette) edits the title on the run's lead row: the sidebar unfolds to it, and the project
  // unfolds it in its place. A run with no row to edit on (its project removed from the sidebar) is no rename.
  const renaming = useAppState((s) => s.renaming)
  const renamable = !!renaming && shown.some((p) => p.hostId === renaming.hostId && [...p.runs, ...p.earlier].some((r) => r.run.id === renaming.runId && !!r.lead))
  useEffect(() => {
    if (!renaming || loading) return
    if (!renamable) app.renameRun(undefined)
    else if (collapsed) app.setSidebarCollapsed(false)
  }, [app, renaming, renamable, collapsed, loading])
  if (collapsed) {
    return (
      <aside aria-label="Sidebar" className="flex w-14 shrink-0 flex-col items-center gap-2 border-r bg-surface py-3">
        <Tip side="right" label={`Show the sidebar (${displayChord(keys.sidebar)})`}>
          <Button size="icon" variant="ghost" aria-label="Show the sidebar" onClick={() => app.setSidebarCollapsed(false)}><PanelLeftOpen /></Button>
        </Tip>
        <RecordControl compact />
        <nav aria-label="Projects" className="flex min-h-0 flex-1 flex-col items-center gap-1.5 overflow-y-auto">
          {shown.map((p) => (
            <Tip key={p.key} side="right" label={many ? `${p.name} on ${p.hostName}` : p.name}>
              <button type="button" aria-label={p.name} onClick={() => app.setSidebarCollapsed(false)} className={cn('relative rounded-md outline-none coarse:p-3 focus-visible:ring-2 focus-visible:ring-ring', !p.up && 'opacity-50')}>
                <ProjectTile project={p} />
                {p.needs > 0 && <span className="absolute -top-1 -right-1 grid min-w-4 place-items-center rounded-full bg-glow px-1 text-xs leading-4 font-bold text-primary-foreground tabular-nums">{p.needs}</span>}
              </button>
            </Tip>
          ))}
        </nav>
      </aside>
    )
  }
  return (
    <aside aria-label="Sidebar" className={cn('flex flex-col border-r bg-surface', mode === 'drawer' ? 'h-full w-full' : 'w-72 shrink-0')}>
      <div className="flex items-center gap-1 px-2 pt-2 pb-1.5">
        <div className="relative min-w-0 flex-1">
          <Filter className="pointer-events-none absolute top-1/2 left-2 size-3.5 -translate-y-1/2 text-muted-foreground" aria-hidden />
          <Input
            type="search"
            aria-label="Filter projects"
            placeholder="Filter projects"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => { if (e.key === 'Escape' && query) { e.stopPropagation(); setQuery('') } }}
            className="h-7 pl-7 coarse:h-11"
          />
        </div>
        <Tip label={`Search everything${keys.search ? ` (${displayChord(keys.search)})` : ''}`}>
          <Button size="icon" variant="ghost" data-sidebar-search aria-label="Search everything" onClick={() => app.openPalette(true)}><Search /></Button>
        </Tip>
        <Tip label={`Fold the sidebar (${displayChord(keys.sidebar)})`}>
          <Button size="icon" variant="ghost" aria-label="Fold the sidebar" onClick={() => app.setSidebarCollapsed(true)}><PanelLeftClose /></Button>
        </Tip>
      </div>
      <LiveRow />
      <nav aria-label="Projects" className="flex min-h-0 flex-1 flex-col">
        <div className="min-h-0 flex-1 overflow-y-auto pb-3">
          {hosts.map((h) => <HostWaiting key={h.info.id} host={h} many={many} />)}
          {hosts.map((h) => <GithubNote key={h.info.id} host={h} many={many} />)}
          {setups.length > 0 && (
            <ul aria-label="Setup" className="px-1.5 pt-1.5">
              {setups.map((h) => <SetupItem key={h.hostId} section={h} many={many} />)}
            </ul>
          )}
          {filtering && sections.length === 0 && <p role="status" className="px-4 py-4 text-center text-xs text-muted-foreground">Nothing matches.</p>}
          {sections.map((h) => <HostSectionView key={h.hostId} section={h} many={many} hidden={hidden} filtering={filtering} onAdd={() => setAdding(h.hostId)} />)}
          {hiddenRows.length > 0 && <HiddenProjects rows={hiddenRows} />}
        </div>
      </nav>
      <SidebarFooter />
      {addHost && <AddProjectDialog host={addHost} onClose={() => setAdding(undefined)} />}
    </aside>
  )
}

/** Where a new chat starts: a project, a super project, or (neither) a project the draft asks for. */
interface Scope { repo?: string; group?: string }

/** The entries that start a chat: a lead, then a plain agent on each CLI the host has. One click opens a draft; nothing starts until its first message. */
function startEntries(app: ReturnType<typeof useApp>, hostId: string, scope: Scope, disabled = false): MenuEntry[] {
  const h = hostOf(app, hostId)
  const clis = cliChoices(h?.store.getState().settings ?? {}, h?.store.getState().daemon)
  return [
    { label: scope.group ? 'New lead here' : 'New lead', onSelect: () => app.openDraft(hostId, { role: 'lead', ...scope }), disabled },
    ...clis.map((c): MenuEntry => { const why = cliUnavailable(c); return { label: `New ${cliName(c.kind)} agent`, hint: why, onSelect: () => app.openDraft(hostId, { role: 'agent', kind: c.kind, ...scope }), disabled: disabled || !!why } }),
  ]
}

/** A host's super projects (`projects.groups`), read from its settings. */
const groupsOfHost = (app: ReturnType<typeof useApp>, hostId: string): Record<string, string[]> => groupsOf(jsonOf(hostOf(app, hostId)?.store.getState().settings['projects.groups']))

/** Adds a repo to a super project, or takes it out (the list of a group of fewer than two is dropped by the host's check, so the last one leaves with its group). */
function superEntries(app: ReturnType<typeof useApp>, hostId: string, repo: string, groups: Record<string, string[]>): MenuEntry[] {
  if (!repo) return []
  const host = hostOf(app, hostId)
  const save = (next: Record<string, string[]>) => host && void setSetting(host.client, 'projects.groups', next as JsonValue).catch((e) => app.notify(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e), 'error'))
  const names = Object.keys(groups)
  const mine = names.filter((n) => groups[n]!.includes(repo))
  return [
    'separator',
    ...names.filter((n) => !mine.includes(n)).map((n): MenuEntry => ({ label: `Add to super project ${n}`, onSelect: () => save({ ...groups, [n]: [...groups[n]!, repo] }) })),
    ...mine.map((n): MenuEntry => ({ label: `Take out of super project ${n}`, onSelect: () => save(Object.fromEntries(Object.entries(groups).flatMap(([k, v]) => (k !== n ? [[k, v]] : v.length > 2 ? [[k, v.filter((r) => r !== repo)]] : []))) as Record<string, string[]>) })),
    { label: 'New super project…', onSelect: () => app.openSuperProject(hostId, repo) },
  ]
}

/** The first-run assistant's chat, above the projects: it is no project. */
function SetupItem({ section, many }: { section: HostSection; many: boolean }) {
  const app = useApp()
  const lead = section.setup?.lead
  const selected = useAppState((s) => s.hostId === section.hostId && !!lead && s.agentId === lead.id)
  const label = many ? `Setup on ${section.hostName}` : 'Setup'
  return (
    <li>
      <button
        type="button"
        data-sidebar-row="agent"
        data-host-id={section.hostId}
        data-agent-id={lead?.id}
        aria-current={selected ? 'true' : undefined}
        aria-label={label}
        onClick={() => void app.openSetup(section.hostId)}
        className={cn('flex w-full min-w-0 items-center gap-2 rounded-md px-2 py-1 text-left text-[13px] outline-none coarse:py-2.5 hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring', selected && 'bg-accent', !section.up && 'opacity-60')}
      >
        {lead ? <AgentStateIcon hostId={section.hostId} agent={lead} /> : <Wand2 className="size-4 text-muted-foreground" />}
        <span className="min-w-0 flex-1 truncate font-medium">{many ? <>Setup <span className="font-normal text-muted-foreground">· {section.hostName}</span></> : 'Setup'}</span>
        {lead && lead.needsInput > 0 && <span aria-label="waiting on you" className="size-2 rounded-full bg-glow" />}
      </button>
    </li>
  )
}

/** One host: its name (always shown), its + menu, its super projects and its projects. */
function HostSectionView({ section: h, many, hidden, filtering, onAdd }: { section: HostSection; many: boolean; hidden: Record<string, string[]>; filtering: boolean; onAdd: () => void }) {
  const app = useApp()
  const shown = h.projects.filter((p) => filtering || p.needs > 0 || !(hidden[p.hostId] ?? []).includes(p.repo))
  const entries: MenuEntry[] = [...startEntries(app, h.hostId, {}, !h.up), 'separator', { label: 'Add a project…', onSelect: onAdd, disabled: !h.up }]
  return (
    <section aria-label={`Host ${h.hostName}`}>
      <div className="flex items-center justify-between gap-1 pr-2 pl-3">
        <h2 className="flex min-w-0 items-center gap-1.5 pt-2 pb-0.5 text-xs font-semibold text-muted-foreground">
          {!h.here && <Server className="size-3.5 shrink-0" aria-hidden />}
          <span className="truncate">{h.hostName}</span>
          {!h.up && <Tip label={h.down ?? ''}><Chip tabIndex={0}>offline</Chip></Tip>}
        </h2>
        <ActionMenu
          entries={entries}
          trigger={<Button size="icon" variant="ghost" className="mt-1 size-6" aria-label={many ? `New on ${h.hostName}` : 'New'}><Plus className="size-4" /></Button>}
        />
      </div>
      {h.loading && h.projects.length === 0 && h.groups.length === 0 && <SidebarSkeleton />}
      {!h.loading && !filtering && h.projects.length === 0 && h.groups.length === 0 && (
        <div className="flex flex-col items-center gap-2 px-4 py-4 text-center text-xs text-muted-foreground">
          <p>No projects yet.</p>
          <Button size="sm" variant="secondary" disabled={!h.up} onClick={onAdd}><Plus /> Add a project</Button>
        </div>
      )}
      <ul className="px-1.5">
        {h.groups.map((g) => <GroupItem key={g.key} group={g} many={many} filtering={filtering} />)}
        {shown.map((p) => <ProjectItem key={p.key} project={p} many={many} hidden={(hidden[p.hostId] ?? []).includes(p.repo)} filtering={filtering} />)}
      </ul>
    </section>
  )
}

/** A super project: several repos as one tree, and an agent at the group that has each repo's rules. */
function GroupItem({ group: g, many, filtering }: { group: GroupRow; many: boolean; filtering: boolean }) {
  const app = useApp()
  const [folded, setFolded] = useState(false)
  const open = filtering || !folded
  const up = g.projects.every((p) => p.up)
  // The group's own agents run in its scratch folder: their runs hang off its header like a project's, and with none of them the group offers to start one.
  const busy = !!g.own && g.own.runs.length + g.own.earlier.length + g.own.also.length > 0
  const entries: MenuEntry[] = [
    ...startEntries(app, g.hostId, { group: g.name }, !up),
    'separator',
    { label: 'Guidance…', onSelect: () => app.openGroupGuidance({ hostId: g.hostId, name: g.name }) },
    { label: 'Remove the super project', onSelect: () => app.removeSuperProject(g.hostId, g.name), destructive: true },
  ]
  return (
    <li aria-label={`Super project ${g.name}`}>
      <RowContextMenu entries={entries}>
        <div data-row className="group flex items-center gap-1 rounded-md pr-1 hover:bg-accent">
          <button type="button" data-sidebar-row="project" aria-expanded={open} onClick={() => setFolded(open)} onKeyDown={menuKey} className="flex min-w-0 flex-1 items-center gap-2 rounded-md py-1 pl-1 text-left text-[13px] outline-none coarse:py-2.5 focus-visible:ring-2 focus-visible:ring-ring">
            <ChevronRight className={cn('size-3.5 shrink-0 text-muted-foreground transition-transform motion-reduce:transition-none', open && 'rotate-90')} />
            <span aria-hidden className="grid size-5 shrink-0 place-items-center rounded-md bg-muted text-muted-foreground"><Layers className="size-3" /></span>
            <span className="min-w-0 flex-1 truncate font-semibold">{g.name}</span>
            <Chip>{g.projects.length} repos</Chip>
          </button>
          {g.needs > 0 && <span aria-label={`${g.needs} waiting on you`} className="grid min-w-5 place-items-center rounded-full bg-glow px-1.5 text-xs leading-5 font-bold text-primary-foreground tabular-nums">{g.needs}</span>}
          <span data-row-more className="contents"><MoreButton label={`Menu of ${g.name}`} entries={entries} /></span>
        </div>
      </RowContextMenu>
      {open && (
        <div className="ml-2.5 border-l pl-0.5">
          {!busy && up && !filtering && <StartActions hostId={g.hostId} scope={{ group: g.name }} />}
          {g.own && <RunLists project={g.own} filtering={filtering} />}
          <ul>
            {g.projects.map((p) => <ProjectItem key={p.key} project={p} many={many} hidden={false} grouped filtering={filtering} />)}
          </ul>
        </div>
      )}
    </li>
  )
}

const sidebarRows = () => [...document.querySelectorAll<HTMLElement>('nav[aria-label="Projects"] [data-sidebar-row]')]

/** Opens the agent row after (1) or before (-1) the open one in the sidebar, as it is shown (the `sidebar_next`/`sidebar_prev` keys). */
export function stepSidebar(by: 1 | -1): void {
  const rows = sidebarRows().filter((r) => r.dataset.sidebarRow === 'agent' && !r.closest('[data-also]'))
  if (rows.length === 0) return
  const at = rows.findIndex((r) => r.getAttribute('aria-current') === 'true')
  const next = rows[at < 0 ? (by > 0 ? 0 : rows.length - 1) : (at + by + rows.length) % rows.length]!
  next.click()
  next.focus()
}

function SidebarSkeleton() {
  return (
    <div role="status" aria-label="Loading the projects" className="flex flex-col gap-2 px-3 py-2"><span className="sr-only">Loading the projects</span>
      {[0, 1, 2, 3].map((i) => (
        <div key={i} className="flex items-center gap-2 py-1">
          <Skeleton className="size-6 rounded-md" />
          <Skeleton className="w-2/3" />
        </div>
      ))}
    </div>
  )
}

function HostWaiting({ host, many }: { host: HostRuntime; many: boolean }) {
  return <WaitingList host={host} label={many ? host.info.name : undefined} />
}

function GithubNote({ host, many }: { host: HostRuntime; many: boolean }) {
  const problem = useHostState(host, (s) => s.githubProblem)
  const note = githubNote(problem)
  if (!note) return null
  return <p role="note" className="mx-3 mt-2 rounded-md border border-dashed px-2 py-1.5 text-xs text-muted-foreground">{many ? `${host.info.name}: ` : ''}{note}</p>
}

/** A project's mark: its initial on its hue. */
function ProjectTile({ project }: { project: ProjectRow }) {
  return (
    <span style={hueStyle(project.repo)} aria-hidden className="grid size-5 shrink-0 place-items-center rounded-md bg-identity/20 text-xs font-bold text-identity">
      {(project.name[0] ?? '?').toUpperCase()}
    </span>
  )
}

const hostOf = (app: ReturnType<typeof useApp>, hostId: string) => app.store.getState().hosts.find((h) => h.info.id === hostId)

/** Opens a row's menu from the keyboard (Shift+F10, the menu key): the row's ⋯ button opens it. */
function menuKey(e: KeyboardEvent<HTMLElement>) {
  if ((e.key === 'F10' && e.shiftKey) || e.key === 'ContextMenu') {
    e.preventDefault()
    e.stopPropagation()
    e.currentTarget.closest('[data-row]')?.querySelector<HTMLElement>('[data-row-more] button')?.click()
  }
}

const ProjectItem = memo(ProjectItemView, (a, b) => a.many === b.many && a.hidden === b.hidden && a.grouped === b.grouped && a.filtering === b.filtering && sameProject(a.project, b.project))

function ProjectItemView({ project: p, many, hidden, grouped, filtering }: { project: ProjectRow; many: boolean; filtering?: boolean; /** Taken off the sidebar, and back while something in it waits on the user. */ hidden: boolean; /** One of a super project's repos: it leaves the group by the project's menu, not the sidebar. */ grouped?: boolean }) {
  const app = useApp()
  // A super project's repo with no run is folded (the group lists its repos, and a folded one is a row, not an empty body) and opens
  // by itself when a run starts in it; a click flips whatever it would be.
  const idle = !!grouped && p.runs.length + p.earlier.length + p.also.length === 0
  const [flipped, setFlipped] = useState(false)
  const folded = idle !== flipped
  const open = filtering || !folded
  const renaming = useAppState((s) => (s.renaming?.hostId === p.hostId ? s.renaming.runId : undefined))
  const renamingEarlier = !!renaming && p.earlier.some((r) => r.run.id === renaming)
  const host = useAppState((s) => s.hosts.find((h) => h.info.id === p.hostId))
  const [dialog, setDialog] = useState<RowDialog>()
  const ended = p.earlier.filter(rowEnded)
  if (folded && renaming && (renamingEarlier || p.runs.some((r) => r.run.id === renaming))) setFlipped(idle)
  const entries: MenuEntry[] = [
    ...startEntries(app, p.hostId, { repo: p.repo }, !p.repo || !p.up),
    { label: 'Project settings…', onSelect: () => app.openProjectSettings({ hostId: p.hostId, repo: p.repo }), disabled: !p.repo },
    'separator',
    { label: p.pinned ? 'Unpin' : 'Pin', onSelect: () => app.togglePin(p.hostId, p.repo), disabled: !p.repo },
    { label: 'Copy path', onSelect: () => app.copyText(p.repo, 'the path'), disabled: !p.repo },
    ...(canDelete(app, p.hostId) && ended.length > 0
      ? [{ label: `Delete ${ended.length} ended ${ended.length === 1 ? 'run' : 'runs'}…`, onSelect: () => setDialog({ kind: 'delete', runIds: ended.map((r) => r.run.id), title: p.name }), destructive: true }]
      : []),
    ...(grouped
      ? []
      : [
          hidden
            ? { label: 'Keep in the sidebar', onSelect: () => app.toggleHidden(p.hostId, p.repo, false), disabled: !p.repo }
            : { label: 'Remove from the sidebar', onSelect: () => app.toggleHidden(p.hostId, p.repo, true), disabled: !p.repo },
        ]),
    ...superEntries(app, p.hostId, p.repo, groupsOfHost(app, p.hostId)),
  ]
  const label = many ? `${p.name} on ${p.hostName}` : p.name
  const empty = p.runs.length === 0 && p.earlier.length === 0 && p.also.length === 0
  return (
    <li style={hueStyle(p.repo)} aria-label={label} className={cn(!p.up && 'opacity-60')}>
      <RowContextMenu entries={entries}>
        <div data-row className="group flex items-center gap-1 rounded-md pr-1 hover:bg-accent">
          <button
            type="button"
            data-sidebar-row="project"
            aria-expanded={open}
            onClick={() => setFlipped(idle !== open)}
            onKeyDown={menuKey}
            title={p.repo || undefined}
            className="flex min-w-0 flex-1 items-center gap-2 rounded-md py-1 pl-1 text-left text-[13px] outline-none coarse:py-2.5 focus-visible:ring-2 focus-visible:ring-identity"
          >
            <ChevronRight className={cn('size-3.5 shrink-0 text-muted-foreground transition-transform motion-reduce:transition-none', open && 'rotate-90')} />
            <ProjectTile project={p} />
            <span className="min-w-0 flex-1 truncate font-semibold">{p.name}</span>
          </button>
          {p.needs > 0 && <span aria-label={`${p.needs} waiting on you`} className="grid min-w-5 place-items-center rounded-full bg-glow px-1.5 text-xs leading-5 font-bold text-primary-foreground tabular-nums">{p.needs}</span>}
          <span data-row-more className="contents"><MoreButton label={`Menu of ${label}`} entries={entries} /></span>
        </div>
      </RowContextMenu>
      {open && (
        <div className="ml-2.5 border-l border-identity/30 pl-0.5">
          {empty && p.repo && p.up && <StartActions hostId={p.hostId} scope={{ repo: p.repo }} />}
          <RunLists project={p} filtering={filtering} />
        </div>
      )}
      <RowDialogs host={host} dialog={dialog} onClose={() => setDialog(undefined)} />
    </li>
  )
}

/** A project's runs as their leads, then the folded "Also working here" and "Earlier": a project's body, and a super project's own runs under its header. */
function RunLists({ project: p, filtering }: { project: ProjectRow; filtering?: boolean }) {
  const renaming = useAppState((s) => (s.renaming?.hostId === p.hostId ? s.renaming.runId : undefined))
  const renamingEarlier = !!renaming && p.earlier.some((r) => r.run.id === renaming)
  return (
    <>
      <ul>
        <AnimatePresence initial={false}>
          {p.runs.map((r) => <LeadItem key={r.run.id} row={r} />)}
        </AnimatePresence>
      </ul>
      {p.also.length > 0 && (
        <Folded title="Also working here" count={p.also.length} also filtering={filtering}>
          {p.also.map((r) => <LeadItem key={r.run.id} row={r} elsewhere />)}
        </Folded>
      )}
      {p.earlier.length > 0 && (
        <Folded title="Earlier" count={p.earlier.length} open={renamingEarlier} filtering={filtering}>
          {p.earlier.map((r) => <LeadItem key={r.run.id} row={r} />)}
        </Folded>
      )}
    </>
  )
}

/** What a project or a super project with no run offers: a plain agent (its draft starts on the project's last CLI and lists them all), a lead, or a terminal; all at the scope (a project's folder, or a group). */
function StartActions({ hostId, scope }: { hostId: string; scope: Scope }) {
  const app = useApp()
  const fail = (e: unknown) => app.notify(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e), 'error')
  return (
    <div className="flex gap-0.5 py-0.5 pl-6">
      <Tip label="A plain agent, like claude in a terminal: pick the CLI in the draft">
        <Button size="sm" variant="ghost" className="h-5 px-1.5 text-xs" onClick={() => app.openDraft(hostId, { role: 'agent', ...scope })}><Bot className="size-3.5" /> Agent</Button>
      </Tip>
      <Button size="sm" variant="ghost" className="h-5 px-1.5 text-xs" onClick={() => app.openDraft(hostId, { role: 'lead', ...scope })}><Plus className="size-3.5" /> Lead</Button>
      <Button size="sm" variant="ghost" className="h-5 px-1.5 text-xs" onClick={() => void app.newShell(hostId, scope.repo ?? '', scope.group).catch(fail)}><SquareTerminal className="size-3.5" /> Terminal</Button>
    </div>
  )
}

/** A folded part of a project: "Earlier", or "Also working here" (`also`: copies of rows the sidebar has elsewhere, which Alt+↑/↓ skips). `open` unfolds it from outside (a rename in it). */
function Folded({ title, count, also, open: forced, filtering, children }: { title: string; count: number; also?: boolean; open?: boolean; /** A filter shows what it found, and leaves the fold as it was when cleared. */ filtering?: boolean; children: React.ReactNode }) {
  const [open, setOpen] = useState(false)
  // Forced open once, when `forced` turns on: a click can fold it again while the reason holds (the open agent is in it).
  const [wasForced, setWasForced] = useState(false)
  if (!!forced !== wasForced) {
    setWasForced(!!forced)
    if (forced) setOpen(true)
  }
  return (
    <div data-also={also ? '' : undefined}>
      <button type="button" aria-expanded={!!(open || filtering)} onClick={() => setOpen(!(open || filtering))} className="flex w-full items-center gap-1 rounded-md px-2 py-1 text-left text-xs text-muted-foreground outline-none coarse:py-2.5 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring">
        <ChevronRight className={cn('size-3 transition-transform motion-reduce:transition-none', (open || filtering) && 'rotate-90')} />
        {title} <span className="tabular-nums">{count}</span>
      </button>
      {(open || filtering) && <ul>{children}</ul>}
    </div>
  )
}

function HiddenProjects({ rows }: { rows: ProjectRow[] }) {
  const app = useApp()
  const [open, setOpen] = useState(false)
  return (
    <div className="px-1.5 pt-1">
      <button type="button" aria-expanded={open} onClick={() => setOpen(!open)} className="flex w-full items-center gap-1 rounded-md px-2 py-1 text-left text-xs text-muted-foreground outline-none coarse:py-2.5 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring">
        <ChevronRight className={cn('size-3 transition-transform motion-reduce:transition-none', open && 'rotate-90')} />
        Removed from the sidebar <span className="tabular-nums">{rows.length}</span>
      </button>
      {open && (
        <ul>
          {rows.map((p) => (
            <li key={p.key} className="flex items-center gap-2 px-2 py-1 text-xs">
              <ProjectTile project={p} />
              <span className="min-w-0 flex-1 truncate">{p.name}</span>
              <Button size="sm" variant="ghost" className="h-6 px-1.5 text-xs" onClick={() => app.toggleHidden(p.hostId, p.repo, false)}>Show</Button>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

/** The dialogs a row's menu can open, one at a time. */
type RowDialog = { kind: 'stop' | 'retire' | 'archive'; agent: Agent } | { kind: 'stoprun'; runId: string; title: string } | { kind: 'delete'; runIds: string[]; title: string } | undefined

const DELETE_LOSES = "Its chats, messages, plans and attachments are removed from the host for good, and so are its agents' lines in the cost report (the run's total stays as one row). Work in git stays: a worktree with changes, or a branch with commits no remote has, is kept on disk."

/** Whether the host can delete runs (a host from before `DeleteRun` has no such capability). */
const canDelete = (app: ReturnType<typeof useApp>, hostId: string) => !!hostOf(app, hostId)?.store.getState().daemon?.capabilities.includes('delete_run')

function RowDialogs({ host, dialog, onClose }: { host?: HostRuntime; dialog: RowDialog; onClose: () => void }) {
  const app = useApp()
  if (!host || !dialog) return null
  if (dialog.kind === 'delete') {
    const many = dialog.runIds.length > 1
    return (
      <ConfirmDialog
        open
        onOpenChange={(o) => !o && onClose()}
        title={many ? `Delete ${dialog.runIds.length} ended runs of ${dialog.title}?` : `Delete ${dialog.title}?`}
        description={many ? `Every agent in them has ended. ${DELETE_LOSES}` : `Every agent in it has ended. ${DELETE_LOSES}`}
        action={many ? 'Delete the runs' : 'Delete the run'}
        run={async () => {
          // Every run is tried; the dialog stays open with what was refused, and another try skips the runs the host has forgotten.
          const kept: string[] = []
          let refused = 0
          let why = ''
          for (const id of dialog.runIds) {
            try {
              const res = await deleteRun(host.client, id)
              for (const w of res.worktrees) if ((w.worktree && !w.worktreeRemoved) || (w.branch && w.branchKept)) kept.push(`${w.worktree || w.branch}: ${w.reason || 'it holds work'}`)
            } catch (e) {
              if (e instanceof ConnectError && e.code === Code.NotFound) continue
              refused++
              why ||= e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e)
            }
          }
          if (kept.length > 0) app.notify(`${refused > 0 ? 'Some of them were deleted' : 'Deleted'}. Kept on disk, with its work: ${kept.join('; ')}`)
          if (refused > 0) throw new Error(dialog.runIds.length > 1 ? `${refused} of ${dialog.runIds.length} could not be deleted: ${why}` : why)
        }}
      />
    )
  }
  if (dialog.kind === 'stoprun') {
    return (
      <ConfirmDialog open onOpenChange={(o) => !o && onClose()} title={`Stop ${dialog.title}?`} description="Every agent in the run is retired and the run is closed. A finished worktree goes; one with changes stays." action="Stop the run" run={() => stopRun(host.client, dialog.runId)} notes={(r) => (r as { leftUndone?: string[] }).leftUndone ?? []} />
    )
  }
  const a = dialog.agent
  if (dialog.kind === 'archive') return <ArchiveDialog host={host} agent={a} open onOpenChange={(o) => !o && onClose()} />
  return dialog.kind === 'stop' ? (
    <ConfirmDialog open onOpenChange={(o) => !o && onClose()} title={`Shut down ${a.name}?`} description="Its process ends; its conversation is kept." action="Shut down" run={() => stopAgent(host.client, a.id)} />
  ) : (
    <ConfirmDialog open onOpenChange={(o) => !o && onClose()} title={`Retire ${a.name}?`} description="Its process stops and its conversation is kept; a task or an answer brings it back." action="Retire" run={() => retireAgent(host.client, a.id)} notes={(r) => (r as { leftUndone?: string[] }).leftUndone ?? []} />
  )
}

/** What every agent's menu offers (a lead's adds the run's entries). */
function agentEntries(app: ReturnType<typeof useApp>, hostId: string, a: Agent, open: (d: RowDialog) => void): MenuEntry[] {
  const h = hostOf(app, hostId)
  const terminals = !!h?.store.getState().daemon?.capabilities.includes('terminals') && !!a.terminalId
  return [
    { label: 'Open chat', onSelect: () => app.selectAgent(hostId, a.id, 'chat') },
    { label: 'Open its terminal', onSelect: () => app.selectAgent(hostId, a.id, 'terminal'), disabled: !terminals },
    { label: 'Send a message…', onSelect: () => app.openMessage({ hostId, agentId: a.id }) },
    'separator',
    { label: 'Copy worktree path', onSelect: () => app.copyText(a.worktree, 'the worktree path'), disabled: !a.worktree },
    'separator',
    ...(stopped(a)
      ? [{ label: isLead(a) ? 'Resume lead' : 'Resume', onSelect: () => void resume(app, hostId, a) }]
      : [
          { label: 'Shut down', onSelect: () => open({ kind: 'stop', agent: a }), disabled: a.adoptedPid > 0, destructive: true },
          { label: 'Retire', onSelect: () => open({ kind: 'retire', agent: a }), destructive: true },
        ]),
  ]
}

/** Archive…, for an agent the host would archive (`canArchive`: a worker with a worktree of its own, not a peer or an adopted session). */
const archiveEntry = (a: Agent, open: (d: RowDialog) => void): MenuEntry[] => (canArchive(a) ? [{ label: 'Archive…', onSelect: () => open({ kind: 'archive', agent: a }), destructive: true }] : [])

/** A run, as its lead: open it, or open the chevron to see its workers. */
const LeadItem = memo(LeadItemView, (a, b) => a.elsewhere === b.elsewhere && sameLead(a.row, b.row))

function LeadItemView({ row, elsewhere }: { row: LeadRow; elsewhere?: boolean }) {
  const app = useApp()
  // Another run's lead may lead this one: the row is then its way in, and what is done to that lead is on its own row.
  const lead = row.ledBy ?? row.lead
  const host = useAppState((s) => s.hosts.find((h) => h.info.id === row.hostId))
  const selectedHere = useAppState((s) => s.hostId === row.hostId && !!s.agentId && s.agentId !== lead?.id && [...row.helpers, ...flatAgents(row.workers), ...row.ended].some((a) => a.id === s.agentId))
  // The title is edited under the lead's own project only, so one editor is ever open.
  const renaming = useAppState((s) => !elsewhere && s.renaming?.hostId === row.hostId && s.renaming.runId === row.run.id)
  // Unset, the open agent's lead is open, so the open agent's row is in sight; the chevron then decides.
  const [open, setOpen] = useState<boolean>()
  const [dialog, setDialog] = useState<RowDialog>()
  const expanded = open ?? selectedHere
  const title = row.run.title || row.lead?.name || 'Untitled run'
  const orphan = withoutLead(row.run, lead)
  const entries: MenuEntry[] = [
    ...(lead
      ? ([
          { label: 'Run summary', onSelect: () => { app.selectAgent(row.hostId, lead.id); app.setPanel(true) } },
          { label: 'Open the lead', onSelect: () => app.selectAgent(row.hostId, lead.id) },
        ] as MenuEntry[])
      : []),
    { label: 'Rename', onSelect: () => app.renameRun({ hostId: row.hostId, runId: row.run.id }), hint: 'F2' },
    { label: 'Add an agent', onSelect: () => app.openDraft(row.hostId, { role: 'worker', runId: row.run.id, repo: row.lead?.repo }) },
    ...leadEntries(app, row.hostId, row.run),
    { label: 'Copy run id', onSelect: () => app.copyText(row.run.id, 'the run id') },
    { label: 'Stop run…', onSelect: () => setDialog({ kind: 'stoprun', runId: row.run.id, title }), disabled: row.run.status !== RunStatus.OPEN, destructive: true },
    ...(canDelete(app, row.hostId) ? [{ label: 'Delete…', onSelect: () => setDialog({ kind: 'delete', runIds: [row.run.id], title }), disabled: !rowEnded(row), destructive: true }] : []),
    ...(lead && (!row.ledBy || orphan)
      ? (['separator', ...agentEntries(app, row.hostId, lead, setDialog).slice(1), ...archiveEntry(lead, setDialog)] as MenuEntry[])
      : []),
  ]
  const kids = row.workers.length > 0 || row.ended.length > 0
  const endedOpen = useAppState((s) => s.hostId === row.hostId && !!s.agentId && row.ended.some((a) => a.id === s.agentId))
  return (
    <m.li initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }} transition={{ duration: 0.14 }} aria-label={title}>
      <RowContextMenu entries={entries}>
        <div data-row className="group flex items-start gap-0.5 pr-1">
          {kids ? (
            <button type="button" aria-label={expanded ? `Fold ${title}` : `Show the workers of ${title}`} aria-expanded={expanded} onClick={() => setOpen(!expanded)} className="mt-1.5 grid size-5 shrink-0 place-items-center rounded text-muted-foreground outline-none coarse:size-9 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring">
              <ChevronRight className={cn('size-3.5 transition-transform motion-reduce:transition-none', expanded && 'rotate-90')} />
            </button>
          ) : (
            <span className="size-5 shrink-0" />
          )}
          {renaming ? (
            <RunTitleEditor host={host} run={row.run} onDone={() => app.renameRun(undefined)} />
          ) : lead ? (
            <AgentButton hostId={row.hostId} agent={lead} title={title} headline={row.run.headline} helpers={row.helpers} ledBy={row.ledBy?.name} noLead={orphan} onKeyDown={menuKey} />
          ) : (
            <span className="min-w-0 flex-1 truncate px-2 py-1.5 text-[13px] text-muted-foreground">{title}: no agents yet</span>
          )}
          <span data-row-more className="mt-1.5 flex"><MoreButton label={`Menu of ${title}`} entries={entries} /></span>
        </div>
      </RowContextMenu>
      {kids && expanded && (
        <ul className="ml-5 border-l border-identity/50 pl-1">
          <AnimatePresence initial={false}>
            {row.workers.map((w) => <WorkerItem key={w.agent.id} hostId={row.hostId} row={w} />)}
          </AnimatePresence>
          {row.ended.length > 0 && (
            <li data-ended>
              <Folded title="Ended" count={row.ended.length} open={endedOpen}>
                {row.ended.map((a) => <EndedItem key={a.id} hostId={row.hostId} agent={a} />)}
              </Folded>
            </li>
          )}
        </ul>
      )}
      <RowDialogs host={host} dialog={dialog} onClose={() => setDialog(undefined)} />
    </m.li>
  )
}

/** An ended agent (exited or retired), listed in its run's "Ended" fold: reachable, kept out of the tree. */
const EndedItem = memo(EndedItemView, (a, b) => a.hostId === b.hostId && a.agent === b.agent)

function EndedItemView({ hostId, agent: a }: { hostId: string; agent: Agent }) {
  const app = useApp()
  const host = useAppState((s) => s.hosts.find((h) => h.info.id === hostId))
  const [dialog, setDialog] = useState<RowDialog>()
  const entries: MenuEntry[] = [...agentEntries(app, hostId, a, setDialog), ...archiveEntry(a, setDialog)]
  return (
    <li>
      <RowContextMenu entries={entries}>
        <div data-row className="group flex items-start gap-0.5 pr-1">
          <AgentButton hostId={hostId} agent={a} helpers={[]} onKeyDown={menuKey} />
          <span data-row-more className="mt-1.5 flex"><MoreButton label={`Menu of ${a.name}`} entries={entries} /></span>
        </div>
      </RowContextMenu>
      <RowDialogs host={host} dialog={dialog} onClose={() => setDialog(undefined)} />
    </li>
  )
}

const flatAgents = (rows: WorkerRow[]): Agent[] => rows.flatMap((w) => [w.agent, ...w.helpers, ...flatAgents(w.workers)])

const WorkerItem = memo(WorkerItemView, (a, b) => a.hostId === b.hostId && sameWorker(a.row, b.row))

function WorkerItemView({ hostId, row }: { hostId: string; row: WorkerRow }) {
  const app = useApp()
  // Opacity is not covered by `MotionConfig`'s reduced motion (only transforms are).
  const still = !!useReducedMotion()
  const host = useAppState((s) => s.hosts.find((h) => h.info.id === hostId))
  const [dialog, setDialog] = useState<RowDialog>()
  const a = row.agent
  const entries: MenuEntry[] = [...agentEntries(app, hostId, a, setDialog), ...archiveEntry(a, setDialog)]
  return (
    <m.li initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }} transition={{ duration: still ? 0 : 0.14 }} style={row.elsewhere ? hueStyle(a.repo) : undefined}>
      <RowContextMenu entries={entries}>
        <div data-row className="group flex items-start gap-0.5 pr-1">
          <AgentButton hostId={hostId} agent={a} helpers={row.helpers} tag={row.elsewhere ? repoName(a.repo) : undefined} onKeyDown={menuKey} />
          <span data-row-more className="mt-1.5 flex"><MoreButton label={`Menu of ${a.name}`} entries={entries} /></span>
        </div>
      </RowContextMenu>
      {row.workers.length > 0 && (
        <ul className="ml-4 border-l border-identity/50 pl-1">
          <AnimatePresence initial={false}>
            {row.workers.map((w) => <WorkerItem key={w.agent.id} hostId={hostId} row={w} />)}
          </AnimatePresence>
        </ul>
      )}
      <RowDialogs host={host} dialog={dialog} onClose={() => setDialog(undefined)} />
    </m.li>
  )
}

/**
 * An agent's row: its state, what it is for (its about; the name is in the tooltip and the header), what it is doing
 * (a lead's headline, else its status), and chips for its helpers, repo and model.
 */
const AgentButton = memo(AgentButtonView, (a, b) => a.hostId === b.hostId && a.agent === b.agent && a.title === b.title && a.headline === b.headline && a.tag === b.tag && a.ledBy === b.ledBy && a.noLead === b.noLead && a.onKeyDown === b.onKeyDown && sameAgents(a.helpers, b.helpers))

function AgentButtonView({ hostId, agent: a, title, headline, helpers, tag, ledBy, noLead, onKeyDown }: { hostId: string; agent: Agent; title?: string; headline?: string; helpers: Agent[]; tag?: string; /** The run's row, when another run's lead leads it: that lead's name. */ ledBy?: string; /** The run's row, when nobody leads it. */ noLead?: boolean; onKeyDown?: (e: KeyboardEvent<HTMLButtonElement>) => void }) {
  const help = helpersLabel(helpers)
  const account = useAccountName(hostId, a.kind, a.account)
  const app = useApp()
  // A lead's own row is the selected one, not those of the other runs it leads.
  const selected = useAppState((s) => !ledBy && s.hostId === hostId && s.agentId === a.id)
  const wait = useAgentWait(useAppState((s) => s.hosts), hostId, a.id)
  const workers = useWorkersBusy(hostId, a)
  // What it is for is the row's text; with none, its name (a lead's is its run's title) so the row is never blank.
  const about = ledBy ? '' : a.about.trim()
  return (
    <button
      type="button"
      data-sidebar-row="agent"
      data-host-id={hostId}
      data-agent-id={a.id}
      aria-current={selected ? 'true' : undefined}
      aria-label={title ? `${title}, ${roleLabel(a)} ${a.name}` : a.name}
      title={about && about !== a.name ? `${a.name} — ${about}` : a.name}
      onClick={() => app.selectAgent(hostId, a.id)}
      onKeyDown={onKeyDown}
      className={cn(
        'flex min-w-0 flex-1 items-start gap-2 rounded-md px-1.5 py-1 text-left text-[13px] outline-none coarse:py-2 hover:bg-accent focus-visible:ring-2 focus-visible:ring-identity',
        selected && 'bg-identity/(--tint) hover:bg-identity/(--tint)',
        a.needsInput > 0 && 'bg-glow/10',
      )}
    >
      <span className="mt-0.5"><AgentStateIcon hostId={hostId} agent={a} /></span>
      <span className="min-w-0 flex-1">
        <span className="block truncate font-medium">{about || title || a.name}</span>
        <span className="block truncate text-xs text-muted-foreground">{(workers === 0 && headline) || statusSentence(a, wait, workers)}</span>
        <Chips className="mt-0.5 flex-wrap">
          {help && <Chip className={cn(anyWorking(helpers) && 'border-state-working/60')}>{help}</Chip>}
          {ledBy && <Chip title={`${ledBy} leads this run; its menu gives it back`}>Led by {ledBy}</Chip>}
          {noLead && <Chip className="border-state-needs/60 text-state-needs" title="Nobody leads this run: resume its lead or hand it over from its menu">No lead</Chip>}
          {tag && <Chip className="border-identity/50 text-identity">{tag}</Chip>}
          <ModelBadge kind={a.kind} model={shownModel(a)} effort={shownEffort(a)} account={account} effortInTip iconClassName="size-3" />
          {a.hostName && <Chip title={`Runs on the paired host ${a.hostName}`}>on {a.hostName}</Chip>}
        </Chips>
      </span>
    </button>
  )
}

/** A run's title, being edited: Enter saves, Escape keeps it, leaving the field saves. */
function RunTitleEditor({ host, run, onDone }: { host?: HostRuntime; run: Run; onDone: () => void }) {
  const [text, setText] = useState(run.title)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  async function save() {
    const next = text.trim()
    if (busy) return // Enter and the blur that follows it are one save
    if (!host || !next || next === run.title) return onDone()
    setBusy(true)
    try {
      await renameRun(host.client, run.id, next)
      onDone()
    } catch (e) {
      setError(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <form className="flex min-w-0 flex-1 flex-col gap-1 py-1" onSubmit={(e) => { e.preventDefault(); void save() }}>
      <Input aria-label="Run title" autoFocus value={text} onChange={(e) => setText(e.target.value)} onKeyDown={(e) => { if (e.key === 'Escape') { e.stopPropagation(); onDone() } }} onBlur={() => void save()} className="h-7 text-[13px] coarse:h-11" />
      {error && <span role="alert" className="text-xs text-destructive">{error}</span>}
    </form>
  )
}
