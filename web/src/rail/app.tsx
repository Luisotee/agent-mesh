import { AnimatePresence, LazyMotion, MotionConfig, domAnimation, m, useReducedMotion } from 'motion/react'
import { Fragment, Suspense, lazy, useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { HandOverDialog } from '@/components/hand-over'
import { Notices } from '@/components/notices'
import { UpdateBanner } from '@/components/update-banner'
import { LoginTerminalDialog, ViewToasts } from '@/components/view-toasts'
import { Skeleton } from '@/components/ui/skeleton'
import { TooltipProvider } from '@/components/ui/tooltip'
import { AppContext, useApp, useAppState, useHostState } from '@/context'
import { useKeyboardInset } from '@/keyboard'
import { cn } from '@/lib/utils'
import { createAppModel, type HostRuntime } from '@/model'
import { appPrefs } from '@/prefs'
import { useViewportLayout } from '@/viewport'
import { useReloadOnNewDaemon } from '@/web/version'
import { syncPush } from '@/web/push'
import { startPresence } from '@/web/presence'
import type { PlatformApi, OpenedLink } from '../../shared/api'
import { Asked } from './ask'
import { Picking } from './shell/picking'
import { ChatBody, ChatHead, NextWaiting, PhoneHead, type Open } from './chat/chat'
import type { Project } from './lists'
import { useReading } from './chat/reading'
import { useNextWaiting } from './chat/chat'
import { bellOf } from './bell'
import { Cards } from './shell/cards'
import { History } from './history'
import { useKeys } from './keys'
import { AddAgent, NewLead } from './new/page'
import { Starts } from './new/starts'
import { OperatorPane, OperatorStart } from './operator'
import { PanelBody, Strip, usePanel } from './right/side'
import { panelWidth, showRight } from './right/state'
import { Palette, operatorRoute } from './shell/palette'
import { toneStyle } from './look'
import { ArrowLeft } from 'lucide-react'
import { Action, Empty, IconButton } from './parts/bits'
import { LeadLights } from './parts/lead-lights'
import { cameFrom, go, href, newRoute, projectRoute, routeNow, startedByClick, up, useRoute, type Route } from './router'
import { AllLeads, AllProjects } from './shell/all'
import { LeadsList, NewLeadButton, PhoneTabs } from './shell/phone'
import { HostedSignIn, ServedSignIn } from './sign-in'
import { PageAt } from './pages'
import { SetupDialog } from './setup'
import { Forms } from './pages/form'
import { Rail, everyProject, hasOperator, operatorHost } from './shell/rail'
import { PhoneTop, TitleBar } from './shell/title-bar'
import { ProjectPane, latest } from './shell/tree'
import { lookByName, wear, RAIL } from './theme'
import { useLists, useOlderRuns, usePlace, type HostLists } from './use'
import { t } from '@/lang'

const TerminalView = lazy(() => import('@/components/terminal-view').then((t) => ({ default: t.TerminalView })))

export function RailApp({ api }: { api: PlatformApi }) {
  const model = useMemo(() => createAppModel(api), [api])
  // A sign-in link the page was opened with: it goes into the form, never straight to the host.
  const [opened, setOpened] = useState<OpenedLink>()
  useEffect(() => {
    void model.load()
    // Handed over once: a result is kept even if this effect ran again.
    const link = api.takeLink()
    if (link) setOpened(link)
  }, [api, model])
  return (
    <AppContext.Provider value={model}>
      <MotionConfig reducedMotion="user">
        <LazyMotion features={domAnimation} strict>
          <TooltipProvider delay={400}>
            <Shell opened={opened} onOpenedDone={() => setOpened(undefined)} />
            <Asked />
            <Forms />
            <Picking />
            <Notices />
          </TooltipProvider>
        </LazyMotion>
      </MotionConfig>
    </AppContext.Provider>
  )
}

function Shell({ opened, onOpenedDone }: { opened?: OpenedLink; onOpenedDone: () => void }) {
  const app = useApp()
  const { loaded, error, hosts } = useAppState((s) => s)
  useKeyboardInset()
  const layout = useViewportLayout()
  if (!loaded) return <Loading />
  if (error) return <div role="alert" className="grid h-dvh place-items-center p-6 text-destructive">{error}</div>
  if (hosts.length === 0 || opened) return <SignIn opened={opened} onDone={onOpenedDone} back={hosts.length > 0} />
  const served = !app.api.browserSignIn
  return (
    <>
      <ThemeOf host={hosts[0]!} />
      {served && <Reload host={hosts[0]!} />}
      {hosts.map((h) => <Push key={h.info.id} host={h} />)}
      <Presence />
      {hosts.map((h) => <Fragment key={h.info.id}><Starts host={h} /><History host={h} /></Fragment>)}
      <Sync />
      <Frame layout={layout} />
      <ViewToasts />
      <LoginTerminalDialog />
      <SetupDialog />
      <HandOverDialog />
    </>
  )
}

/** The page's outline while the saved computers are read. */
const Loading = () => (
  <div role="status" aria-label={t("Loading")} className="flex h-dvh gap-4 p-5">
    <div className="flex w-20 flex-col items-center gap-5 pt-12 max-md:hidden">{[0, 1, 2, 3].map((i) => <Skeleton key={i} className="size-13 rounded-2xl" />)}</div>
    <div className="flex flex-1 flex-col gap-4 pt-12">{[0, 1, 2, 3, 4].map((i) => <Skeleton key={i} className="h-14 rounded-2xl" />)}</div>
  </div>
)

function SignIn({ opened, onDone, back }: { opened?: OpenedLink; onDone: () => void; /** A computer is signed in already: the link can be left. */ back: boolean }) {
  const app = useApp()
  return (
    <div className="grid h-dvh place-items-center overflow-y-auto p-5 pt-[max(1.25rem,env(safe-area-inset-top))] pb-[max(1.25rem,env(safe-area-inset-bottom),var(--keyboard-inset,0px))]">
      <main className="flex w-full max-w-[30rem] flex-col gap-5">
        <h1 className="text-[28px] leading-tight font-bold tracking-tight">{t('Sign in to agent-mesh')}</h1>
        {/* For someone who only has the address: the hosted page's `/` is the front page. */}
        {app.api.browserSignIn && !back && <p className="text-muted-foreground">{t('You need a computer that runs agent-mesh: [install it].').split(/\[([^\]]+)\]/).map((part, i) => (i % 2 ? <a key={i} href="/#install" className="text-foreground underline underline-offset-2">{part}</a> : part))}</p>}
        {app.api.browserSignIn ? <HostedSignIn opened={opened} onDone={onDone} /> : <ServedSignIn />}
        {back && <Action onClick={onDone} className="self-start">{t('Back to agent-mesh')}</Action>}
      </main>
    </div>
  )
}

/** The first computer's theme, when its user chose one; else the design's own. */
function ThemeOf({ host }: { host: HostRuntime }) {
  const name = useHostState(host, (s) => (Object.keys(s.settings).length === 0 ? undefined : s.settings['app.theme']?.isSet ? appPrefs(s.settings).theme : RAIL.name))
  useEffect(() => {
    if (name !== undefined) wear(lookByName(name))
  }, [name])
  return null
}

/** The page a daemon serves loads again when that daemon comes back as another version. */
function Reload({ host }: { host: HostRuntime }) {
  useReloadOnNewDaemon(host)
  return null
}

function Push({ host }: { host: HostRuntime }) {
  const own = useApp().api.browserSignIn ? host.info.id : ''
  const key = useHostState(host, (s) => s.daemon?.vapidPublicKey ?? '')
  useEffect(() => void syncPush(host.client, key, own), [host, key, own])
  return null
}

/** While someone is at this computer the hosts keep the phone quiet. */
function Presence() {
  const { store } = useApp()
  useEffect(() => startPresence(() => store.getState().hosts), [store])
  return null
}

/** Keeps the address and the model on the same agent: the address is what the user moves through, the model what the rest acts on. */
function Sync() {
  const app = useApp()
  const route = useRoute()
  const hosts = useAppState((s) => s.hosts)
  useEffect(() => {
    // The page opened by a notification: the model went to its agent already.
    if (startedByClick && routeNow().at === 'home') {
      const { hostId, agentId, tab } = app.store.getState()
      if (hostId && agentId) go({ at: 'agent', host: hostId, agent: agentId, view: tab === 'terminal' ? 'terminal' : undefined }, true)
    }
    return app.store.subscribe((s, was) => {
      if (s.agentId && s.hostId && (s.agentId !== was.agentId || s.hostId !== was.hostId || s.tab !== was.tab)) {
        const r = routeNow()
        const view = s.tab === 'terminal' ? 'terminal' : undefined
        if (r.at !== 'agent' || r.agent !== s.agentId || r.host !== s.hostId || (r.view === 'terminal') !== (view === 'terminal')) go({ at: 'agent', host: s.hostId, agent: s.agentId, view })
      }
    })
  }, [app])
  useEffect(() => {
    const host = 'host' in route ? route.host : undefined
    const s = app.store.getState()
    if (route.at === 'agent') app.selectAgent(route.host, route.agent, route.view === 'terminal' ? 'terminal' : 'chat')
    else if (s.agentId || (host && host !== s.hostId)) app.selectAgent(host && hosts.some((h) => h.info.id === host) ? host : (s.hostId ?? hosts[0]!.info.id), undefined)
  }, [app, route, hosts])
  return null
}

/** The open chat, when the address names an agent its host has. */
function openOf(route: Route, place: ReturnType<typeof usePlace>): Open | undefined {
  if (route.at !== 'agent' || !place.at) return undefined
  const agent = place.at.host.store.getState().agents[route.agent]
  return agent && { at: place.at, project: place.project, lead: place.lead, agent }
}

function Frame({ layout }: { layout: ReturnType<typeof useViewportLayout> }) {
  const all = useLists()
  const route = useRoute()
  const place = usePlace(all, route)
  const open = openOf(route, place)
  // The project stays open while one of the pages shows over it.
  const last = useRef<string>(undefined)
  if (place.project) last.current = place.project.key
  else if (route.at === 'agent' && place.lead && place.lead.run.id === place.at?.lists.operator?.run.id) last.current = undefined
  const projects = everyProject(all)
  const project = place.project ?? (route.at === 'page' ? projects.find((p) => p.key === last.current) : undefined)
  const style = toneStyle(project, projects)
  const waits = useNextWaiting(all, open?.agent.id)
  useKeys(all, waits ?? nextNews(all, open?.agent.id), project?.key)
  return (
    <>
      {layout === 'phone' ? <Phone {...{ all, route, place, open, projects }} style={style} /> : <Wide {...{ all, route, place, open, projects, project }} style={style} narrow={layout === 'tablet'} />}
      <Palette route={route} place={{ ...place, project }} />
      <Cards all={all} phone={layout === 'phone'} narrow={layout === 'tablet'} />
    </>
  )
}

interface Parts { all: HostLists[]; route: Route; place: ReturnType<typeof usePlace>; open?: Open; projects: ReturnType<typeof everyProject>; style: React.CSSProperties }

function Phone({ all, route, place, open, projects, style }: Parts) {
  const view = route.at === 'agent' ? route.view : undefined
  if (route.at === 'agent') {
    const home: Route = place.project ? projectRoute(place.project) : { at: 'home' }
    return (
      <div style={style} className="flex h-dvh flex-col bg-tint pt-[env(safe-area-inset-top)]">
        {open && <PhoneHead open={open} projects={projects} onBack={() => (view ? up({ ...route, view: undefined }) : back(home))} terminal={view === 'terminal'} onTerminal={() => toggleTerminal(route)} extra={<NextWaiting all={all} open={open.agent.id} />} />}
        <main style={{ '--under': 'var(--background)' } as React.CSSProperties} className="flex min-h-0 flex-1 flex-col overflow-hidden rounded-t-[26px] bg-background pr-[env(safe-area-inset-right)] pb-[max(env(safe-area-inset-bottom),var(--keyboard-inset,0px))] pl-[env(safe-area-inset-left)]">
          <Notes all={all} at={place.at} />
          {open && view && view !== 'terminal' ? <div className="flex min-h-0 flex-1 flex-col gap-4 px-4 pt-5 pb-3"><PanelBody panel={view} at={open.at} lead={open.lead} open={open.agent} route={route} /></div> : <AgentArea open={open} place={place} route={route} />}
        </main>
      </div>
    )
  }
  const project = place.project
  const operator = route.at === 'page' && route.page === 'operator'
  if (route.at === 'new' || route.at === 'new-project' || operator)
    return (
      <div style={{ ...style, '--under': 'var(--background)' } as React.CSSProperties} className="flex h-dvh flex-col pt-[env(safe-area-inset-top)] pb-[max(env(safe-area-inset-bottom),var(--keyboard-inset,0px))]">
        <header className="flex h-14 shrink-0 items-center gap-1 px-1.5">
          <IconButton icon={ArrowLeft} label={t("Back")} size={24} onClick={() => back(project ? projectRoute(project) : { at: 'home' })} />
          <h1 className="truncate text-[19px] font-bold">{operator ? t('Operator') : route.at === 'new' && route.run ? t('Add an agent') : route.at === 'new-project' ? t('New project') : t('New lead')}</h1>
        </header>
        <main className="flex min-h-0 flex-1 flex-col">
          <Notes all={all} at={place.at ?? all[0]} />
          <Start {...{ all, route, place, projects }} phone />
        </main>
      </div>
    )
  if (route.at === 'page')
    return (
      <div style={{ '--under': 'var(--background)' } as React.CSSProperties} className="flex h-dvh flex-col pt-[env(safe-area-inset-top)] pr-[env(safe-area-inset-right)] pb-[var(--keyboard-inset,0px)] pl-[env(safe-area-inset-left)]">
        <Notes all={all} at={all[0]} />
        <PageAt page={route.page} sub={route.sub} />
      </div>
    )
  const under = project ? 'var(--rail-tint)' : 'var(--card)'
  return (
    <div style={{ ...style, '--under': under } as React.CSSProperties} className="relative flex h-dvh flex-col pt-[env(safe-area-inset-top)]">
      <PhoneTop all={all} />
      <PhoneTabs all={all} route={route} open={project?.key} />
      <main className={cn('relative flex min-h-0 flex-1 flex-col rounded-t-[26px] bg-(--under)', route.at === 'home' && 'rounded-tl-none')}>
        <Notes all={all} at={place.at ?? all[0]} />
        {route.at === 'home' ? <LeadsList all={all} /> : project && place.at ? <ProjectPane phone at={place.at} project={project} projects={projects} /> : route.at === 'all' ? <AllProjects all={all} /> : <Gone route={route} at={place.at} />}
        {(route.at === 'home' || project) && <NewLeadButton route={newRoute(project)} />}
      </main>
      <LeadLights phone all={all} projects={projects} view={href(route)} />
    </div>
  )
}

const toggleTerminal = (r: Extract<Route, { at: 'agent' }>) => (r.view === 'terminal' ? up({ ...r, view: undefined }) : go({ ...r, view: 'terminal' }))
/** Back to the list the chat was opened from: the leads or its project. */
const back = (home: Route) => {
  const from = [href({ at: 'home' }), href(home)]
  for (const f of from) if (cameFrom(f)) return history.back()
  go(home)
}
function Wide({ all, route, place, open, projects, project, style, narrow }: Parts & { project?: ReturnType<typeof everyProject>[number]; narrow: boolean }) {
  const still = useReducedMotion()
  // With less room the project's leads lie over the chat, and close on a pick.
  const [pane, setPane] = useState(false)
  const picked = route.at === 'agent' ? route.agent : ''
  useEffect(() => setPane(route.at === 'project'), [picked, route.at])
  // The client opens at General (an older host's Operator), as the app does; a project at its first lead, or at a new one: its leads are beside the chat.
  const first = route.at === 'home' && !all.some((h) => h.loading) ? homeOf(all)
    : route.at === 'page' && route.page === 'operator' && !all.some((h) => h.loading) && !hasOperator(all) && all.some((h) => h.lists.general) ? homeOf(all)
    : !narrow && route.at === 'project' && place.at && place.project ? firstOf(place.project) : undefined
  const firstTo = first && href(first)
  useEffect(() => void (first && go(first, true)), [firstTo])
  const at = place.at ?? all.find((h) => h.lists.projects.some((p) => p === project))
  const setup = !!place.lead && place.lead.run.id === place.at?.lists.operator?.run.id
  const operator = setup || (route.at === 'page' && route.page === 'operator')
  const operatorAt = setup ? place.at : (operatorHost(all) ?? all[0])
  const content = route.at === 'all' ? <AllProjects all={all} /> : at && project ? <ProjectPane at={at} project={project} projects={projects} open={picked} /> : operator && operatorAt ? <OperatorPane at={operatorAt} /> : undefined
  // The project's leads are open over the chat.
  // All projects and all leads are one page: the list keeps its place at any width.
  const docked = !narrow || route.at === 'all'
  const over = !docked && !!content && (pane || route.at === 'project')
  const terminal = route.at === 'agent' && route.view === 'terminal'
  // What the chat and a panel beside it share.
  const width = useWidth()
  const room = width - 118 - 24 - (content && docked ? 292 : 0) - (narrow ? 60 : 88)
  return (
    <div className="flex h-dvh flex-col pt-[env(safe-area-inset-top)] pr-[env(safe-area-inset-right)] pl-[env(safe-area-inset-left)]">
      <TitleBar all={all} />
      <div className="relative flex min-h-0 flex-1">
        <Rail all={all} open={project?.key} page={operator ? 'operator' : route.at === 'all' ? 'all' : route.at === 'new' && !project ? 'new' : route.at === 'new-project' ? 'new-project' : undefined} />
        <div style={style} className="relative flex min-w-0 flex-1 rounded-tl-3xl bg-tint">
          {content && docked && <aside className="flex w-[304px] shrink-0 flex-col">{content}</aside>}
          <main style={{ '--under': 'var(--background)' } as React.CSSProperties} className={cn('m-3 flex min-w-0 flex-1 flex-col overflow-hidden rounded-[20px] bg-background', content && docked && 'ml-0')}>
            <Notes all={all} at={at} />
            {open && <ChatHead open={open} projects={projects} terminal={terminal} onTerminal={() => toggleTerminal(route as Extract<Route, { at: 'agent' }>)} extra={<><NextWaiting all={all} open={open.agent.id} />{narrow && content && <Action onClick={() => setPane(true)}>{t('Agents')}</Action>}</>} />}
            {route.at === 'agent' ? <AgentArea open={open} place={place} route={route} /> : route.at === 'new' || route.at === 'new-project' || (operator && !setup) ? <Start {...{ all, route, place, projects }} phone={false} /> : route.at === 'page' ? <PageAt page={route.page} sub={route.sub} /> : route.at === 'all' ? <AllLeads all={all} /> : <Gone route={route} at={at} />}
          </main>
          {open && route.at === 'agent' && <Side open={open} route={route} room={room} narrow={narrow} />}
          <AnimatePresence>
            {over && (
              <m.aside key="pane" initial={{ x: still ? 0 : '-100%', opacity: still ? 0 : 1 }} animate={{ x: 0, opacity: 1 }} exit={{ x: still ? 0 : '-100%', opacity: still ? 0 : 1 }} transition={{ duration: 0.22, ease: [0.32, 0.72, 0, 1] }} className="absolute inset-y-0 left-0 z-20 flex w-[320px] flex-col rounded-tl-3xl bg-tint shadow-2xl shadow-black/50">
                {content}
              </m.aside>
            )}
          </AnimatePresence>
        </div>
        <LeadLights all={all} projects={projects} view={`${project?.key} ${route.at === 'all'} ${over}`} />
      </div>
    </div>
  )
}

/** When none waits, the next key walks the news: opening it reads it, so the first is always the next. */
function nextNews(all: HostLists[], open?: string): { host: string; agent: string } | undefined {
  return bellOf(all).fresh.find((l) => l.agent && l.agent !== open)
}

/** The window's width, as it changes. */
const useWidth = () => useSyncExternalStore((f) => (window.addEventListener('resize', f), () => window.removeEventListener('resize', f)), () => window.innerWidth)

/** The strip at the page's edge and the panel it opened, beside the chat or, with no room for both, over it. */
function Side({ open, route, room, narrow }: { open: Open; route: Extract<Route, { at: 'agent' }>; room: number; narrow: boolean }) {
  const panel = usePanel(route)
  const { width, over } = panel ? panelWidth(panel, room) : { width: 0, over: false }
  return (
    <>
      {panel && (
        <aside aria-label={panel} style={{ width, '--under': 'var(--rail-tint)' } as React.CSSProperties} className={cn('flex min-h-0 shrink-0 flex-col gap-4 pt-6 pb-4', over ? 'absolute inset-y-0 right-[60px] z-10 rounded-l-3xl bg-tint px-5 shadow-2xl shadow-black/50' : 'pr-5 pl-2')}>
          {over && <button type="button" onClick={() => showRight(undefined)} className="absolute top-2 right-3 h-7 cursor-pointer px-2 text-[13px] font-semibold text-muted-foreground hover:text-foreground coarse:h-11">{t('Close')}</button>}
          <PanelBody panel={panel} at={open.at} lead={open.lead} open={open.agent} route={route} />
        </aside>
      )}
      <Strip route={route} narrow={narrow} />
    </>
  )
}

/** The page that starts something: a lead, an agent of one, or the Operator. */
function Start({ all, route, place, projects, phone }: { all: HostLists[]; route: Route; place: ReturnType<typeof usePlace>; projects: Project[]; phone: boolean }) {
  if (route.at === 'page') {
    const old = operatorHost(all) ?? all[0]
    return old ? <OperatorStart at={old} /> : null
  }
  if (route.at === 'new' && route.run) return <AddAgent place={place} phone={phone} />
  const newProject = route.at === 'new-project'
  return <NewLead key={newProject ? 'new-project' : 'new'} newProject={newProject} all={all} projects={projects} place={place} phone={phone} />
}

/** The agent's chat, or its terminal in its place; the chat stays, so that what was read and written is there on the way back. */
function AgentArea({ open, place, route }: { open?: Open; place: ReturnType<typeof usePlace>; route: Extract<Route, { at: 'agent' }> }) {
  if (!open) return <Gone route={route} at={place.at} />
  return <Agent open={open} route={route} />
}

function Agent({ open, route }: { open: Open; route: Extract<Route, { at: 'agent' }> }) {
  const terminal = route.view === 'terminal'
  const leads = open.lead?.agent?.id === open.agent.id
  useReading(open.at.host, leads ? open.agent.runId : undefined, leads ? undefined : open.agent.id)
  return (
    <>
      <ChatBody key={`${open.at.host.info.id}/${open.agent.id}`} open={open} active={!terminal} />
      {terminal && (
        <div className="flex min-h-0 flex-1 flex-col bg-term p-2">
          <Suspense fallback={<Skeleton className="m-2 h-40 rounded-xl" />}><TerminalView key={open.agent.id} host={open.at.host} agentId={open.agent.id} active /></Suspense>
        </div>
      )}
    </>
  )
}

/** What the page says of its computer, when there is something to say: not reached, only reading, or an update. */
function Notes({ all, at }: { all: HostLists[]; at?: HostLists }) {
  const off = all.filter((h) => !h.up)
  return (
    <>
      {off.map((h) => <Offline key={h.host.info.id} host={h.host} />)}
      {at?.up && <UpdateBanner host={at.host} />}
    </>
  )
}

function Offline({ host }: { host: HostRuntime }) {
  const conn = useHostState(host, (s) => s.conn)
  // The first moments of a connection are not worth a word.
  const [late, setLate] = useState(false)
  useEffect(() => {
    const t = setTimeout(() => setLate(true), 1500)
    return () => clearTimeout(t)
  }, [])
  if (conn.kind === 'ready' || !late) return null
  const text = conn.kind === 'connecting' ? t('Connecting to {host}', { host: host.info.name }) : conn.kind === 'reconnecting' ? t('{host} can’t be reached. Trying again.', { host: host.info.name }) : `${host.info.name}: ${conn.message}`
  return (
    <p role="status" title={conn.kind === 'reconnecting' ? conn.error : undefined} className="flex shrink-0 items-center gap-3 border-b bg-soft px-4 py-2 text-[13px]">
      <span className="min-w-0 flex-1 truncate">{text}</span>
      <button type="button" className="cursor-pointer font-semibold hover:underline coarse:min-h-9" onClick={() => host.connection.retryNow()}>{t('Try now')}</button>
    </p>
  )
}

/** The place with nothing open in it, or an address of something that is gone. */
function Gone({ route, at }: { route: Route; at?: HostLists }) {
  const known = useAppState((s) => s.hosts)
  const retry = useCallback(() => at?.host.connection.retryNow(), [at])
  const here = route.at === 'project' && !!at?.lists.projects.some((p) => projectRoute(p).project === route.project)
  const older = useOlderRuns(at, !!at?.up && (route.at === 'agent' || route.at === 'project') && !here)
  if (route.at === 'agent' || route.at === 'project') {
    if (!known.some((h) => h.info.id === route.host)) return <Empty title={t("Not signed in to this computer")}>{t('This address belongs to a computer this browser does not know.')}</Empty>
    if (at?.loading || older) return <div role="status" aria-label={t("Loading")} className="flex flex-col gap-4 p-7"><Skeleton className="h-12 rounded-2xl" /><Skeleton className="h-24 rounded-2xl" /></div>
    if (at && !at.up) return <Empty title={t('{host} can’t be reached', { host: at.host.info.name })} action={<Action onClick={retry}>{t('Try again')}</Action>} />
    if (here) return <PickOne />
    if (at?.olderFailed) return <Empty title={t("Couldn’t read the finished runs")} action={<Action onClick={at.host.readOlderRuns}>{t('Try again')}</Action>} />
    return <Empty title={route.at === 'agent' ? t('This agent is gone') : t('This project is gone')} action={<Action onClick={() => go({ at: 'all' })}>{t('All projects')}</Action>}>{t('It was deleted, or its lead was.')}</Empty>
  }
  return <PickOne />
}
/** Where the client opens: in General, or at the Operator when no computer has it. */
function homeOf(all: HostLists[]): Route {
  const general = (all.find((h) => h.up && h.lists.general) ?? all.find((h) => h.lists.general))?.lists.general
  return general ? firstOf(general) : operatorRoute(all)
}
/** Where a project opens: at the lead the user last wrote to, else at a new one. */
function firstOf(p: Project): Route {
  const [lead] = latest({ ...p, leads: p.leads.filter((l) => l.agent) })
  return lead?.agent ? { at: 'agent', host: p.hostId, agent: lead.agent.id } : newRoute(p)
}
const PickOne = () => <Empty title={t("Pick a lead")} />
