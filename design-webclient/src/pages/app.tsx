import { ChevronRight, Search, Waypoints } from "lucide-react"
import { useEffect, useState } from "react"
import { Button } from "@/components/ui/button"
import { Command, CommandDialog, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command"
import { Kbd } from "@/components/ui/kbd"
import type { Project } from "@/data"
import { cn } from "@/lib/utils"
import { Model, Repos, StateWord, Tile, toneOf, Unread, Waiting } from "@/parts/agent"
import { Chat } from "@/parts/chat"
import { NewLead } from "@/parts/composer"
import { MoreMenu, PLACES, PlaceBody } from "@/parts/places"
import { Strip } from "@/parts/strip"
import { asksOf, type Found, link, type Place, useMesh } from "@/store"

/** Jumps to any lead or agent. Opened by a key many times a day, so it does not animate. */
function Jump() {
  const { all } = useMesh()
  const [open, setOpen] = useState(false)
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if (e.key === "k" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault()
        setOpen((o) => !o)
      }
    }
    window.addEventListener("keydown", key)
    return () => window.removeEventListener("keydown", key)
  }, [])
  return (
    <>
      <Button variant="ghost" size="lg" className="touch text-muted-foreground" onClick={() => setOpen(true)} aria-label="Jump to a lead or agent">
        <Search className="size-4" />
        <Kbd className="max-md:hidden">⌘K</Kbd>
      </Button>
      <CommandDialog open={open} onOpenChange={setOpen} title="Jump" description="Jump to a lead or agent" className="animate-none! duration-0!">
        <Command>
          <CommandInput placeholder="Lead, agent or project" className="max-md:text-base" />
          <CommandList>
            <CommandEmpty>Nothing with that name.</CommandEmpty>
            <CommandGroup>
              {all.map(({ project, agent }) => (
                <CommandItem
                  key={agent.id}
                  value={`${project.id} ${agent.name}`}
                  className="touch"
                  onSelect={() => {
                    location.hash = link.agent(agent.id)
                    setOpen(false)
                  }}
                >
                  <Tile project={project} className="size-6 rounded-md" />
                  {agent.name}
                  {agent.ask && <Waiting count={1} className="ml-auto" />}
                </CommandItem>
              ))}
            </CommandGroup>
          </CommandList>
        </Command>
      </CommandDialog>
    </>
  )
}

/** The one bar: where this page is, and the way back up. */
function Crumbs({ found, place }: { found?: Found; place?: Place }) {
  const step = <ChevronRight aria-hidden className="size-4 shrink-0 opacity-50" />
  return (
    <header className="flex h-13 shrink-0 items-center gap-2 px-4 pt-[env(safe-area-inset-top)]">
      <nav aria-label="Where you are" className="mr-auto flex min-w-0 items-center gap-1.5 text-sm font-medium">
        <a href={link.home} className="touch-square flex items-center gap-2 font-bold" aria-label="agent-mesh, home">
          <Waypoints aria-hidden className="size-5" />
          <span className={cn(found && "max-md:hidden")}>agent-mesh</span>
        </a>
        {found && (
          <>
            <span className="max-md:hidden">{step}</span>
            <span className="flex items-center gap-1.5 max-md:hidden">
              {found.project.id}
              {step}
            </span>
            <a href={link.agent(found.lead.id)} className={cn("truncate hover:underline", found.agent.id === found.lead.id && "max-md:hidden")}>
              {found.lead.name}
            </a>
          </>
        )}
        {place && (
          <>
            {step}
            {PLACES[place].title}
          </>
        )}
      </nav>
      <Jump />
      <MoreMenu />
    </header>
  )
}

function ProjectPart({ project }: { project: Project }) {
  return (
    <section style={toneOf(project)} className="tone">
      <h2 className="flex items-center gap-3 text-lg font-bold">
        <Tile project={project} className="size-8 rounded-lg" />
        {project.id}
        <span className="text-sm font-normal text-muted-foreground">{project.computer}</span>
        <Repos project={project} className="ml-auto" />
      </h2>
      <ul className="mt-2 divide-y border-y">
        {project.leads.map((l) => {
          const asks = asksOf(l)
          return (
            <li key={l.id}>
              <a href={link.agent(l.id)} className="group grid grid-cols-[1fr_auto] items-center gap-x-4 py-3.5">
                <span className="min-w-0">
                  <span className="block truncate text-lg font-semibold group-hover:underline">{l.name}</span>
                  <span className={cn("block truncate", asks[0] ? "text-need-text" : "text-muted-foreground")}>{asks[0]?.ask?.title ?? l.doing}</span>
                </span>
                <span className="flex items-center gap-4 text-sm">
                  <Model agent={l} className="max-md:hidden" />
                  <time className="text-muted-foreground">{l.at}</time>
                  <span className="grid w-5 place-items-center">
                    <Waiting count={asks.length} />
                    {!asks.length && l.unread && <Unread />}
                  </span>
                </span>
              </a>
            </li>
          )
        })}
      </ul>
    </section>
  )
}

function Home() {
  const { projects, route } = useMesh()
  return (
    <div className="flex min-h-dvh flex-col">
      <Crumbs />
      <main className="mx-auto w-full max-w-3xl flex-1 px-4 pt-6 pb-20 md:pt-14">
        <h1 className="sr-only">Leads</h1>
        <NewLead key={route.id} compact project={route.id} />
        <div className="mt-12 grid grid-cols-1 gap-11">
          {projects.map((p) => (
            <ProjectPart key={p.id} project={p} />
          ))}
        </div>
      </main>
    </div>
  )
}

/** The lead's agents, as links that open like any link: in place, or in a tab of their own. */
function Agents({ found }: { found: Found }) {
  return (
    <ul className="mt-5 hidden gap-x-8 md:grid md:grid-cols-3">
      {found.lead.workers.map((w) => (
        <li key={w.id} className="border-t border-foreground/25">
          <a href={link.agent(w.id)} aria-current={w.id === found.agent.id ? "page" : undefined} className="block py-2.5 text-sm hover:underline aria-[current=page]:font-bold">
            <span className="flex items-center justify-between gap-2">
              <span className="truncate font-semibold">{w.name}</span>
              <StateWord agent={w} />
            </span>
            <Model agent={w} className="text-foreground/75" />
            <span className="block text-foreground/75">{w.repo}</span>
          </a>
        </li>
      ))}
    </ul>
  )
}

function AgentPage({ found, place }: { found: Found; place?: Place }) {
  const { agent, lead } = found
  const isLead = agent.id === lead.id
  return (
    <div style={toneOf(found.project)} className="tone flex h-dvh flex-col">
      <div className="bg-tint">
        <Crumbs found={found} place={place} />
        <div className="mx-auto max-w-3xl px-4 pt-1 pb-3 md:pt-6">
          <div className="flex items-end gap-4">
            <span className="min-w-0 flex-1">
              <h1 className="text-xl leading-tight font-bold text-balance md:text-3xl">{agent.name}</h1>
              <span className="mt-1 flex items-center gap-3 text-sm">
                <StateWord agent={agent} />
                <Model agent={agent} className="text-foreground/75" />
              </span>
            </span>
            <nav aria-label="Parts of this agent" className="flex gap-1">
              {([undefined, "changes", "terminal"] as const).map((p) => {
                const Icon = p && PLACES[p].icon
                return (
                  <Button key={p ?? "chat"} render={<a href={link.agent(agent.id, p)} aria-current={p === place ? "page" : undefined} />} nativeButton={false} variant="ghost" className={cn("touch-square hover:bg-foreground/10 aria-[current=page]:bg-foreground/15", !p && "max-md:hidden")} aria-label={p ? PLACES[p].title : "Chat"}>
                    {Icon && <Icon className="md:hidden" />}
                    <span className={cn(p && "max-md:hidden")}>{p ? PLACES[p].title : "Chat"}</span>
                  </Button>
                )
              })}
            </nav>
          </div>
          {lead.workers.length > 0 && <Agents found={found} />}
        </div>
        <Strip found={found} className="pt-0 md:hidden" />
      </div>
      {place ? (
        <main className="mx-auto w-full max-w-3xl flex-1 overflow-y-auto px-4 py-6">
          <PlaceBody place={place} />
        </main>
      ) : (
        <main className="flex min-h-0 flex-1 flex-col" aria-label={isLead ? "Chat with the lead" : `Chat with ${agent.name}`}>
          <Chat found={found} discs={false} />
        </main>
      )}
    </div>
  )
}

export function App() {
  const { route, find } = useMesh()
  const found = find(route.id)
  return found ? <AgentPage found={found} place={route.place} /> : <Home />
}
