import type { UserNotice } from '@/gen/agentmesh/v1/types_pb'
import { headline } from './rail/bell'
import { show as showCard } from './rail/cards'
import { alwaysNotifies, pushActive } from './web/push'
import { Code, ConnectError } from '@connectrpc/connect'
import { createStore, type StoreApi } from 'zustand/vanilla'
import type { PlatformApi, HostInfo, NewHost, SocketEvent, SocketHandle } from '../shared/api'
import { waitingCount } from './derive'
import { createMeshClient, type MeshClient } from './actions'
import { HostConnection } from './connection'
import { messageLoader } from './messages'
import { closedRunsReader } from './closed'
import { hostRefresher } from './refresh'
import { noticeFor } from './notify'
import { appPrefs } from './prefs'
import { listAccounts, listProfiles, listSettings, listShells } from './actions'
import { applyFrame, createHostStore, setAccounts, setProfiles, setSettings, storeSink, type HostStore } from './store'
import type { Frame } from './connection'
import { hostTransport } from './transport'
import { go } from './rail/router'
import { LAYOUT_KEY, readKept } from './layout'
import { leaderOf } from './leads'
import type { Shell, ShellChange, ViewRequest } from './gen/agentmesh/v1/mesh_pb'
import type { RewindWhat } from '@/gen/agentmesh/v1/chat_pb'
import { t, tr } from '@/lang'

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
  /** Reads the agents of the older closed runs too (`closed.ts`). */
  readOlderRuns(): void
  /** A terminal's stream, by the path `OpenTerminal` gave. */
  openSocket(path: string, onEvent: (e: SocketEvent) => void): SocketHandle
}

/** What a host tells the app about, beyond its own state. */
export interface HostHooks {
  /** An agent or the CLI asked the app to show a view (`OpenView`), on a host whose `app.open_views` is `openViews`. */
  view(hostId: string, request: ViewRequest, openViews: boolean): void
  /** A project shell opened or ended on the host (`ShellChange`): its page follows without listing again. */
  shell(hostId: string, change: ShellChange): void
  /** The host told the user of something: true when the page shows it itself. */
  told(hostId: string, notice: UserNotice, seq: bigint, sound: boolean): boolean
}

export function connectHost(api: Pick<PlatformApi, 'request' | 'openSocket' | 'shell'>, info: HostInfo, hooks?: HostHooks): HostRuntime {
  const store = createHostStore()
  const client = createMeshClient(hostTransport(api, info.id, () => store.getState().clockSkewMs))
  const sink = storeSink(store)
  const loader = messageLoader(client, store, sink.log)
  const refresher = hostRefresher(client, store, sink.log)
  const closedRuns = closedRunsReader(client, store, sink.log)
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
      if (f.case === 'event' && f.value.payload.case === 'readMarked' && f.value.payload.value.seen.length > 0) {
        // Seen on another device: its system notification leaves this one. The rows stay.
        const seen = new Set(f.value.payload.value.seen)
        const agents = new Set([...(before.activity ?? []), ...(before.unread ?? [])].filter((i) => seen.has(i.seq)).map((i) => i.notice.agentId))
        if (agents.size > 0) api.shell.retract((agent) => agents.has(agent))
      }
      if (f.case === 'event') {
        // The host marks the notices that notify (its `app.notify.*` settings); this only shows them.
        const n = noticeFor(f.value, Date.now(), before.clockSkewMs)
        const raw = f.value.payload.case === 'userNotice' ? f.value.payload.value : undefined
        // A phone's browser stays quiet while someone is at a computer: the host's push tells them once they leave.
        const waits = before.elsewhere && window.matchMedia?.('(pointer: coarse)').matches // lang:ok: a media query
        if (n && raw && !hooks?.told(info.id, raw, f.value.seq, appPrefs(before.settings).notifySound) && !waits) {
          api.shell.notify({ tag: `${info.id}:${n.tag}`, title: tr(n.title), body: tr(n.body), sound: appPrefs(before.settings).notifySound, hostId: info.id, agentId: n.agentId, tab: n.tab })
        }
      }
      if (f.case === 'snapshot') {
        // The closed runs held are topped up too: one may have said more before it closed.
        void loader.resync(Object.values(store.getState().runs))
        closedRuns.load()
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
      closedRuns.stop()
    },
    loadMessages: (runId, retry) => void (retry ? loader.retry(runId) : loader.ensure(runId)),
    readOlderRuns: closedRuns.older,
    reloadAccounts: () =>
      listAccounts(client)
        .then((r) => {
          store.setState(setAccounts(r.accounts))
        })
        .catch((e: unknown) => sink.log(`couldn't load the accounts: ${e instanceof Error ? e.message : String(e)}`)),
    openSocket: (path, onEvent) => api.openSocket(info.id, path, onEvent),
  }
}

export interface AppState {
  loaded: boolean
  error?: string
  hosts: HostRuntime[]
  /** The agent the address is on (or what to move it to: the two follow each other), with the host it belongs to. */
  hostId?: string
  agentId?: string
  /** Which view of that agent is showing. */
  tab: AgentTab
  /** Projects the user took off the rail, by host id (device-local; one comes back while something in it waits on the user). */
  hidden: Record<string, string[]>
  /** Projects pinned on this device before pins were the host's (`projects.shown`), by host id: still honoured. */
  pins: Record<string, string[]>
  /** The dialog that picks another lead for this run. */
  handOver?: { hostId: string; runId: string }
  /** Going back, open in this agent's chat: the message it is on ('' is the user's last) and what goes. From the keyboard nothing fades. */
  goBack?: { hostId: string; agentId: string; entry: string; what: RewindWhat; keyboard: boolean }
  /** An account-login terminal an agent brought the user to (`OpenView --view terminal` naming it): shown in its own dialog, already started on the host. */
  loginView?: { hostId: string; terminalId: string }
  /** A queued prompt taken back to edit, for its agent's composer to take (and clear). */
  composerFill?: { agentId: string; text: string; /** Images to put back in its strip (a rewound prompt's), by host path. */ images?: string[] }
  /** Views an agent or the CLI asked the app to show, waiting for the user to open or dismiss them (the toasts). */
  viewRequests: ViewRequestRow[]
  /** What the app says about something that failed or finished (a toast, gone after a few seconds). Not kept. */
  notices: Notice[]
  /** A message an `OpenView` plan names: its card scrolls into view and is marked for a moment. */
  focusMessage?: { hostId: string; id: string }
  /** The project shells of each host, once listed. */
  shells: Record<string, Shell[]>
  /** Why a host's shells could not be read. */
  shellsError: Record<string, string>
}

/** An agent's views: its chat, and its own CLI. */
export type AgentTab = 'chat' | 'terminal'

export interface AppModel {
  store: StoreApi<AppState>
  api: PlatformApi
  load(): Promise<void>
  addHost(h: NewHost): Promise<void>
  removeHost(id: string): Promise<void>
  /** Moves to an agent's chat or terminal; no agent leaves the one that was open. */
  selectAgent(hostId: string, agentId: string | undefined, tab?: AgentTab): void
  /** Reads a host's project shells (on connect, and when the Project shell page opens). */
  loadShells(hostId: string): Promise<void>
  openHandOver(run: { hostId: string; runId: string } | undefined): void
  /** Opens, changes or (undefined) closes going back. */
  setGoBack(goBack: AppState['goBack']): void
  /** Takes a project off the rail or puts it back: `on` sets it (an explicit hide or show), else it flips. */
  toggleHidden(hostId: string, repo: string, on?: boolean): void
  /** Forgets this device's own pins of these projects. */
  unpin(hostId: string, repos: string[]): void
  /** Shows what a toast names and takes the toast away. */
  openViewRequest(id: number): void
  /** Mark a message for the chat's card of it to show; forgotten after 10 s. */
  focusOnMessage(focus: { hostId: string; id: string }): void
  /** Shows a toast: `error` stays longer. */
  notify(text: string, tone?: 'info' | 'error'): void
  /** Puts text on the clipboard and says so in a toast ("Copied the run id"), or that it could not (it fails when the window lost the focus). `what` names it. */
  copyText(text: string, what: string): Promise<void>
  /** Takes a notice away. */
  dismissNotice(id: number): void
  /** Takes a toast away. */
  dismissViewRequest(id: number): void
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
 * belongs to (with its overview, where its pull requests are), the host's settings, or a run (its lead). Does nothing for an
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
      go({ at: 'agent', host: hostId, agent: v.agentId, view: 'overview' })
      return
    case 'run': {
      const run = s.runs[v.target]
      const lead = run && leaderOf(run, s.agents)
      // The run's summary is the overview beside its lead's chat (a run with no agent yet has none).
      if (lead) {
        app.selectAgent(hostId, lead.id)
        go({ at: 'agent', host: hostId, agent: lead.id, view: 'overview' })
      }
      return
    }
    case 'pair':
      go({ at: 'page', page: 'hosts', sub: hostId })
      return
    case 'settings':
      // A named key filters to its row and marks it: the user lands on the setting, not a search box.
      go({ at: 'page', page: 'settings', sub: v.key || undefined })
  }
}

/** The app's own state: which hosts, and what is selected. Everything else lives on a host. */
export function createAppModel(api: PlatformApi): AppModel {
  const store = createStore<AppState>(() => ({ loaded: false, hosts: [], tab: 'chat', ...readKept(), viewRequests: [], notices: [], shells: {}, shellsError: {} }))
  const set = store.setState
  // What the page's title and badge show: how many things wait on the user across the hosts.
  let waiting = -1
  const recount = () => {
    const n = store.getState().hosts.reduce((sum, h) => sum + waitingCount(h.store.getState().waiting, h.store.getState().permissions, h.store.getState().runs, h.store.getState().agents), 0)
    if (n !== waiting) {
      waiting = n
      api.shell.setWaiting(n)
    }
  }
  const shellFrames: Record<string, number> = {} // per host: the shell frames seen, to notice one that came while ListShells was on its way
  const hooks: HostHooks = {
    view: (hostId, v, openViews) => offerView(model, hostId, v, openViews),
    told: (hostId, n, seq, sound) => {
      const host = store.getState().hosts.find((h) => h.info.id === hostId)
      if (!host) return false
      // Where the push service shows every push (Safari), the page shows nothing of its own: never two.
      if (pushActive(api.browserSignIn ? hostId : '') && alwaysNotifies()) return false
      const s = host.store.getState()
      const notice = { agent: n.agentId, kind: n.kind, tag: n.tag || n.agentId, title: n.title, body: n.body, elsewhere: n.tab !== 'terminal' && n.tab !== 'chat', seq, kept: n.kept, sound }
      return showCard(host, notice, headline(s, n.agentId, n.kind, n.title, n.body))
    },
    shell: (hostId, c) => {
      shellFrames[hostId] = (shellFrames[hostId] ?? 0) + 1 // a listing on its way may predate it: loadShells asks again
      set((s) => {
        // A host whose list was not loaded yet is left to that load, which reads the host's own list.
        const list = s.shells[hostId]
        const shell = c.shell
        if (!shell || !list) return {}
        const rest = list.filter((x) => x.id !== shell.id)
        return { shells: { ...s.shells, [hostId]: c.closed ? rest : [...rest, shell] } }
      })
    },
  }
  let focusFallback: ReturnType<typeof setTimeout> | undefined
  store.subscribe((s, prev) => {
    if (s.hidden === prev.hidden && s.pins === prev.pins) return
    try {
      localStorage.setItem(LAYOUT_KEY, JSON.stringify({ v: 1, hidden: s.hidden, pins: s.pins }))
    } catch {
      // No storage: it isn't kept, and nothing else is affected.
    }
  })
  const unwatch = new Map<string, () => void>()
  const watch = (rt: HostRuntime) =>
    unwatch.set(
      rt.info.id,
      rt.store.subscribe((s, prev) => {
        if (s.synced && !prev.synced) void model.loadShells(rt.info.id)
        if (s.waiting !== prev.waiting || s.permissions !== prev.permissions || s.agents !== prev.agents || s.runs !== prev.runs) recount()
      }),
    )
  /** A click that started the app (the web client opened from a pushed notification) waits for the host list. */
  let coldClick: { hostId: string; agentId: string; tab: AgentTab } | undefined
  function goTo(c: { hostId: string; agentId: string; tab: AgentTab }) {
    // A click on a notification of a host that has since been removed goes nowhere.
    const host = store.getState().hosts.find((h) => h.info.id === c.hostId)
    // A question the host holds has its card in the chat: that is where it is answered.
    const held = host?.store.getState().permissions.some((p) => p.forUser && p.agentId === c.agentId)
    if (host) model.selectAgent(c.hostId, c.agentId, held ? 'chat' : c.tab)
  }
  api.shell.onNotificationClick((c) => {
    if (store.getState().loaded) goTo(c)
    else coldClick = c
  })
  let loading: Promise<void> | undefined
  async function loadHosts() {
    try {
      const hosts = (await api.hosts.list()).map((i) => connectHost(api, i, hooks))
      hosts.forEach(watch)
      set({ loaded: true, hosts, hostId: hosts[0]?.info.id, error: undefined })
      recount()
    } catch (e) {
      set({ loaded: true, error: String(e) })
    }
    const click = coldClick
    coldClick = undefined
    if (click) goTo(click)
  }
  /** A host's list in a map by host id, the entry gone when the list is empty. */
  const listed = (map: Record<string, string[]>, hostId: string, list: string[]) => {
    const { [hostId]: _old, ...rest } = map
    return list.length > 0 ? { ...rest, [hostId]: list } : rest
  }
  const model: AppModel = {
    store,
    api,
    // Once: a second call (React's strict mode runs effects twice) must not open every connection again.
    load: () => (loading ??= loadHosts()),
    async addHost(h) {
      const info = await api.hosts.add(h)
      const rt = connectHost(api, info, hooks)
      watch(rt)
      set((s) => ({ hosts: [...s.hosts, rt], hostId: info.id, agentId: undefined }))
      recount()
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
        const { [id]: _shells, ...shells } = s.shells
        const { [id]: _shellsError, ...shellsError } = s.shellsError
        return { hosts, shells, shellsError, pins: listed(s.pins, id, []), hidden: listed(s.hidden, id, []), viewRequests: s.viewRequests.filter((r) => r.hostId !== id), hostId: s.hostId === id ? hosts[0]?.info.id : s.hostId, agentId: s.hostId === id ? undefined : s.agentId }
      })
      recount()
    },
    selectAgent: (hostId, agentId, tab = 'chat') => set({ hostId, agentId, tab }),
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
          const { [hostId]: _was, ...shellsError } = s.shellsError
          return { shells: { ...s.shells, [hostId]: res.shells }, shellsError }
        })
      } catch (e) {
        // Not listed now (a host without the call, a failed request): the page says why.
        set((s) => ({ shellsError: { ...s.shellsError, [hostId]: e instanceof ConnectError ? e.rawMessage : String(e) } }))
      }
    },
    openHandOver: (handOver) => set({ handOver }),
    setGoBack: (goBack) => set({ goBack }),
    toggleHidden: (hostId, repo, on) =>
      set((s) => {
        const cur = s.hidden[hostId] ?? []
        const rest = cur.filter((p) => p !== repo)
        return { hidden: listed(s.hidden, hostId, (on ?? !cur.includes(repo)) ? [...rest, repo] : rest) }
      }),
    unpin: (hostId, repos) =>
      set((s) => (s.pins[hostId]?.some((p) => repos.includes(p)) ? { pins: listed(s.pins, hostId, s.pins[hostId].filter((p) => !repos.includes(p))) } : s)),
    openViewRequest: (id) => {
      const r = store.getState().viewRequests.find((x) => x.id === id)
      set((s) => ({ viewRequests: s.viewRequests.filter((x) => x.id !== id) }))
      if (r) showView(model, r.hostId, r.request)
    },
    focusOnMessage: (focus) => {
      clearTimeout(focusFallback)
      set({ focusMessage: focus })
      focusFallback = setTimeout(() => set({ focusMessage: undefined }), 10_000)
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
        model.notify(t('Copied {what}', { what }))
      } catch {
        model.notify(t("Couldn't copy {what}", { what }), 'error')
      }
    },
    dismissNotice: (id) => set((s) => ({ notices: s.notices.some((n) => n.id === id) ? s.notices.filter((n) => n.id !== id) : s.notices })),
    dismissViewRequest: (id) => set((s) => ({ viewRequests: s.viewRequests.filter((x) => x.id !== id) })),
  }
  return model
}
