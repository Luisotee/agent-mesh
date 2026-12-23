import { Code, ConnectError } from '@connectrpc/connect'
import { createStore, type StoreApi } from 'zustand/vanilla'
import type { DesktopApi, HostInfo, NewHost, SocketEvent, SocketHandle } from '../shared/api'
import { waitingCount } from './derive'
import { createMeshClient, type MeshClient } from './actions'
import { HostConnection } from './connection'
import { messageLoader } from './messages'
import { hostRefresher } from './refresh'
import { isLive, noticeFor } from './notify'
import { appPrefs } from './prefs'
import { listAccounts, listProfiles, listSettings, startSetup } from './actions'
import { applyFrame, createHostStore, setAccounts, setProfiles, setSettings, storeSink, type HostStore } from './store'
import type { Frame } from './connection'
import { hostTransport } from './transport'
import { ActorClass } from './gen/agentmesh/v1/actor_pb'
import type { Agent } from './gen/agentmesh/v1/types_pb'
import type { ShellChange, ViewRequest } from './gen/agentmesh/v1/mesh_pb'
import { AgentRole } from './gen/agentmesh/v1/types_pb'
import { activate, cycleTab, closeTab, projectTabs, emptyWorkspace, focusPane, forgetHost, noteSpawned, pinSplit, pruneDismissed, setPaneTab, splitAtEdge, tabKey, unsplit, type Edge, type SplitDir, type TabRef, type WorkspaceState } from './workspace'
import { LAYOUT_KEY, layoutOf, parseLayout, pruneHost, restoreOf } from './layout'
import { agentProject } from './sidebar'
import { leaderOf } from './leads'
import { repoName, type JumpTarget } from './derive'
import { applyShellChange, isShellTab, shellIdOf, shellProject, shellTabId } from './shells'
import { closeShell as callCloseShell, listModelChoices, listShells, openShell, promptAgent, setLanguage, setSetting, spawnAgent, startRun, stopRun } from './actions'
import { draftProject, draftTabId, isDraftTab, slugOf, titleOf, type Draft, type DraftRole, type DraftSend } from './drafts'
import { groupsOf } from './sidebar'
import { refusal } from './models'
import { jsonOf } from './prefs'
import type { Layout } from './viewport'
import type { JsonValue } from '@bufbuild/protobuf'
import type { Shell } from './gen/agentmesh/v1/mesh_pb'
import type { DockNewAgents } from './prefs'

/** A host the app is connected to (or trying to be): its state, its client, its connection. */
export interface HostRuntime {
  info: HostInfo
  store: HostStore
  client: MeshClient
  connection: HostConnection
  /** Stops the host's timers and calls (its connection is stopped separately). */
  stop(): void
  /** Loads a run's stored messages (once; `retry` after a failure) for its agents' chats: they are read lazily, not at connect. */
  loadMessages(runId: string, retry?: boolean): void
  /** Reads the host's accounts again: they emit no event, so the Accounts screen calls this when it opens and after every write. */
  reloadAccounts(): Promise<void>
  /** A terminal's stream, by the path `OpenTerminal` gave. */
  openSocket(path: string, onEvent: (e: SocketEvent) => void): SocketHandle
}

/** What a host tells the app about, beyond its own state. */
export interface HostHooks {
  /** A worker started while the app was open (not one the user started, not history replayed): what the host's `app.dock.new_agents` says to do. */
  spawned(hostId: string, agent: Agent, mode: DockNewAgents): void
  /** An agent or the CLI asked the app to show a view (`OpenView`), on a host whose `app.open_views` is `openViews`. */
  view(hostId: string, request: ViewRequest, openViews: boolean): void
  /** A project shell opened or ended on the host (`ShellChange`): its tab bar follows without listing again. */
  shell(hostId: string, change: ShellChange): void
}

export function connectHost(api: Pick<DesktopApi, 'request' | 'openSocket' | 'shell'>, info: HostInfo, hooks?: HostHooks): HostRuntime {
  const store = createHostStore()
  const client = createMeshClient(hostTransport(api, info.id))
  const sink = storeSink(store)
  const loader = messageLoader(client, store, sink.log)
  const refresher = hostRefresher(client, store, sink.log)
  // Setting changes that arrive while the list is on its way are applied on top of it, not lost to it (and a late
  // list of an older connection is dropped).
  let settingsLoad = 0
  let pendingSettings: Frame[] = []
  let settingsReload: ReturnType<typeof setTimeout> | undefined
  const connection = new HostConnection({
    client,
    ...sink,
    onFrame: (f) => {
      const before = store.getState()
      sink.onFrame(f)
      if (f.case === 'event' && f.value.payload.case === 'settingChanged') {
        pendingSettings.push(f)
        if (f.value.payload.value.key === 'profiles') void listProfiles(client).then((r) => store.setState(setProfiles(r.profiles))).catch(() => {})
        // A feed update or a defaults.follow switch changes many settings' defaults and sources at once; the
        // event carries only the value, so list again (coalesced: a feed serial emits one event per key).
        if (f.value.payload.value.key === 'defaults.follow' || f.value.payload.value.toDefault) {
          if (settingsReload) clearTimeout(settingsReload)
          settingsReload = setTimeout(() => {
            // Same generation discipline as the snapshot list below: bump the counter so a slower
            // in-flight snapshot list cannot overwrite this fresher one, and replay queued events on top.
            const mine = ++settingsLoad
            void listSettings(client)
              .then((r) => {
                if (mine !== settingsLoad) return
                store.setState(setSettings(r.settings))
                for (const e of pendingSettings) store.setState((s) => applyFrame(s, e))
                pendingSettings = []
              })
              .catch(() => {})
          }, 250)
        }
      }
      if (f.case === 'view') hooks?.view(info.id, f.value, appPrefs(before.settings).openViews)
      if (f.case === 'shell') hooks?.shell(info.id, f.value)
      if (f.case === 'event') refresher.event(f.value)
      else if (f.case === 'snapshot' || f.case === 'resumed') refresher.synced()
      if (f.case === 'event') {
        const prefs = appPrefs(before.settings)
        const p = f.value.payload
        // A new agent the user didn't start themselves, seen as it happens: the dock's to show (and never to focus).
        if (p.case === 'agentSpawned' && p.value.agent && !before.agents[p.value.agent.id] && f.value.actor?.class !== ActorClass.DEVICE && isLive(f.value, Date.now(), before.clockSkewMs)) {
          hooks?.spawned(info.id, p.value.agent, prefs.dockNewAgents)
        }
        // The host marks the notices that notify (its `app.notify.*` settings); this only shows them.
        const n = noticeFor(f.value, Date.now(), before.clockSkewMs)
        if (n) {
          api.shell.notify({ tag: `${info.id}:${n.tag}`, title: n.title, body: n.body, sound: prefs.notifySound, hostId: info.id, agentId: n.agentId, tab: n.tab })
        }
      }
      if (f.case === 'snapshot') {
        void loader.resync(f.value.runs)
        const mine = ++settingsLoad
        pendingSettings = []
        void listProfiles(client)
          .then((r) => store.setState(setProfiles(r.profiles)))
          .catch((e: unknown) => sink.log(`couldn't load the profiles: ${e instanceof Error ? e.message : String(e)}`))
        void listAccounts(client)
          .then((r) => store.setState(setAccounts(r.accounts)))
          .catch((e: unknown) => sink.log(`couldn't load the accounts: ${e instanceof Error ? e.message : String(e)}`))
        void listSettings(client)
          .then((r) => {
            if (mine !== settingsLoad) return
            store.setState(setSettings(r.settings))
            for (const e of pendingSettings) store.setState((s) => applyFrame(s, e))
            pendingSettings = []
          })
          .catch((e: unknown) => sink.log(`couldn't load the settings: ${e instanceof Error ? e.message : String(e)}`))
      }
    },
  })
  connection.start()
  refresher.start()
  return {
    info,
    store,
    client,
    connection,
    stop: () => {
      if (settingsReload) clearTimeout(settingsReload)
      refresher.stop()
      loader.stop()
    },
    loadMessages: (runId, retry) => void (retry ? loader.retry(runId) : loader.ensure(runId)),
    reloadAccounts: () =>
      listAccounts(client)
        .then((r) => {
          store.setState(setAccounts(r.accounts))
        })
        .catch((e: unknown) => sink.log(`couldn't load the accounts: ${e instanceof Error ? e.message : String(e)}`)),
    openSocket: (path, onEvent) => api.openSocket(info.id, path, onEvent),
  }
}

export interface AppState extends WorkspaceState {
  loaded: boolean
  error?: string
  hosts: HostRuntime[]
  /** The host whose runs the sidebar shows. */
  hostId?: string
  /** The agent open in the main pane, with the host it belongs to. */
  agentId?: string
  /** Which view of that agent is showing. */
  tab: AgentTab
  /** The main pane shows the host's settings instead of an agent. */
  settingsOpen: boolean
  /** The main pane shows the host's pairing screen. */
  pairOpen: boolean
  /** The main pane shows every live agent as a grid ("Watch all"). */
  watchOpen: boolean
  /** The command palette is open. */
  paletteOpen: boolean
  /** The find bar is open (find in the window, Mod+F). */
  findOpen: boolean
  /** The app started with no host and hasn't yet looked for one on this machine: the first-run screen connects by itself, once. */
  firstRun: boolean
  /** Why the setup agent couldn't be opened, and on which host (shown in that host's empty pane only). */
  setupError?: { hostId: string; message: string }
  /** The sidebar is folded to a strip of icons (Ctrl+B). */
  sidebarCollapsed: boolean
  /** How much room the window has (`viewport.ts`, by the window's width). Not kept. */
  layout: Layout
  /** In a `phone` or `tablet` layout, the sidebar is open as a drawer over the content. Not kept: a reload starts it shut. */
  drawerOpen: boolean
  /** In a `phone` or `tablet` layout, the side panel is open as a sheet over the content. Not kept. */
  sheetOpen: boolean
  /** Projects the user took off the sidebar, by host id (device-local; one comes back while something in it waits on the user). */
  hidden: Record<string, string[]>
  /** The project whose settings dialog is open. */
  projectSettings?: { hostId: string; repo: string }
  /** The run whose title is being edited in the sidebar (F2, or its menu's Rename). */
  renaming?: { hostId: string; runId: string }
  /** Tabs closed in this session, the latest last (Ctrl+Shift+T opens them again; not kept). */
  closedTabs: TabRef[]
  /** The side panel beside the open agent is shown. */
  panelOpen: boolean
  /** The Send a message dialog, to this agent. */
  messageTo?: { hostId: string; agentId: string }
  /** The dialog that picks another lead for this run. */
  handOver?: { hostId: string; runId: string }
  /** The Rewind dialog, for this agent (its chat shows it: the prompts are the chat's). */
  rewindFor?: { hostId: string; agentId: string }
  /** The chats not started yet (`drafts.ts`), by their tab's agent id: device-local, nothing is on a host until the first message. */
  drafts: Record<string, Draft>
  /** The New super project dialog is open for this project (it starts the group). */
  superFor?: { hostId: string; repo: string }
  /** The super project whose guidance dialog is open (by its name in `projects.groups`). */
  groupGuidance?: { hostId: string; name: string }
  /** What the settings screen is filtered by when it opens (the palette's "Keyboard shortcuts"). */
  settingsQuery: string
  /** A setting an agent brought the user to (`OpenView` with `--key`): its row is scrolled to and marked while Settings is open. */
  settingsKey?: string
  /** An account-login terminal an agent brought the user to (`OpenView --view terminal` naming it): shown in its own dialog, already started on the host. */
  loginView?: { hostId: string; terminalId: string }
  /** A queued prompt taken back to edit, for its agent's composer to take (and clear). */
  composerFill?: { agentId: string; text: string; /** Images to put back in its strip (a rewound prompt's), by host path. */ images?: string[] }
  /** The tab being dragged (not kept: it only shows the edges a tab can be dropped on). */
  dragTab?: TabRef
  /** Views an agent or the CLI asked the app to show, waiting for the user to open or dismiss them (the toasts). */
  viewRequests: ViewRequestRow[]
  /** What the app says about something that failed or finished (a toast, gone after a few seconds). Not kept. */
  notices: Notice[]
  /** The projects the user pinned (the sidebar and the New workspace dialog list them first), by host id (device-local, with the layout). */
  pins: Record<string, string[]>
  /** A message an `OpenView` plan names: its card scrolls into view and is marked for a moment, then the card clears this. */
  focusMessage?: { hostId: string; id: string }
  /** The project shells of each host, once listed (absent: not read yet, so a restored shell tab is not judged gone). */
  shells: Record<string, Shell[]>
  /** Why a host's shells could not be read (its tabs are then not judged, and say so). */
  shellsError: Record<string, string>
  /** A shell tab being closed: the user is asked whether to end the shell or keep it running. */
  closingShell?: TabRef
}

/** An agent's views: its chat, and its own CLI. (A run's summary is the side panel's.) */
export type AgentTab = 'chat' | 'terminal'

export interface AppModel {
  store: StoreApi<AppState>
  api: DesktopApi
  load(): Promise<void>
  addHost(h: NewHost): Promise<void>
  /** Connects to the daemon found on this machine (`api.local`) and saves it as a host; `setup`: opens the setup chat on it. */
  connectLocal(id: string, setup?: boolean): Promise<void>
  /** Opens the chat with the setup agent of a host, starting it if it isn't running. `kind` names its CLI (another CLI restarts setup on it); `tier` its model tier. */
  openSetup(hostId: string, kind?: string, tier?: string): Promise<void>
  removeHost(id: string): Promise<void>
  selectHost(id: string): void
  selectAgent(hostId: string, agentId: string | undefined, tab?: AgentTab): void
  setTab(tab: AgentTab): void
  /** Closes an agent's tab; when it was the open one, the next to its right shows. */
  closeTab(ref: TabRef, force?: boolean): void
  /** Reads a host's project shells (on connect, and when the + menu opens). */
  loadShells(hostId: string): Promise<void>
  /** Starts a shell in a project's folder and opens its tab. */
  /** A shell in a project's folder, or with a `group` (and no repo) in that super project's own folder. */
  newShell(hostId: string, repo: string, group?: string): Promise<void>
  /**
   * Opens an empty chat as a tab: a lead, a plain agent (the CLI as the user's own conversation, like running it in a terminal)
   * or one more worker of a run. Nothing is created on the host until `sendDraft`.
   */
  openDraft(hostId: string, at: { role: DraftRole; kind?: string; repo?: string; group?: string; runId?: string }): void
  /**
   * The first message of a draft: starts the run (a worker's has one) and the agent with the choices made by the composer, then
   * the tab becomes the agent's chat. The host says why it can't (the draft stays), and a run made for it is stopped again.
   */
  sendDraft(draftId: string, send: DraftSend): Promise<void>
  /** Opens (or, undefined, closes) the dialog that makes a super project of repos, starting with this one. */
  openSuperProject(hostId: string, repo: string): void
  closeSuperProject(): void
  /** Takes a super project off the host's `projects.groups` (its repos stay projects). */
  removeSuperProject(hostId: string, name: string): Promise<void>
  /** Ends a shell (the host stops it) and closes its tab. */
  endShell(hostId: string, shellId: string): Promise<void>
  /** Answers the close question: `keep` closes the tab and leaves the shell running; else the question goes away. */
  closeShellTab(ref: TabRef, keep: boolean): void
  /** Moves a tab to where another is in the strip (a tab dragged onto another). */
  moveTab(ref: TabRef, to: TabRef): void
  /** The tab after (1) or before (-1) the open one, in its project's tab bar. */
  cycleTab(by: 1 | -1): void
  /** Shows or hides the live dock; showing it clears its count. */
  setDock(open: boolean): void
  /** Shows an agent in a pane beside the main one (the dock's "pin as a split", the tab's split button). */
  pinSplit(hostId: string, agentId: string): void
  /** A tab is being dragged (or the drag ended: `undefined`). */
  setDragTab(ref: TabRef | undefined): void
  /** A tab dropped on an edge of the main pane: it opens as a split there. */
  splitAtEdge(ref: TabRef, edge: Edge): void
  /** Takes a pane away from beside the main one; its tab stays open. */
  unsplit(ref: TabRef): void
  /** Changes the view a pane beside the main one is on. */
  setPaneTab(ref: TabRef, tab: AgentTab): void
  /** Makes a pane beside the main one the main pane. */
  focusPane(ref: TabRef): void
  setSplitDir(dir: SplitDir): void
  /** Takes a tile off the dock until its agent's state changes. */
  dismissTile(hostId: string, agentId: string): void
  openSettings(open: boolean, query?: string, key?: string): void
  openPalette(open: boolean): void
  openFind(open: boolean): void
  /** Folds or unfolds the sidebar; where there is less room (a `phone` or `tablet` layout) it shuts or opens its drawer instead. */
  setSidebarCollapsed(collapsed: boolean): void
  /** Tells the model how much room the window has; a layout with less room starts with the drawer and the sheet shut. */
  setLayout(layout: Layout): void
  setDrawerOpen(open: boolean): void
  setSheetOpen(open: boolean): void
  toggleSidebar(): void
  togglePanel(): void
  /** Takes a project off the sidebar (or puts it back). */
  /** Takes a project off the sidebar or puts it back: `on` sets it (an explicit hide or show), else it flips. */
  toggleHidden(hostId: string, repo: string, on?: boolean): void
  openProjectSettings(project: { hostId: string; repo: string } | undefined): void
  openGroupGuidance(group: { hostId: string; name: string } | undefined): void
  /** Starts (or ends) editing a run's title in the sidebar. */
  renameRun(run: { hostId: string; runId: string } | undefined): void
  /** Opens the last tab closed in this session again. */
  reopenTab(): void
  /** Shows or hides the side panel; where there is less room it is a sheet over the content. */
  setPanel(open: boolean): void
  /** Opens (or, undefined, closes) the Send a message dialog to an agent. */
  openMessage(to: { hostId: string; agentId: string } | undefined): void
  openHandOver(run: { hostId: string; runId: string } | undefined): void
  /** Opens (or, undefined, closes) the Rewind dialog of an agent. */
  openRewind(of: { hostId: string; agentId: string } | undefined): void
  openPairing(open: boolean): void
  /** Shows or hides the grid of every live agent. */
  openWatch(open: boolean): void
  /** Shows what a toast names and takes the toast away. */
  openViewRequest(id: number): void
  clearFocusMessage(): void
  /** Mark a message for the chat's card of it to show. If no card claims it within 10 s (its messages did not load), it is forgotten. */
  focusOnMessage(focus: { hostId: string; id: string }): void
  /** The card for the focused message is showing: its own timer takes over from the 10 s fallback. */
  claimFocusMessage(): void
  /** Shows a toast: `error` stays longer. */
  notify(text: string, tone?: 'info' | 'error'): void
  /** Puts text on the clipboard and says so in a toast ("Copied the run id"), or that it could not (it fails when the window lost the focus). `what` names it. */
  copyText(text: string, what: string): Promise<void>
  /** Takes a notice away. */
  dismissNotice(id: number): void
  /** Takes a toast away. */
  dismissViewRequest(id: number): void
  /** Pins a project of a host (or unpins it): pinned projects come first in the New workspace dialog. */
  /** Pins a project or unpins it: `on` sets it (pinning twice keeps it pinned), else it flips. */
  togglePin(hostId: string, path: string, on?: boolean): void
}

export interface ViewRequestRow {
  id: number
  hostId: string
  request: ViewRequest
}

/** A toast of the app's own: what failed or finished, gone after a few seconds. */
export interface Notice {
  id: number
  text: string
  tone: 'info' | 'error'
}

let viewSeq = 0
let noticeSeq = 0
let draftSeq = 0

/**
 * An agent or the CLI asked the app to show a view. It never switches the user's view by itself: it is a toast they open or
 * dismiss. Only when the user turned `app.open_views` on does it switch at once, and even then never while they are typing (a
 * terminal, a text field): a switch there would send their keystrokes somewhere else.
 */
export function offerView(app: AppModel, hostId: string, v: ViewRequest, openViews: boolean): void {
  if (openViews && !typingNow()) return showView(app, hostId, v)
  app.store.setState((s) => ({
    viewRequests: [...s.viewRequests.filter((r) => !(r.hostId === hostId && r.request.view === v.view && r.request.target === v.target && r.request.key === v.key)), { id: ++viewSeq, hostId, request: v }].slice(-3),
  }))
}

/** Whether the user is typing now: a text field or a terminal has the focus, so a view switched under them would take their keystrokes. */
export function typingNow(): boolean {
  if (typeof document === 'undefined') return false
  const el = document.activeElement as HTMLElement | null
  return !!el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT' || el.isContentEditable)
}

/**
 * Shows what an `OpenView` request names: an agent's chat or terminal, its messages (in its chat, or a plan there), the agent a pull request
 * belongs to (with the side panel, where its pull requests are), the host's settings, or a run (its lead). Does nothing for an
 * agent or run the host doesn't have.
 */
export function showView(app: AppModel, hostId: string, v: ViewRequest): void {
  const host = app.store.getState().hosts.find((h) => h.info.id === hostId)
  if (!host) return
  const s = host.store.getState()
  switch (v.view) {
    case 'agent':
    case 'terminal':
      if (s.agents[v.target]) app.selectAgent(hostId, v.target, v.view === 'agent' ? 'chat' : 'terminal')
      // No agent by that id: a terminal view may name an account-login terminal the host already validated
      // (its label says login) — bringing the user to that pane is all it asks; starting one stays the device's.
      else if (v.view === 'terminal') app.store.setState({ loginView: { hostId, terminalId: v.target } })
      return
    case 'messages':
    case 'plan':
      if (!s.agents[v.target]) return
      if (v.view === 'plan' && v.messageId) {
        app.focusOnMessage({ hostId, id: v.messageId })
      }
      // Its messages are in its chat, where they were sent.
      app.selectAgent(hostId, v.target, 'chat')
      return
    case 'pr':
      if (!s.agents[v.agentId]) return
      app.selectAgent(hostId, v.agentId)
      app.setPanel(true)
      return
    case 'run': {
      const run = s.runs[v.target]
      const lead = run && leaderOf(run, s.agents)
      // The run's summary is the side panel of its lead's chat (a run with no agent yet has none: the project shows).
      if (lead) {
        app.selectAgent(hostId, lead.id)
        app.setPanel(true)
      } else if (run) app.selectHost(hostId)
      return
    }
    case 'settings':
      app.selectHost(hostId)
      // A named key filters to its row and marks it: the user lands on the setting, not a search box.
      app.openSettings(true, v.key || v.target, v.key || undefined)
  }
}

/** Goes to where something waits for the user: a message's card in its agent's chat, an agent's chat or terminal, or a pull request (its owner, with the side panel). */
export function jumpTo(app: AppModel, hostId: string, t: JumpTarget): void {
  if (t.kind === 'message') app.focusOnMessage({ hostId, id: t.messageId })
  app.selectAgent(hostId, t.agentId, t.kind === 'terminal' ? 'terminal' : t.kind === 'pr' ? undefined : 'chat')
  if (t.kind === 'pr') app.setPanel(true)
}

/** What went wrong opening the setup agent, in words the user can act on. */
export function setupMessage(e: unknown): string {
  const err = ConnectError.from(e)
  if (err.code === Code.Unimplemented) return "This host's daemon is older than the app and doesn't have the setup assistant yet: update it (run ./install.sh in the agent-mesh checkout), then try again."
  return err.rawMessage || err.message
}

/** The app's own state: which hosts, and what is selected. Everything else lives on a host. */
export function createAppModel(api: DesktopApi): AppModel {
  const store = createStore<AppState>(() => ({ loaded: false, hosts: [], tab: 'chat', settingsOpen: false, pairOpen: false, watchOpen: false, paletteOpen: false, findOpen: false, firstRun: false, sidebarCollapsed: false, layout: 'desktop', drawerOpen: false, sheetOpen: false, hidden: {}, closedTabs: [], panelOpen: true, drafts: {}, settingsQuery: '', pins: {}, viewRequests: [], notices: [], shells: {}, shellsError: {}, ...emptyWorkspace() }))
  const set = store.setState
  // What the tray shows: how many things wait on the user across the hosts, and what closing the window does
  // (the first host's `app.tray.close_to_tray`: the tray is the app's, not one host's).
  let waiting = -1
  const recount = () => {
    const n = store.getState().hosts.reduce((sum, h) => sum + waitingCount(h.store.getState().waiting, h.store.getState().permissions, h.store.getState().runs, h.store.getState().agents), 0)
    if (n !== waiting) {
      waiting = n
      api.shell.setWaiting(n)
    }
  }
  const configure = () => {
    const first = store.getState().hosts[0]
    api.shell.configure({ closeToTray: appPrefs(first?.store.getState().settings ?? {}).closeToTray })
  }
  const shellFrames: Record<string, number> = {} // per host: the shell frames seen, to notice one that came while ListShells was on its way
  const hooks: HostHooks = {
    spawned: (hostId, agent, mode) => set((s) => noteSpawned(s, { hostId, agentId: agent.id }, mode, Date.now())),
    view: (hostId, v, openViews) => offerView(model, hostId, v, openViews),
    shell: (hostId, c) => {
      shellFrames[hostId] = (shellFrames[hostId] ?? 0) + 1 // a listing on its way may predate it: loadShells asks again
      set((s) => applyShellChange(s, hostId, c))
    },
  }
  // The window's layout is kept for the next start (`layout.ts`): written a moment after it last changed.
  let saved = ''
  let saveTimer: ReturnType<typeof setTimeout> | undefined
  let focusFallback: ReturnType<typeof setTimeout> | undefined
  const save = () => {
    clearTimeout(saveTimer)
    saveTimer = setTimeout(() => {
      try {
        const text = JSON.stringify(layoutOf(store.getState()))
        if (text !== saved) {
          saved = text
          localStorage.setItem(LAYOUT_KEY, text)
        }
      } catch {
        // No storage: the layout isn't kept, and nothing else is affected.
      }
    }, 300)
  }
  let restored = false
  store.subscribe((s, prev) => {
    if (restored && (s.tabs !== prev.tabs || s.views !== prev.views || s.hostId !== prev.hostId || s.agentId !== prev.agentId || s.tab !== prev.tab || s.side !== prev.side || s.splitDir !== prev.splitDir || s.sidebarCollapsed !== prev.sidebarCollapsed || s.hidden !== prev.hidden || s.panelOpen !== prev.panelOpen || s.dockOpen !== prev.dockOpen || s.dismissed !== prev.dismissed || s.pins !== prev.pins)) save()
  })
  const unwatch = new Map<string, () => void>()
  const watch = (rt: HostRuntime) =>
    unwatch.set(
      rt.info.id,
      rt.store.subscribe((s, prev) => {
        // Its first snapshot says which agents it has: the tabs and panes of ones it lost since the last start go.
        if (s.synced && !prev.synced) {
          const patch = pruneHost(store.getState(), rt.info.id, s.agents)
          if (patch) set(patch)
          void model.loadShells(rt.info.id)
        }
        // An agent the host forgot (its run was deleted): the tabs and panes that showed it go.
        else if (s.synced && s.agents !== prev.agents && Object.keys(prev.agents).some((id) => !(id in s.agents))) {
          const patch = pruneHost(store.getState(), rt.info.id, s.agents)
          if (patch) set(patch)
        }
        if (s.waiting !== prev.waiting || s.permissions !== prev.permissions || s.agents !== prev.agents || s.runs !== prev.runs) recount()
        if (s.agents !== prev.agents) {
          // A dismissed tile that came back when its agent's state changed stays back.
          const held = store.getState().dismissed
          const kept = pruneDismissed(held, rt.info.id, s.agents)
          if (kept !== held) set({ dismissed: kept })
        }
        if (s.settings !== prev.settings && store.getState().hosts[0] === rt) configure()
      }),
    )
  /** A click that started the app (the web client opened from a pushed notification) waits for the host list. */
  let coldClick: { hostId: string; agentId: string; tab: AgentTab } | undefined
  function goTo(c: { hostId: string; agentId: string; tab: AgentTab }) {
    // A click on a notification of a host that has since been removed goes nowhere.
    if (store.getState().hosts.some((h) => h.info.id === c.hostId)) set((s) => ({ ...activate(s, c.hostId, c.agentId, c.tab), settingsOpen: false, pairOpen: false, watchOpen: false }))
  }
  api.shell.onNotificationClick((c) => {
    if (store.getState().loaded) goTo(c)
    else coldClick = c
  })
  /** Takes a host the main process saved and connects to it; `openSetup`: opens the setup chat. */
  async function adopt(info: HostInfo, openSetup = false) {
    const rt = connectHost(api, info, hooks)
    watch(rt)
    set((s) => ({ hosts: [...s.hosts, rt], hostId: info.id, agentId: undefined, firstRun: false }))
    recount()
    configure()
    // The first run's connection is a new install: the first thing the user sees is the assistant. A host added any
    // other way (by hand, or through the add dialog's "Look for a daemon") may have weeks of runs: starting an agent
    // there is the user's call (the empty pane offers it).
    if (openSetup) void model.openSetup(info.id)
  }
  let loading: Promise<void> | undefined
  async function loadHosts() {
    try {
      const infos = await api.hosts.list()
      const hosts = infos.map((i) => connectHost(api, i, hooks))
      hosts.forEach(watch)
      let layout: ReturnType<typeof parseLayout>
      try {
        layout = parseLayout(localStorage.getItem(LAYOUT_KEY))
      } catch {
        layout = undefined
      }
      const back = layout ? restoreOf(layout, new Set(hosts.map((h) => h.info.id))) : {}
      saved = layout ? JSON.stringify(layout) : ''
      set({ ...back, loaded: true, hosts, hostId: back.hostId ?? hosts[0]?.info.id, error: undefined, firstRun: hosts.length === 0 && !api.hosts.fixed })
      restored = true
      recount()
      configure()
    } catch (e) {
      set({ loaded: true, error: String(e) })
    }
    const click = coldClick
    coldClick = undefined
    if (click) goTo(click)
  }
  const model: AppModel = {
    store,
    api,
    // Once: a second call (React's strict mode runs effects twice) must not open every connection again.
    load: () => (loading ??= loadHosts()),
    async addHost(h) {
      await adopt(await api.hosts.add(h))
    },
    async connectLocal(id, setup = false) {
      await adopt(await api.local.connect(id), setup)
    },
    async openSetup(hostId, kind, tier) {
      const host = store.getState().hosts.find((h) => h.info.id === hostId)
      if (!host) return
      try {
        const { agent, run } = await startSetup(host.client, kind ?? '', tier ?? '')
        if (!agent) throw new Error('the host started no agent')
        // Put them in the host's state now, so the tab doesn't say "not on this host" until the event arrives.
        host.store.setState((st) => ({ agents: { ...st.agents, [agent.id]: agent }, runs: run ? { ...st.runs, [run.id]: run } : st.runs }))
        set((st) => ({ setupError: st.setupError?.hostId === hostId ? undefined : st.setupError }))
        set((st) => ({ ...activate(st, hostId, agent.id, 'chat'), hostId, settingsOpen: false, pairOpen: false, watchOpen: false }))
      } catch (e) {
        set({ setupError: { hostId, message: setupMessage(e) } })
      }
    },
    async removeHost(id) {
      await api.hosts.remove(id)
      const gone = store.getState().hosts.find((h) => h.info.id === id)
      gone?.connection.stop()
      gone?.stop()
      unwatch.get(id)?.()
      unwatch.delete(id)
      set((s) => {
        const hosts = s.hosts.filter((h) => h.info.id !== id)
        const { [id]: _pins, ...pins } = s.pins
        const { [id]: _hidden, ...hidden } = s.hidden
        const { [id]: _shells, ...shells } = s.shells
        const { [id]: _shellsError, ...shellsError } = s.shellsError
        return { ...forgetHost(s, id), shells, shellsError, pins, hidden, closedTabs: s.closedTabs.filter((t) => t.hostId !== id), viewRequests: s.viewRequests.filter((r) => r.hostId !== id), hosts, hostId: s.hostId === id ? hosts[0]?.info.id : s.hostId, agentId: s.hostId === id ? undefined : s.agentId }
      })
      recount()
      configure()
    },
    selectHost: (id) =>
      set((s) => ({ hostId: id, agentId: undefined, settingsOpen: false, pairOpen: false, watchOpen: false, views: s.hostId && s.agentId ? { ...s.views, [tabKey({ hostId: s.hostId, agentId: s.agentId })]: s.tab } : s.views })),
    selectAgent: (hostId, agentId, tab) =>
      set((s) => (agentId ? { ...activate(s, hostId, agentId, tab), settingsOpen: false, pairOpen: false, watchOpen: false } : { hostId, agentId: undefined, tab: tab ?? 'chat', settingsOpen: false, pairOpen: false, watchOpen: false })),
    openSettings: (open, query = '', key?: string) => set({ settingsOpen: open, pairOpen: false, watchOpen: false, settingsQuery: open ? query : '', settingsKey: open ? key : undefined }),
    openPalette: (open) => set({ paletteOpen: open }),
    openFind: (findOpen) => set({ findOpen }),
    setSidebarCollapsed: (sidebarCollapsed) => set(store.getState().layout === 'desktop' ? { sidebarCollapsed } : { drawerOpen: !sidebarCollapsed }),
    setLayout: (layout) => set((s) => (s.layout === layout ? s : { layout, drawerOpen: false, sheetOpen: false })),
    setDrawerOpen: (drawerOpen) => set({ drawerOpen }),
    setSheetOpen: (sheetOpen) => set({ sheetOpen }),
    toggleSidebar() {
      const s = store.getState()
      model.setSidebarCollapsed(s.layout === 'desktop' ? !s.sidebarCollapsed : s.drawerOpen)
    },
    togglePanel() {
      const s = store.getState()
      model.setPanel(!(s.layout === 'desktop' ? s.panelOpen : s.sheetOpen))
    },
    toggleHidden: (hostId, repo, on) =>
      set((s) => {
        const cur = s.hidden[hostId] ?? []
        const next = (on ?? !cur.includes(repo)) ? [...cur.filter((p) => p !== repo), repo] : cur.filter((p) => p !== repo)
        const { [hostId]: _old, ...rest } = s.hidden
        return { hidden: next.length > 0 ? { ...rest, [hostId]: next } : rest }
      }),
    openProjectSettings: (projectSettings) => set({ projectSettings }),
    openGroupGuidance: (groupGuidance) => set({ groupGuidance }),
    renameRun: (renaming) => set({ renaming }),
    reopenTab: () => {
      const s = store.getState()
      const last = s.closedTabs.at(-1)
      if (!last) return
      set({ closedTabs: s.closedTabs.slice(0, -1) })
      const h = s.hosts.find((x) => x.info.id === last.hostId)
      const shellBack = isShellTab(last.agentId) && s.shells[last.hostId]?.some((x) => shellTabId(x.id) === last.agentId && !x.exited)
      if (shellBack || h?.store.getState().agents[last.agentId]) model.selectAgent(last.hostId, last.agentId)
      else model.reopenTab()
    },
    setPanel: (open) => set(store.getState().layout === 'desktop' ? { panelOpen: open } : { sheetOpen: open }),
    openMessage: (messageTo) => set({ messageTo }),
    openHandOver: (handOver) => set({ handOver }),
    openRewind: (rewindFor) => set({ rewindFor }),
    openSuperProject: (hostId, repo) => set({ superFor: { hostId, repo } }),
    closeSuperProject: () => set({ superFor: undefined }),
    removeSuperProject: async (hostId, name) => {
      const h = store.getState().hosts.find((x) => x.info.id === hostId)
      if (!h) return
      const groups = groupsOf(jsonOf(h.store.getState().settings['projects.groups']))
      const { [name]: _gone, ...rest } = groups
      await setSetting(h.client, 'projects.groups', rest as JsonValue)
    },
    openPairing: (open) => set({ pairOpen: open, settingsOpen: false, watchOpen: false }),
    openWatch: (open) => set({ watchOpen: open, settingsOpen: false, pairOpen: false }),
    setTab: (tab) => set({ tab }),
    loadShells: async (hostId) => {
      const h = store.getState().hosts.find((x) => x.info.id === hostId)
      if (!h) return
      try {
        // A frame that came while the list was on its way may be missing from it (the host read its shells before the change, or the
        // frame found no list to join yet): ask again, a few times at most.
        let seen = shellFrames[hostId] ?? 0
        let res = await listShells(h.client)
        for (let tries = 0; tries < 3 && (shellFrames[hostId] ?? 0) !== seen; tries++) {
          seen = shellFrames[hostId] ?? 0
          res = await listShells(h.client)
        }
        set((s) => {
          const shells = { ...s.shells, [hostId]: res.shells }
          const { [hostId]: _was, ...shellsError } = s.shellsError
          // A restored shell tab whose shell the host no longer has goes, as an agent's does.
          const patch = pruneHost({ ...s, shells }, hostId, h.store.getState().agents)
          return { shells, shellsError, ...patch }
        })
      } catch (e) {
        // Not listed now (a host without the call, a failed request): the tabs stay as they were, and say why.
        set((s) => ({ shellsError: { ...s.shellsError, [hostId]: e instanceof ConnectError ? e.rawMessage : String(e) } }))
      }
    },
    newShell: async (hostId, repo, group) => {
      const h = store.getState().hosts.find((x) => x.info.id === hostId)
      if (!h) return
      const res = await openShell(h.client, repo, group)
      const shell = res.shell
      if (!shell) return
      set((s) => ({ shells: { ...s.shells, [hostId]: [...(s.shells[hostId] ?? []).filter((x) => x.id !== shell.id), shell] } }))
      model.selectAgent(hostId, shellTabId(shell.id))
    },
    openDraft: (hostId, at) => {
      const id = draftTabId(++draftSeq)
      const draft: Draft = { id, hostId, role: at.role, kind: at.kind ?? '', repo: at.repo ?? '', group: at.group ?? '', runId: at.runId ?? '' }
      set((s) => ({ drafts: { ...s.drafts, [id]: draft } }))
      model.selectAgent(hostId, id, 'chat')
    },
    sendDraft: async (draftId, send) => {
      const d = store.getState().drafts[draftId]
      const h = d && store.getState().hosts.find((x) => x.info.id === d.hostId)
      if (!d || !h) throw new Error('That chat is gone')
      const text = send.text.trim()
      if (!text) return
      const kind = send.kind || d.kind
      const plain = d.role === 'agent'
      // A worker joins its run; a lead or a plain agent makes one, titled by the host from the first message once it has read it.
      const run = d.role === 'worker' ? undefined : await startRun(h.client, titleOf(text), undefined, true)
      const runId = d.role === 'worker' ? d.runId : run?.run?.id
      if (!runId) throw new Error('the host started no run')
      let started = false
      try {
        const role = plain ? AgentRole.ROOT : d.role === 'lead' ? AgentRole.ROOT : AgentRole.WORKER
        // A paired host resolves a bare name in its own `repos.dir`; our absolute path is this host's.
        const remote = d.role === 'worker' ? send.host : undefined
        // A worker with no model named starts on the tier the host's automatic pick uses there (it has no default model).
        const tier = d.role === 'worker' && !send.model ? ((await listModelChoices(h.client, { role: 'worker', repo: d.repo || undefined })).clis.find((c) => c.kind === kind)?.default?.tier ?? '') : ''
        const res = await spawnAgent(h.client, {
          runId,
          repo: remote && d.repo ? repoName(d.repo) : d.repo,
          group: d.group || undefined,
          slug: plain ? kind : d.role === 'lead' ? 'lead' : slugOf(text, 'worker'),
          role,
          kind,
          tier,
          model: send.model ?? '',
          effort: send.effort ?? '',
          account: send.account ?? '',
          task: plain ? '' : text,
          plain,
          base: send.base,
          launch: send.launch,
          host: remote,
        })
        if (!res.agent) throw new Error('the host started no agent')
        // A chat in the setup project is the setup agent, which has a run of its own: the one made for this click is empty.
        if (run?.run && res.agent.runId && res.agent.runId !== run.run.id) await stopRun(h.client, run.run.id).catch(() => {})
        started = true
        let made = res.agent
        if (send.language) {
          const l = send.language
          made = await setLanguage(h.client, { agent: res.agent.id }, l).then((r) => r.agent ?? { ...res.agent!, language: l }, () => res.agent!)
        }
        // Put them in the host's state now, so the tab doesn't say "not on this host" until the event arrives.
        const agent = made
        h.store.setState((st) => ({ agents: { ...st.agents, [agent.id]: agent }, runs: run?.run ? { ...st.runs, [run.run.id]: run.run } : st.runs }))
        model.selectAgent(d.hostId, res.agent.id, 'chat')
        model.closeTab({ hostId: d.hostId, agentId: draftId }, true)
        // A plain agent has no task: its first message is a prompt, which the host queues until the CLI is up. The agent is
        // running by now, so a refusal is told, not undone (stopping its run would kill it, and a retry would start a second).
        if (plain) await promptAgent(h.client, res.agent.id, text).catch((e: unknown) => model.notify(`The agent started, but its first message was not sent: ${refusal(e)}`, 'error'))
      } catch (e) {
        if (started) throw e
        // A run with no agent is nothing to keep: a refused spawn (a cap, a missing terminal host) must not leave one behind per try.
        if (run?.run) await stopRun(h.client, run.run.id).catch(() => {})
        throw e
      }
    },
    notify: (text, tone = 'info') => {
      const id = ++noticeSeq
      set((s) => ({ notices: [...s.notices, { id, text, tone }].slice(-4) }))
      // A failure with a long reason (a recording's, the host's own words) stays long enough to be read.
      setTimeout(() => model.dismissNotice(id), tone === 'error' ? Math.min(30_000, 8000 + text.length * 40) : 4000)
    },
    copyText: async (text, what) => {
      try {
        await navigator.clipboard.writeText(text)
        model.notify(`Copied ${what}`)
      } catch {
        model.notify(`Couldn't copy ${what}`, 'error')
      }
    },
    dismissNotice: (id) => set((s) => ({ notices: s.notices.some((n) => n.id === id) ? s.notices.filter((n) => n.id !== id) : s.notices })),
    endShell: async (hostId, shellId) => {
      const h = store.getState().hosts.find((x) => x.info.id === hostId)
      if (!h) return
      try {
        await callCloseShell(h.client, shellId)
      } catch (e) {
        // A shell that ended on its own is already forgotten by the host: ending it is done.
        if (!(e instanceof ConnectError && e.code === Code.NotFound)) throw e
      }
      set((s) => ({ shells: { ...s.shells, [hostId]: (s.shells[hostId] ?? []).filter((x) => x.id !== shellId) } }))
      model.closeTab({ hostId, agentId: shellTabId(shellId) }, true)
    },
    closeShellTab: (ref, keep) => {
      set({ closingShell: undefined })
      if (keep) model.closeTab(ref, true)
    },
    closeTab: (ref, force) => {
      // A shell tab asks first: end the shell, or keep it running (the + menu opens it again).
      if (!force && isShellTab(ref.agentId) && store.getState().tabs.some((t) => tabKey(t) === tabKey(ref))) {
        set({ closingShell: ref })
        return
      }
      set((s) => {
        const draft = isDraftTab(ref.agentId)
        const { [ref.agentId]: _draft, ...drafts } = s.drafts
        // A draft closed is gone (there is nothing on a host to open again); any other tab can be reopened.
        const closed = !draft && s.tabs.some((t) => tabKey(t) === tabKey(ref)) ? [...s.closedTabs.filter((t) => tabKey(t) !== tabKey(ref)), ref].slice(-20) : s.closedTabs
        return { ...closeTab(s, ref, projectOfTab(s)), closedTabs: closed, drafts: draft ? drafts : s.drafts }
      })
    },
    moveTab: (ref, to) =>
      set((s) => {
        const from = s.tabs.findIndex((t) => tabKey(t) === tabKey(ref))
        const at = s.tabs.findIndex((t) => tabKey(t) === tabKey(to))
        if (from < 0 || at < 0 || from === at) return {}
        const tabs = [...s.tabs]
        const [moved] = tabs.splice(from, 1)
        tabs.splice(at, 0, moved!)
        return { tabs, dragTab: undefined }
      }),
    cycleTab: (by) => {
      const next = cycleTab(store.getState(), by, shownTabs(store.getState()))
      if (next) set((s) => ({ ...activate(s, next.hostId, next.agentId), settingsOpen: false, pairOpen: false, watchOpen: false }))
    },
    setDock: (open) => set(open ? { dockOpen: true, dockBadge: 0 } : { dockOpen: false }),
    pinSplit: (hostId, agentId) => set((s) => pinSplit(s, { hostId, agentId })),
    unsplit: (ref) => set((s) => unsplit(s, ref)),
    setDragTab: (dragTab) => set({ dragTab }),
    splitAtEdge: (ref, edge) => set((s) => ({ ...splitAtEdge(s, ref, edge), dragTab: undefined })),
    setPaneTab: (ref, tab) => set((s) => setPaneTab(s, ref, tab)),
    focusPane: (ref) => set((s) => focusPane(s, ref)),
    setSplitDir: (splitDir) => set({ splitDir }),
    openViewRequest: (id) => {
      const r = store.getState().viewRequests.find((x) => x.id === id)
      set((s) => ({ viewRequests: s.viewRequests.filter((x) => x.id !== id) }))
      if (r) showView(model, r.hostId, r.request)
    },
    clearFocusMessage: () => {
      clearTimeout(focusFallback)
      set({ focusMessage: undefined })
    },
    focusOnMessage: (focus) => {
      clearTimeout(focusFallback)
      set({ focusMessage: focus })
      focusFallback = setTimeout(() => {
        if (store.getState().focusMessage === focus) set({ focusMessage: undefined })
      }, 10_000)
    },
    claimFocusMessage: () => clearTimeout(focusFallback),
    dismissViewRequest: (id) => set((s) => ({ viewRequests: s.viewRequests.filter((x) => x.id !== id) })),
    togglePin: (hostId, path, on) =>
      set((s) => {
        const cur = s.pins[hostId] ?? []
        const next = (on ?? !cur.includes(path)) ? (cur.includes(path) ? cur : [...cur, path]) : cur.filter((p) => p !== path)
        const { [hostId]: _old, ...rest } = s.pins
        return { pins: next.length > 0 ? { ...rest, [hostId]: next } : rest }
      }),
    dismissTile: (hostId, agentId) => {
      const state = store.getState().hosts.find((h) => h.info.id === hostId)?.store.getState().agents[agentId]?.state
      if (state !== undefined) set((s) => ({ dismissed: { ...s.dismissed, [tabKey({ hostId, agentId })]: state } }))
    },
  }
  return model
}

/** A tab's project (`sidebar.ts` `agentProject`), from the hosts' agents now. */
function projectOfTab(s: AppState): (t: TabRef) => string | undefined {
  const agentsOf = (hostId: string) => s.hosts.find((h) => h.info.id === hostId)?.store.getState().agents
  return (t) => {
    const draft = s.drafts[t.agentId]
    if (draft) return draftProject(draft)
    if (!isShellTab(t.agentId)) return agentProject(t.hostId, agentsOf(t.hostId), t.agentId)
    const shell = s.shells[t.hostId]?.find((x) => x.id === shellIdOf(t.agentId))
    return shell ? shellProject(t.hostId, shell) : undefined
  }
}

/** The tabs the tab bar shows now: the open agent's project's (`workspace.ts` `projectTabs`). */
export function shownTabs(s: AppState): TabRef[] {
  return projectTabs(s.tabs, projectOfTab(s), s.hostId && s.agentId ? { hostId: s.hostId, agentId: s.agentId } : undefined)
}
