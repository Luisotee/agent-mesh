import { ArrowLeft, Crown, FileDiff, ListChecks, Plus, Terminal, Waypoints } from "lucide-react"
import { Mark } from "@/components/marks"
import { Button } from "@/components/ui/button"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { type Agent, LIMITS, type Lead, type Project } from "@/data"
import { cn } from "@/lib/utils"
import { Disc, Model, StateWord, Steps, Tile, toneOf, Unread, Waiting } from "@/parts/agent"
import { Chat } from "@/parts/chat"
import { NewLead } from "@/parts/composer"
import { MoreMenu, PlaceBody } from "@/parts/places"
import { Strip } from "@/parts/strip"
import { asksOf, type Found, link, unreadIn, useMesh, waitingIn } from "@/store"
import { useState } from "react"

/** A limit as a ring, small enough for the bar. No library has one this size. */
function Ring({ used, children }: { used: number; children: React.ReactNode }) {
  return (
    <span className="relative grid size-7 place-items-center">
      <svg viewBox="0 0 28 28" aria-hidden className="absolute inset-0 -rotate-90 fill-none stroke-[2.5]">
        <circle cx="14" cy="14" r="12" className="stroke-foreground/20" />
        <circle cx="14" cy="14" r="12" pathLength="100" strokeDasharray={`${used} 100`} className={used > 90 ? "stroke-need" : "stroke-foreground"} />
      </svg>
      {children}
    </span>
  )
}

function Bar() {
  const { setPlace } = useMesh()
  return (
    <header className="flex h-13 shrink-0 items-center gap-1 px-4 pt-[env(safe-area-inset-top)] md:grid md:grid-cols-[1fr_auto_1fr]">
      <a href={link.home} className="mr-auto flex items-center gap-2.5 font-bold">
        <Waypoints aria-hidden className="size-5" /> agent-mesh
      </a>
      <button type="button" onClick={() => setPlace("limits")} className="touch flex cursor-pointer items-center gap-2 rounded-lg px-1 md:gap-5 md:px-3 md:hover:bg-foreground/8" aria-label="Limits">
        {LIMITS.map((l) => (
          <span key={l.name} className="flex items-center gap-2 text-left text-xs leading-tight">
            <Ring used={l.used}>
              <Mark cli={l.cli} className="size-3" />
            </Ring>
            <span className="hidden md:block">
              <span className="block font-semibold">{l.name}</span>
              <span className={cn("text-muted-foreground", l.used > 90 && "text-need-text")}>
                {l.window} {l.used}%
              </span>
            </span>
          </span>
        ))}
      </button>
      <span className="justify-self-end">
        <MoreMenu />
      </span>
    </header>
  )
}

function RailTile({ href, here, label, waiting = 0, unread, children, className }: { href: string; here: boolean; label: string; waiting?: number; unread?: boolean; children: React.ReactNode; className?: string }) {
  return (
    <a
      href={href}
      aria-current={here ? "page" : undefined}
      className={cn("flex w-24 shrink-0 flex-col items-center gap-2 rounded-t-2xl px-1 pt-3 pb-2.5 text-sm font-semibold text-muted-foreground hover:text-foreground md:w-auto md:rounded-2xl", here && "bg-tint text-tone-text hover:text-tone-text", className)}
    >
      <span className="relative">
        {children}
        <Waiting count={waiting} className="absolute -top-1.5 -right-1.5" />
        {!waiting && unread && <Unread className="absolute -top-1 -right-1" />}
      </span>
      {label}
    </a>
  )
}

function Rail({ here }: { here?: Project }) {
  const { projects, waiting, route } = useMesh()
  return (
    <nav aria-label="Projects" className="flex shrink-0 overflow-x-auto px-3 pt-1 md:w-28 md:flex-col md:gap-1.5 md:overflow-visible md:px-1.5">
      <RailTile href={link.home} here={!here && route.at === "home"} label="Leads" waiting={waiting.length} className={cn(!here && route.at === "home" && "bg-field text-foreground")}>
        <span className="grid size-12 place-items-center rounded-2xl bg-foreground text-background">
          <Crown className="size-6" />
        </span>
      </RailTile>
      {projects.map((p) => (
        <div key={p.id} style={toneOf(p)} className="tone contents">
          <RailTile href={link.project(p.id)} here={p.id === here?.id} label={p.id} waiting={waitingIn(p)} unread={unreadIn(p)}>
            <Tile project={p} />
          </RailTile>
        </div>
      ))}
    </nav>
  )
}

function TreeRow({ agent, lead, open }: { agent: Agent; lead?: Lead; open: boolean }) {
  return (
    <a href={link.agent(agent.id)} aria-current={open ? "page" : undefined} className="flex items-center gap-3.5 rounded-2xl px-3 py-2.5 hover:bg-foreground/8 aria-[current=page]:bg-foreground/10 dark:aria-[current=page]:bg-black/25">
      <Disc agent={agent} lead={!!lead} className={lead ? "size-11" : "size-9"} />
      <span className="min-w-0 flex-1">
        <span className="flex items-baseline justify-between gap-2">
          <span className="truncate font-semibold">{agent.name}</span>
          {agent.repo && <span className="shrink-0 text-sm text-foreground/60">{agent.repo}</span>}
        </span>
        {lead && <span className="block truncate text-sm text-foreground/75">{agent.doing}</span>}
        <span className="flex items-center gap-2 text-sm">
          {!lead && <StateWord agent={agent} />}
          <Model agent={agent} className="text-foreground/75" />
        </span>
      </span>
      {lead?.unread && <Unread />}
    </a>
  )
}

function Tree({ project, openId }: { project: Project; openId?: string }) {
  return (
    <section aria-label="Leads and agents" className="flex min-h-0 w-full flex-col overflow-y-auto p-3 md:w-92 md:shrink-0">
      <div className="flex items-center justify-between py-1 pr-1 pl-3">
        <h1 className="text-2xl font-bold text-tone-text">{project.id}</h1>
        <Button render={<a href={link.add(project.id)} />} nativeButton={false} className="touch h-9 bg-tone px-3.5 font-semibold text-ink hover:bg-tone/85">
          <Plus /> New lead
        </Button>
      </div>
      <ul className="mt-3 grid grid-cols-1 gap-3">
        {project.leads.map((l) => (
          <li key={l.id}>
            <TreeRow agent={l} lead={l} open={openId === l.id} />
            {l.workers.length > 0 && (
              <ul className="mt-1 ml-8 border-l-2 border-tone/40 pl-2">
                {l.workers.map((w) => (
                  <li key={w.id}>
                    <TreeRow agent={w} open={openId === w.id} />
                  </li>
                ))}
              </ul>
            )}
          </li>
        ))}
      </ul>
    </section>
  )
}

/** Every project's leads, newest first: what the app opens on. */
function Leads() {
  const { projects } = useMesh()
  const leads = projects.flatMap((project) => project.leads.map((lead) => ({ project, lead }))).sort((a, b) => b.lead.at.localeCompare(a.lead.at))
  return (
    <main className="relative min-h-0 flex-1 overflow-y-auto rounded-t-3xl bg-field p-3 md:mr-3 md:p-8">
      <ul className="mx-auto grid max-w-3xl grid-cols-1 gap-1 pb-24">
        {leads.map(({ project, lead }) => {
          const asks = asksOf(lead)
          const last = lead.lines.at(-1)
          return (
            <li key={lead.id} style={toneOf(project)} className="tone">
              <a href={link.agent(lead.id)} className="flex items-center gap-4 rounded-2xl p-3 hover:bg-foreground/6">
                <Disc agent={lead} lead className="size-12" />
                <span className="min-w-0 flex-1">
                  <span className="flex justify-between gap-3">
                    <span className="truncate font-semibold">{lead.name}</span>
                    <time className={cn("text-sm text-muted-foreground", asks.length && "text-need-text")}>{lead.at}</time>
                  </span>
                  <span className="flex items-center gap-3">
                    <span className="min-w-0 flex-1 truncate text-foreground/85">{asks[0] ? <><span className="font-semibold text-need-text">{asks[0].id === lead.id ? "Lead" : asks[0].name}: </span>{asks[0].ask?.title}</> : last?.text}</span>
                    <Waiting count={asks.length} />
                    {!asks.length && lead.unread && <Unread />}
                  </span>
                  <span className="flex gap-3 text-sm">
                    <span className="font-semibold text-tone-text">{project.id}</span>
                    <Model agent={lead} />
                  </span>
                </span>
              </a>
            </li>
          )
        })}
      </ul>
      <Button render={<a href={link.add()} />} nativeButton={false} className="fixed right-5 bottom-[max(1.25rem,env(safe-area-inset-bottom))] h-14 rounded-2xl px-6 text-base font-bold shadow-lg md:right-10 md:bottom-8">
        <Plus className="size-5" /> New lead
      </Button>
    </main>
  )
}

function Overview({ found }: { found: Found }) {
  const list = found.lead.workers.length ? found.lead.workers : [found.lead]
  return (
    <ul className="grid gap-5">
      {list.map((w) => (
        <li key={w.id}>
          <span className="flex justify-between gap-3">
            <span className="truncate font-semibold">{w.name}</span>
            <StateWord agent={w} />
          </span>
          <Steps agent={w} className="my-2" />
          <span className="text-sm text-foreground/75">{w.ask?.title ?? w.doing}</span>
        </li>
      ))}
    </ul>
  )
}

const PANELS = [
  { value: "overview", label: "Overview", icon: ListChecks },
  { value: "changes", label: "Changes", icon: FileDiff },
  { value: "terminal", label: "Terminal", icon: Terminal },
] as const

/** The app's right rail: shut until one of its parts is asked for, and shut again by the same button. */
function Side({ found }: { found: Found }) {
  const [tab, setTab] = useState<string>()
  return (
    <aside aria-label="Overview, changes and terminal" className="hidden xl:flex">
      {tab && (
        <div className="w-76 overflow-y-auto p-5">
          {tab === "overview" && <Overview found={found} />}
          {tab === "changes" && <PlaceBody place="changes" />}
          {tab === "terminal" && <PlaceBody place="terminal" />}
        </div>
      )}
      <ToggleGroup orientation="vertical" spacing={1.5} value={tab ? [tab] : []} onValueChange={(v: string[]) => setTab(v[0])} className="w-22 flex-col p-1.5 pt-3">
        {PANELS.map((p) => (
          <ToggleGroupItem key={p.value} value={p.value} className="h-16 w-full flex-col gap-2 rounded-2xl text-xs text-foreground/75">
            <p.icon className="size-5" /> {p.label}
          </ToggleGroupItem>
        ))}
      </ToggleGroup>
    </aside>
  )
}

function Head({ found }: { found: Found }) {
  const isLead = found.agent.id === found.lead.id
  return (
    <header className="flex items-center gap-3 px-3 pt-3 pb-2 md:px-6 md:pt-5">
      <Button render={<a href={link.project(found.project.id)} />} nativeButton={false} variant="ghost" size="icon-lg" className="touch-square md:hidden" aria-label="Back to the project">
        <ArrowLeft className="size-5" />
      </Button>
      <Disc agent={found.agent} lead={isLead} />
      <span className="min-w-0 flex-1">
        <h2 className="truncate text-lg leading-tight font-bold">{found.agent.name}</h2>
        <Model agent={found.agent} className="text-sm" />
      </span>
      <span className="xl:hidden">
        <MoreMenu places={["changes", "terminal"]} label="Changes and terminal" theme={false} />
      </span>
    </header>
  )
}

export function App() {
  const { route, find, projects } = useMesh()
  // A project opens on its first lead beside the tree; on a phone the tree comes first, alone.
  const showTree = route.at === "project"
  const found = find(showTree ? projects.find((p) => p.id === route.id)?.leads[0].id : route.id)
  if (route.at === "new")
    return (
      <Shell here={projects.find((p) => p.id === route.id)}>
        <main className="min-h-0 flex-1 overflow-y-auto rounded-t-3xl bg-field px-4 py-6 md:mr-3 md:pt-20">
          <div className="mx-auto max-w-2xl [--field:var(--background)]">
            <h1 className="mb-6 text-3xl font-bold">New lead</h1>
            <NewLead key={route.id} project={route.id} />
          </div>
        </main>
      </Shell>
    )
  if (!found)
    return (
      <Shell>
        <Leads />
      </Shell>
    )
  const { project } = found
  return (
    <div style={toneOf(project)} className="tone h-full">
      <Shell here={project} chat={!showTree}>
        <div className="flex min-h-0 flex-1 flex-col bg-tint md:mr-3 md:flex-row md:rounded-t-3xl">
          <div className={cn("min-h-0 max-md:flex-1 md:flex", !showTree && "max-md:hidden")}>
            <Tree project={project} openId={showTree ? undefined : found.agent.id} />
          </div>
          <main className={cn("flex min-h-0 min-w-0 flex-1 flex-col md:mt-3 md:rounded-t-3xl md:bg-background", showTree && "max-md:hidden")}>
            <Head found={found} />
            <Strip found={found} className="md:hidden" />
            <div className="flex min-h-0 flex-1 flex-col rounded-t-3xl bg-background">
              <Chat found={found} />
            </div>
          </main>
          <Side found={found} />
        </div>
      </Shell>
    </div>
  )
}

function Shell({ here, chat, children }: { here?: Project; chat?: boolean; children: React.ReactNode }) {
  return (
    <div className="flex h-dvh flex-col bg-chrome">
      <div className={cn(chat && "max-md:hidden")}>
        <Bar />
      </div>
      <div className="flex min-h-0 flex-1 flex-col md:flex-row">
        <div className={cn("shrink-0", chat && "max-md:hidden")}>
          <Rail here={here} />
        </div>
        {children}
      </div>
    </div>
  )
}
