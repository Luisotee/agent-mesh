import { ArrowLeft, ArrowUp, Check, Crown, GitPullRequest, Moon } from "lucide-react"
import { type CSSProperties, type FormEvent, useEffect, useRef, useState } from "react"
import { Mark } from "@/components/marks"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { cn } from "@/lib/utils"
import { type Agent, type Lead, type Line, PROJECTS, type Project, STATE_WORDS, STEPS_DONE, type State } from "./data"

const focus = "outline-none focus-visible:ring-2 focus-visible:ring-foreground"
const works = (state: State) => state === "building" || state === "review" || state === "planning"

/** What the visitor changed: an agent's state, and what was said to it. */
interface Changes {
  state: Record<string, State>
  said: Record<string, Line[]>
}

const REPLY = "This is a page about agent-mesh, so no agent is listening here. In the app, your lead answers and hands the work to a worker in the right repo."

function Disc({ agent, lead, state, size = "size-11" }: { agent: Agent; lead?: boolean; state: State; size?: string }) {
  const Icon = agent.icon
  return (
    <span className={cn("relative grid shrink-0 place-items-center rounded-full", size, lead ? "bg-tone text-ink" : "bg-white/15 text-tone")}>
      {works(state) && <span aria-hidden className="absolute -inset-1 rounded-full border-2 border-transparent border-t-foreground motion-safe:animate-[spin_1.6s_linear_infinite]" />}
      {lead && <Crown aria-hidden className="absolute -top-2.5 -left-1.5 size-4 -rotate-[20deg] fill-foreground text-foreground" />}
      <Icon aria-hidden className="size-[45%]" />
      {state === "needs" && <Badge className="bg-need text-need-ink">!</Badge>}
      {state === "merged" && (
        <Badge className="bg-done text-done-ink">
          <Check className="size-3" strokeWidth={3.5} />
        </Badge>
      )}
      {state === "idle" && (
        <Badge className="bg-foreground text-ink">
          <Moon className="size-2.5" strokeWidth={3} />
        </Badge>
      )}
    </span>
  )
}

function Badge({ className, children }: { className: string; children: React.ReactNode }) {
  return (
    <span aria-hidden className={cn("absolute -right-1 -bottom-1 grid size-[1.125rem] place-items-center rounded-full text-xs font-extrabold", className)}>
      {children}
    </span>
  )
}

function Row({ agent, lead, state, open, onOpen }: { agent: Agent; lead?: boolean; state: State; open: boolean; onOpen: () => void }) {
  return (
    <button
      onClick={onOpen}
      aria-current={open || undefined}
      className={cn("flex w-full cursor-pointer items-center gap-3.5 rounded-2xl px-3 py-2.5 text-left transition-colors hover:bg-white/8", open && "bg-black/30 hover:bg-black/30", focus)}
    >
      <Disc agent={agent} lead={lead} state={state} size={lead ? "size-11" : "size-9"} />
      <span className="min-w-0 flex-1">
        <span className="block truncate font-semibold">{agent.name}</span>
        <span className="flex items-center gap-1.5 text-sm text-muted-foreground">
          <span className={cn("shrink-0", state === "needs" && "font-semibold text-need-text")}>{STATE_WORDS[state]}</span>
          <Mark cli={agent.cli} className="ml-1 size-3 shrink-0" />
          <span className="truncate">{agent.model}</span>
        </span>
      </span>
    </button>
  )
}

function Steps({ state }: { state: State }) {
  const done = STEPS_DONE[state]
  return (
    <span aria-hidden className="mt-2 grid grid-cols-5 gap-1">
      {[0, 1, 2, 3, 4].map((i) => (
        <span key={i} className={cn("h-1 rounded-full bg-white/17 transition-colors duration-300", i < done && "bg-done", i === done && state === "needs" && "bg-need", i === done && works(state) && "bg-foreground")} />
      ))}
    </span>
  )
}

function Overview({ lead, stateOf }: { lead: Lead; stateOf: (a: Agent) => State }) {
  const open = lead.workers.filter((w) => stateOf(w) !== "merged").length
  const pulls = lead.workers.filter((w) => stateOf(w) === "review" || stateOf(w) === "merged")
  return (
    <aside aria-label="Overview" className="hidden w-72 shrink-0 overflow-y-auto px-6 py-7 xl:block">
      <h3 className="flex justify-between font-semibold">
        Tasks <span className="font-normal text-muted-foreground">{open} open</span>
      </h3>
      <ul className="mt-4 grid grid-cols-1 gap-5">
        {lead.workers.map((w) => (
          <li key={w.id}>
            <span className="flex justify-between gap-3 text-sm">
              <span className="truncate font-semibold">{w.name}</span>
              <span className={cn("shrink-0", stateOf(w) === "needs" && "font-semibold text-need-text")}>{STATE_WORDS[stateOf(w)]}</span>
            </span>
            <Steps state={stateOf(w)} />
          </li>
        ))}
        {lead.workers.length === 0 && <li className="text-sm text-muted-foreground">No workers yet.</li>}
      </ul>
      {pulls.length > 0 && (
        <>
          <h3 className="mt-7 border-t border-white/15 pt-6 font-semibold">Pull requests</h3>
          <ul className="mt-3 grid gap-3 text-sm">
            {pulls.map((w) => (
              <li key={w.id} className="flex items-center gap-2.5">
                <GitPullRequest aria-hidden className="size-4 shrink-0 text-done" />
                <span className="truncate">{w.pr ?? w.name}</span>
              </li>
            ))}
          </ul>
        </>
      )}
    </aside>
  )
}

export function App({ phone = false }: { phone?: boolean }) {
  const [project, setProject] = useState<Project>(PROJECTS[0])
  const [agentId, setAgentId] = useState(phone ? "restock" : "field")
  // On a phone one thing shows at a time, as in the Android app.
  const [reading, setReading] = useState(false)
  const [changes, setChanges] = useState<Changes>({ state: {}, said: {} })
  const [draft, setDraft] = useState("")
  const timers = useRef<number[]>([])
  const end = useRef<HTMLDivElement>(null)
  useEffect(() => () => timers.current.forEach(clearTimeout), [])

  const stateOf = (a: Agent) => changes.state[a.id] ?? a.state
  const lead = project.leads.find((l) => l.id === agentId || l.workers.some((w) => w.id === agentId))!
  const agent: Agent = lead.id === agentId ? lead : lead.workers.find((w) => w.id === agentId)!
  const state = stateOf(agent)
  const lines = [...agent.lines, ...(changes.said[agent.id] ?? [])]
  const needs = (p: Project) => p.leads.flatMap((l) => l.workers).filter((w) => stateOf(w) === "needs").length

  const update = (id: string, next: State | undefined, ...add: Line[]) => {
    setChanges((c) => ({
      state: next ? { ...c.state, [id]: next } : c.state,
      said: { ...c.said, [id]: [...(c.said[id] ?? []), ...add] },
    }))
    // Within the chat only: the page itself never moves.
    requestAnimationFrame(() => end.current?.parentElement?.scrollTo({ top: end.current.offsetTop, behavior: "smooth" }))
  }
  const later = (ms: number, run: () => void) => timers.current.push(window.setTimeout(run, ms))

  const approve = () => {
    const { id } = agent
    update(id, "building", { from: "you", text: "Approved." }, { from: "agent", text: "Building it now, in this same conversation." })
    later(2600, () => update(id, "review", { from: "agent", text: "The checks pass and the pull request is open. Antigravity is reading it: I'm Claude, so another vendor's agent reviews my work." }))
    later(6000, () => update(id, "merged", { from: "agent", text: "Reviewed, and I fixed the one finding. The lead merged it and has my report." }))
  }
  const send = (e?: FormEvent) => {
    e?.preventDefault()
    const text = draft.trim()
    if (!text) return
    setDraft("")
    update(agent.id, undefined, { from: "you", text })
    later(700, () => update(agent.id, undefined, { from: "agent", text: REPLY }))
  }
  const open = (id: string) => {
    setAgentId(id)
    setReading(true)
  }

  const small = phone ? "" : "md:flex"
  return (
    <div style={{ "--tone": project.tone, "--tint": project.tint } as CSSProperties} className={cn("flex h-full min-h-0 flex-col bg-background text-base", !phone && "md:flex-row")}>
      <nav aria-label="Projects" className={cn("flex shrink-0 gap-1 overflow-x-auto px-2 pt-2", !phone && "md:w-28 md:flex-col md:gap-2 md:overflow-visible md:pt-3")}>
        {PROJECTS.map((p) => {
          const Icon = p.icon
          const here = p === project
          return (
            <button
              key={p.id}
              aria-current={here || undefined}
              aria-label={needs(p) ? `${p.id}, ${needs(p)} needs you` : p.id}
              onClick={() => {
                setProject(p)
                setAgentId(p.leads[0].id)
                setReading(false)
              }}
              style={{ "--tone": p.tone } as CSSProperties}
              className={cn(
                "flex min-w-24 flex-1 cursor-pointer flex-col items-center gap-2 rounded-t-2xl px-2 pt-3 pb-3 text-sm font-semibold transition-colors",
                !phone && "md:min-w-0 md:flex-none md:rounded-2xl",
                here ? "bg-tint text-tone" : "text-muted-foreground hover:text-foreground",
                focus,
                "focus-visible:ring-inset",
              )}
            >
              <span className="relative grid size-12 place-items-center rounded-2xl bg-tone text-ink">
                <Icon aria-hidden className="size-6" />
                {needs(p) > 0 && <span className="absolute -top-1.5 -right-1.5 grid size-5 place-items-center rounded-full bg-need text-xs font-extrabold text-need-ink">{needs(p)}</span>}
              </span>
              {p.id}
            </button>
          )
        })}
      </nav>

      <div className={cn("flex min-h-0 min-w-0 flex-1 bg-tint transition-colors duration-300", !phone && "md:rounded-tl-3xl")}>
        <section aria-label="Agents" className={cn("w-full shrink-0 overflow-y-auto p-4", !phone && "md:block md:w-88", reading && "hidden")}>
          <h3 className="px-3 pt-1 pb-3 text-2xl font-bold text-tone">{project.id}</h3>
          <ul className="grid grid-cols-1 gap-3">
            {project.leads.map((l) => (
              <li key={l.id}>
                <Row agent={l} lead state={stateOf(l)} open={l.id === agentId} onOpen={() => open(l.id)} />
                {l.workers.length > 0 && (
                  <ul className="mt-1 ml-[2.05rem] border-l-2 border-tone/35 pl-1.5">
                    {l.workers.map((w) => (
                      <li key={w.id}>
                        <Row agent={w} state={stateOf(w)} open={w.id === agentId} onOpen={() => open(w.id)} />
                      </li>
                    ))}
                  </ul>
                )}
              </li>
            ))}
          </ul>
        </section>

        <section aria-label={agent.name} className={cn("min-h-0 min-w-0 flex-1 flex-col rounded-t-3xl bg-background", !phone && "md:mt-3 md:rounded-3xl md:rounded-b-none xl:mr-0", reading ? "flex" : "hidden", small)}>
          <header className="flex items-center gap-3 px-4 pt-5 pb-3 sm:px-8">
            <Button variant="ghost" size="icon-lg" onClick={() => setReading(false)} aria-label="Back to the agents" className={cn(!phone && "md:hidden")}>
              <ArrowLeft />
            </Button>
            <Disc agent={agent} lead={agent === lead} state={state} />
            <div className="min-w-0">
              <h3 className="truncate text-xl font-bold">{agent.name}</h3>
              <p className="flex items-center gap-1.5 text-sm text-muted-foreground">
                {agent === lead ? "Lead" : "Worker"}
                <Mark cli={agent.cli} className="ml-1 size-3" /> {agent.model}
              </p>
            </div>
          </header>

          <div role="log" aria-label="Conversation" tabIndex={0} className={cn("relative flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-4 py-3 sm:px-8", focus, "focus-visible:ring-inset")}>
            {lines.map((l, i) => (
              <p
                key={`${agent.id}${i}`}
                className={cn("max-w-[60ch] leading-relaxed", l.from === "you" && "self-end rounded-2xl rounded-br-sm bg-mine px-4 py-2.5", i >= agent.lines.length && "motion-safe:animate-in motion-safe:duration-300 motion-safe:fade-in motion-safe:slide-in-from-bottom-2")}
              >
                {l.text}
              </p>
            ))}
            {agent.plan && state === "needs" && (
              <div className="max-w-[60ch] rounded-2xl bg-field p-5">
                <ol className="grid list-decimal gap-2 pl-5 leading-relaxed marker:text-muted-foreground">
                  {agent.plan.map((step) => (
                    <li key={step} className="pl-1">
                      {step}
                    </li>
                  ))}
                </ol>
                <Button onClick={approve} size="lg" className="mt-4 h-10 bg-need px-5 text-base font-semibold text-need-ink hover:bg-need-text">
                  Approve plan
                </Button>
              </div>
            )}
            <div ref={end} />
          </div>

          <form onSubmit={send} className="p-4 sm:px-8 sm:pb-6">
            <div className="flex items-end gap-2 rounded-2xl border border-input bg-field p-2 focus-within:border-foreground">
              <Textarea
                value={draft}
                onChange={(e) => setDraft(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
                    e.preventDefault()
                    send()
                  }
                }}
                aria-label={agent === lead ? "Message the lead" : "Message the worker"}
                placeholder={agent === lead ? "Message the lead" : "Message the worker"}
                rows={1}
                className="min-h-10 resize-none border-0 bg-transparent py-2 text-base shadow-none focus-visible:ring-0 md:text-base dark:bg-transparent"
              />
              <Button type="submit" size="icon-lg" aria-label="Send">
                <ArrowUp />
              </Button>
            </div>
          </form>
        </section>

        {!phone && <Overview lead={lead} stateOf={stateOf} />}
      </div>
    </div>
  )
}
