import { ChevronLeft, ChevronRight, ListFilter, SquarePen } from "lucide-react"
import { useState } from "react"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import type { Lead, Project } from "@/data"
import { cn } from "@/lib/utils"
import { Disc, Model, Tile, toneOf, Unread, Waiting } from "@/parts/agent"
import { Chat } from "@/parts/chat"
import { NewLead } from "@/parts/composer"
import { MoreMenu } from "@/parts/places"
import { Strip } from "@/parts/strip"
import { asksOf, type Found, link, useMesh, waitingIn } from "@/store"

interface Mail {
  project: Project
  lead: Lead
}

const GROUPS: { title: string; has: (l: Lead) => boolean }[] = [
  { title: "Waiting for you", has: (l) => asksOf(l).length > 0 },
  { title: "New", has: (l) => !asksOf(l).length && !!l.unread },
  { title: "Everything else", has: (l) => !asksOf(l).length && !l.unread },
]

function Row({ mail: { project, lead }, open }: { mail: Mail; open: boolean }) {
  const asks = asksOf(lead)
  const ask = asks[0]
  return (
    <a
      href={link.agent(ask?.id ?? lead.id)}
      style={toneOf(project)}
      aria-current={open ? "page" : undefined}
      className="tone grid grid-cols-[1.25rem_1fr] gap-x-2.5 px-3 py-3 hover:bg-foreground/5 aria-[current=page]:bg-mine md:rounded-lg"
    >
      <span className="grid h-6 place-items-center">
        <Waiting count={asks.length} />
        {!ask && lead.unread && <Unread />}
      </span>
      <span className="min-w-0">
        <span className="flex items-baseline justify-between gap-3">
          <span className={cn("truncate", ask || lead.unread ? "font-bold" : "font-medium")}>{lead.name}</span>
          <time className="text-sm text-muted-foreground">{lead.at}</time>
        </span>
        <span className="block truncate">{ask ? ask.ask?.title : lead.lines.at(-1)?.text}</span>
        <span className="mt-0.5 flex items-center gap-2 text-sm">
          <span className="font-semibold text-tone-text">{project.id}</span>
          <Model agent={ask ?? lead} />
        </span>
      </span>
    </a>
  )
}

function Filter({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  const { projects } = useMesh()
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button variant="ghost" className="touch h-9 px-2.5" />}>
        <ListFilter /> {value || "All projects"}
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="w-56">
        <DropdownMenuRadioGroup value={value} onValueChange={onChange}>
          <DropdownMenuRadioItem value="" className="touch">
            All projects
          </DropdownMenuRadioItem>
          {projects.map((p) => (
            <DropdownMenuRadioItem key={p.id} value={p.id} className="touch">
              <Tile project={p} className="size-6 rounded-md" /> {p.id}
              <Waiting count={waitingIn(p)} />
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function List({ openLead, hidden }: { openLead?: string; hidden: boolean }) {
  const { projects } = useMesh()
  const [only, setOnly] = useState("")
  const mails = projects
    .filter((p) => !only || p.id === only)
    .flatMap((project) => project.leads.map((lead) => ({ project, lead })))
    .sort((a, b) => b.lead.at.localeCompare(a.lead.at))
  return (
    <section aria-label="Leads" className={cn("flex min-h-0 w-full flex-col bg-list pt-[env(safe-area-inset-top)] md:w-96 md:shrink-0", hidden && "max-md:hidden")}>
      <header className="flex items-center gap-1 px-4 pt-3 pb-1">
        <h1 className="mr-auto text-3xl font-bold tracking-tight md:text-xl">Leads</h1>
        <span className="hidden md:block">
          <Filter value={only} onChange={setOnly} />
        </span>
        <Button render={<a href={link.add(only || undefined)} />} nativeButton={false} variant="ghost" size="icon-lg" aria-label="New lead" className="hidden md:inline-flex">
          <SquarePen className="size-5" />
        </Button>
        <MoreMenu />
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto pb-4 md:px-2">
        {GROUPS.map((g) => {
          const here = mails.filter((m) => g.has(m.lead))
          if (!here.length) return null
          return (
            <section key={g.title}>
              <h2 className="px-3 pt-4 pb-1 text-sm font-semibold text-muted-foreground">{g.title}</h2>
              <ul className="max-md:divide-y">
                {here.map((m) => (
                  <li key={m.lead.id}>
                    <Row mail={m} open={m.lead.id === openLead} />
                  </li>
                ))}
              </ul>
            </section>
          )
        })}
      </div>
      <footer className="flex items-center justify-between border-t px-3 pt-1 pb-[max(0.25rem,env(safe-area-inset-bottom))] md:hidden">
        <Filter value={only} onChange={setOnly} />
        <Button render={<a href={link.add(only || undefined)} />} nativeButton={false} variant="ghost" className="touch font-semibold">
          <SquarePen className="size-5" /> New lead
        </Button>
      </footer>
    </section>
  )
}

function Reader({ found }: { found: Found }) {
  const { waiting } = useMesh()
  const { agent, lead, project } = found
  const next = waiting.find((w) => w.lead.id !== lead.id)
  return (
    <main style={toneOf(project)} className="tone flex min-h-0 min-w-0 flex-1 flex-col bg-background max-md:motion-safe:animate-in max-md:motion-safe:duration-250 max-md:motion-safe:slide-in-from-right-1/4">
      <header className="flex items-center gap-2 border-b px-2 pt-[max(0.5rem,env(safe-area-inset-top))] pb-2 md:px-5 md:py-3">
        <Button render={<a href={link.home} />} nativeButton={false} variant="ghost" size="icon-lg" className="touch-square md:hidden" aria-label="Back to the leads">
          <ChevronLeft className="size-6" />
        </Button>
        <Disc agent={agent} lead={agent.id === lead.id} className="size-10 max-md:hidden" />
        <span className="min-w-0 flex-1 md:ml-2">
          <h2 className="truncate leading-tight font-bold md:text-lg">{agent.id === lead.id ? lead.name : agent.name}</h2>
          <span className="flex gap-2 text-sm">
            <span className="shrink-0 font-semibold text-tone-text">{project.id}</span>
            <Model agent={agent} />
          </span>
        </span>
        {next && (
          <Button render={<a href={link.agent(next.agent.id)} />} nativeButton={false} variant="secondary" className="touch h-9 gap-2 px-3">
            <Waiting count={waiting.filter((w) => w.lead.id !== lead.id).length} />
            <span className="max-md:sr-only">Next waiting</span>
            <ChevronRight />
          </Button>
        )}
        <MoreMenu places={["changes", "terminal"]} label="Changes and terminal" theme={false} />
      </header>
      <Strip found={found} className="border-b md:px-5" />
      <Chat found={found} dock discs={false} />
    </main>
  )
}

export function App() {
  const { route, find } = useMesh()
  const found = find(route.id)
  return (
    <div className="flex h-dvh">
      <List openLead={found?.lead.id} hidden={route.at !== "home"} />
      {route.at === "new" ? (
        <main className="min-w-0 flex-1 bg-background px-4 pt-[max(0.75rem,env(safe-area-inset-top))] md:px-10 md:pt-16">
          <div className="mx-auto max-w-2xl">
            <Button render={<a href={link.home} />} nativeButton={false} variant="ghost" className="touch mb-2 -ml-2 md:hidden">
              <ChevronLeft className="size-5" /> Leads
            </Button>
            <h2 className="mb-6 text-2xl font-bold tracking-tight">New lead</h2>
            <NewLead key={route.id} project={route.id} />
          </div>
        </main>
      ) : found ? (
        <Reader key={found.lead.id} found={found} />
      ) : (
        <Overview />
      )}
    </div>
  )
}

/** Nothing open on a wide window: say what waits, and offer to begin with it. */
function Overview() {
  const { waiting } = useMesh()
  const first = waiting[0]
  return (
    <main className="hidden min-w-0 flex-1 place-content-center justify-items-center gap-4 bg-background md:grid">
      <p className="text-xl font-semibold">{waiting.length ? `${waiting.length} waiting for you` : "Nothing waits for you"}</p>
      <Button render={<a href={first ? link.agent(first.agent.id) : link.add()} />} nativeButton={false} className="h-10 px-5 text-base">
        {first ? "Start with the first" : "New lead"}
      </Button>
    </main>
  )
}
