import { Plus, Waypoints, X } from "lucide-react"
import { Fragment, useEffect, useRef, useState, useSyncExternalStore } from "react"
import { Button } from "@/components/ui/button"
import { ResizableHandle, ResizablePanel, ResizablePanelGroup } from "@/components/ui/resizable"
import { cn } from "@/lib/utils"
import { Disc, Model, Tile, toneOf, Unread, Waiting } from "@/parts/agent"
import { Chat } from "@/parts/chat"
import { NewLead } from "@/parts/composer"
import { MoreMenu } from "@/parts/places"
import { Strip } from "@/parts/strip"
import { asksOf, type Found, link, useMesh } from "@/store"

const wide = matchMedia("(min-width: 768px)")
const useWide = () =>
  useSyncExternalStore(
    (run) => {
      wide.addEventListener("change", run)
      return () => wide.removeEventListener("change", run)
    },
    () => wide.matches,
  )

const NEW = "new"

function Shelf({ open, className }: { open: string[]; className?: string }) {
  const { projects } = useMesh()
  return (
    <section aria-label="Projects and leads" className={cn("flex min-h-0 flex-col bg-background", className)}>
      <header className="flex items-center gap-2 px-4 pt-3 pb-2">
        <h1 className="mr-auto flex items-center gap-2 font-bold">
          <Waypoints aria-hidden className="size-5" /> agent-mesh
        </h1>
        <MoreMenu />
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-3">
        {projects.map((p) => (
          <section key={p.id} style={toneOf(p)} className="tone mt-4">
            <h2 className="flex items-center gap-2.5 px-2 pb-1 font-bold text-tone-text">
              <Tile project={p} className="size-7 rounded-lg" /> {p.id}
              <Button render={<a href={link.add(p.id)} />} nativeButton={false} variant="ghost" size="icon-sm" className="touch-square ml-auto text-foreground" aria-label={`New lead in ${p.id}`}>
                <Plus />
              </Button>
            </h2>
            <ul>
              {p.leads.map((l) => {
                const asks = asksOf(l)
                return (
                  <li key={l.id}>
                    <a href={link.agent(l.id)} className="flex items-center gap-3 rounded-lg px-2 py-2.5 hover:bg-foreground/8">
                      <Disc agent={l} lead className="size-9" />
                      <span className="min-w-0 flex-1">
                        <span className={cn("block truncate", open.includes(l.id) ? "font-bold" : "font-medium")}>{l.name}</span>
                        <span className={cn("block truncate text-sm", asks[0] ? "text-need-text" : "text-muted-foreground")}>{asks[0]?.ask?.title ?? l.doing}</span>
                      </span>
                      <Waiting count={asks.length} />
                      {!asks.length && l.unread && <Unread />}
                    </a>
                  </li>
                )
              })}
            </ul>
          </section>
        ))}
      </div>
    </section>
  )
}

function Column({ found, onClose }: { found: Found; onClose: () => void }) {
  const { agent, lead, project } = found
  return (
    <section aria-label={agent.name} style={toneOf(project)} className="tone flex h-full min-w-0 flex-col overflow-hidden bg-background md:rounded-xl">
      <header className="bg-tint">
        <div className="flex items-center gap-3 py-2 pr-1.5 pl-3.5">
          <Disc agent={agent} lead={agent.id === lead.id} className="size-9" />
          <span className="min-w-0 flex-1">
            <h2 className="truncate leading-tight font-bold">{agent.name}</h2>
            <span className="flex gap-2 text-sm">
              <span className="shrink-0 font-semibold text-tone-text">{project.id}</span>
              <Model agent={agent} className="text-foreground/75" />
            </span>
          </span>
          <MoreMenu places={["changes", "terminal"]} label="Changes and terminal" theme={false} />
          <Button variant="ghost" size="icon-lg" className="touch-square -ml-1" aria-label={`Close ${agent.name}`} onClick={onClose}>
            <X className="size-5" />
          </Button>
        </div>
        <Strip found={found} className="pt-0" />
      </header>
      <Chat found={found} discs={false} />
    </section>
  )
}

function NewColumn({ project, onClose }: { project?: string; onClose: () => void }) {
  return (
    <section aria-label="New lead" className="h-full min-w-0 overflow-y-auto bg-background p-4 md:rounded-xl">
      <header className="mb-5 flex items-center justify-between">
        <h2 className="text-xl font-bold">New lead</h2>
        <Button variant="ghost" size="icon-lg" className="touch-square" aria-label="Close New lead" onClick={onClose}>
          <X className="size-5" />
        </Button>
      </header>
      <NewLead key={project} project={project} />
    </section>
  )
}

/** The phone's row of open columns, under the thumb. */
function Dock({ open, here, go }: { open: string[]; here: string; go: (id: string) => void }) {
  const { find } = useMesh()
  const item = "touch-square relative grid size-11 shrink-0 cursor-pointer place-items-center rounded-xl aria-[current=true]:bg-foreground/15"
  return (
    <nav aria-label="Open columns" className="flex shrink-0 items-center gap-1.5 overflow-x-auto bg-desk px-3 pt-1.5 pb-[max(0.375rem,env(safe-area-inset-bottom))]">
      <button type="button" className={item} aria-label="Projects and leads" aria-current={here === ""} onClick={() => go("")}>
        <Waypoints className="size-5" />
      </button>
      {open.map((id) => {
        const f = find(id)
        if (!f) return null
        return (
          <button key={id} type="button" style={toneOf(f.project)} className={cn("tone", item)} aria-label={f.lead.name} aria-current={here === id} onClick={() => go(id)}>
            <Disc agent={f.lead} lead plain className="size-7" />
            <Waiting count={asksOf(f.lead).length} className="absolute top-0 right-0 size-4 text-[0.6875rem]" />
          </button>
        )
      })}
      <a href={link.add()} className={cn(item, "ml-auto")} aria-label="New lead">
        <Plus className="size-5" />
      </a>
    </nav>
  )
}

export function App() {
  const { route, find } = useMesh()
  const isWide = useWide()
  // One column per lead, by the lead's id; `shown` says which of its agents the column holds.
  const [open, setOpen] = useState<string[]>([])
  const [shown, setShown] = useState<Record<string, string>>({})
  const [here, setHere] = useState("")
  const track = useRef<HTMLDivElement>(null)

  const target = route.at === "new" ? NEW : find(route.id)?.lead.id
  const agentId = route.at === "agent" ? route.id : undefined
  // An address opens its column if it is not open yet, and says which agent it shows.
  const [seen, setSeen] = useState<string>()
  const key = `${target}/${agentId}`
  if (target && key !== seen) {
    setSeen(key)
    if (target !== NEW && !open.includes(target)) setOpen([...open.filter((id) => id !== NEW), target])
    if (agentId) setShown({ ...shown, [target]: agentId })
  }
  const columns = route.at === "new" ? [...open, NEW] : open

  const go = (id: string) => track.current?.querySelector(`[data-column="${id}"]`)?.scrollIntoView({ behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth", inline: "start", block: "nearest" })
  // Coming to an address brings its column into sight.
  useEffect(() => {
    if (target) requestAnimationFrame(() => go(target))
  }, [target, agentId])

  const close = (id: string) => {
    setOpen(open.filter((o) => o !== id))
    setSeen(undefined)
    if (target === id) location.hash = link.home
  }
  const body = (id: string) => {
    if (id === NEW) return <NewColumn project={route.id} onClose={() => { location.hash = link.home }} />
    const found = find(shown[id] ?? id)
    return found && <Column found={found} onClose={() => close(id)} />
  }

  if (!isWide)
    return (
      <div className="flex h-dvh flex-col bg-desk pt-[env(safe-area-inset-top)]">
        <div
          ref={track}
          className="flex min-h-0 flex-1 snap-x snap-mandatory overflow-x-auto overscroll-x-contain scrollbar-none"
          onScroll={(e) => {
            const t = e.currentTarget
            setHere(["", ...columns][Math.round(t.scrollLeft / t.clientWidth)] ?? "")
          }}
        >
          <div data-column="" className="w-full shrink-0 snap-start snap-always">
            <Shelf open={open} className="h-full" />
          </div>
          {columns.map((id) => (
            <div key={id} data-column={id} className="w-full shrink-0 snap-start snap-always">
              {body(id)}
            </div>
          ))}
        </div>
        <Dock open={open} here={here} go={go} />
      </div>
    )

  // Nothing open yet: the list alone, in the middle.
  if (!columns.length)
    return (
      <div className="h-dvh bg-desk p-2">
        <Shelf open={open} className="mx-auto h-full max-w-xl rounded-xl px-6 pt-6" />
      </div>
    )
  return (
    <div className="flex h-dvh gap-2 bg-desk p-2">
      <Shelf open={open} className="w-72 shrink-0 rounded-xl" />
      <div ref={track} className="min-w-0 flex-1 overflow-x-auto">
        {/* Columns share the window until each is 400 px wide; past that the row scrolls. */}
          <ResizablePanelGroup key={columns.join()} style={{ minWidth: columns.length * 408 }}>
            {columns.map((id, i) => (
              <Fragment key={id}>
                {i > 0 && <ResizableHandle className="w-2 bg-transparent" />}
                <ResizablePanel id={id} minSize={320}>
                  <div data-column={id} className={cn("h-full", id === target && "motion-safe:animate-in motion-safe:duration-200 motion-safe:fade-in-50")}>
                    {body(id)}
                  </div>
                </ResizablePanel>
              </Fragment>
            ))}
          </ResizablePanelGroup>
      </div>
    </div>
  )
}
