import { BookOpenCheck, Coins, Gauge, GitPullRequest, Layers, type LucideIcon, Route } from "lucide-react"
import { useInView } from "motion/react"
import { type CSSProperties, type ReactNode, useEffect, useRef, useState } from "react"
import { AgentRow, Composer, type Job, Limits, PlanCard, Tasks, Tree } from "@/app/parts"
import { CopyCommand } from "@/components/copy-command"
import { Logo } from "@/components/logo"
import { type Cli, Mark } from "@/components/marks"
import { Button } from "@/components/ui/button"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { COST, INSTALL, NEEDS, PERMISSIONS, RELAY, RELEASES, REPO, SYSTEMS, WEB_APP, doc } from "@/content"
import { cn } from "@/lib/utils"
import { EFFORTS, EFFORTS_SOURCE, MESSAGE, PLAN, TASKS, type TaskId, deepseekFree } from "@/story"

const link = "rounded-xs underline underline-offset-4 outline-offset-4 focus-visible:outline-2"

/** The story's four tasks, one of them open. */
function Pick({ at, onPick, label }: { at: TaskId; onPick: (id: TaskId) => void; label: string }) {
  return (
    <ToggleGroup type="single" value={at} onValueChange={(v) => v && onPick(v as TaskId)} aria-label={label} spacing={2} className="flex-wrap">
      {TASKS.map((t) => (
        <ToggleGroupItem key={t.id} value={t.id} className="h-11 cursor-pointer rounded-xl bg-white/8 px-4 text-base font-semibold hover:bg-white/15 hover:text-foreground data-[state=on]:bg-tone data-[state=on]:text-ink">
          {t.title}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  )
}

/** A piece of the app's window, on the colour it has there. */
function Piece({ children, dark, zoom = "lg:[zoom:1.3]", className }: { children: ReactNode; dark?: boolean; zoom?: string; className?: string }) {
  return (
    <div className={cn("w-full rounded-3xl", dark ? "bg-app-bg" : "bg-black/25", className)}>
      <div className={cn("p-4 font-app text-app-fg sm:p-6", zoom)}>{children}</div>
    </div>
  )
}

function Models() {
  const [id, setId] = useState<TaskId>("charge")
  const t = TASKS.find((x) => x.id === id)!
  return (
    <>
      <Pick at={id} onPick={setId} label="Task" />
      <div className="mt-6 grid grid-cols-1 items-center gap-x-14 gap-y-6 lg:grid-cols-[1.15fr_1fr]">
        <Piece zoom="lg:[zoom:1.8]">
          <div className="[&_li]:pl-0 [&_li>span]:hidden">
            <Tree>
              <AgentRow name={t.title} word={id === "charge" ? "Planning" : "Building"} model={t.model} working />
            </Tree>
          </div>
        </Piece>
        <p aria-live="polite" className="max-w-[38ch] text-xl leading-relaxed sm:min-h-24">
          {t.pick}
        </p>
      </div>
    </>
  )
}

function Reviews() {
  const [id, setId] = useState<TaskId>("charge")
  const t = TASKS.find((x) => x.id === id)!
  return (
    <>
      <Pick at={id} onPick={setId} label="Pull request" />
      <div className="mt-6 grid grid-cols-1 items-center gap-x-14 gap-y-6 lg:min-h-72 lg:grid-cols-[1.15fr_1fr]">
        <Piece>
          <div className="[&>ul>li]:pl-0 [&>ul>li>span]:hidden">
            <Tree>
              <AgentRow name={t.title} word={t.reviews.length ? "Reviewing" : "Finished"} model={t.model} working={t.reviews.length > 0} done={!t.reviews.length}>
                {t.reviews.map((r, i) => {
                  const over = i < t.reviews.length - 1
                  return <AgentRow key={r.name} small name={r.name} word={over ? "Reviewed" : "Reviewing"} model={r.model} done={over} working={!over} />
                })}
              </AgentRow>
            </Tree>
          </div>
        </Piece>
        <div aria-live="polite" className="max-w-[38ch]">
          <p className="text-2xl font-bold text-tone">{t.kind}</p>
          <p className="mt-2 text-xl leading-relaxed">{t.check}</p>
        </div>
      </div>
    </>
  )
}

function Evidence() {
  return (
    <figure>
      <div className="grid gap-4 rounded-3xl bg-black/25 p-5 sm:p-9">
        {EFFORTS.map((e) => {
          const on = e.effort === "Medium"
          return (
            <div key={e.effort} className={cn("grid grid-cols-[5.5rem_1fr_4rem] items-center gap-3 text-base sm:grid-cols-[8rem_1fr_6rem] sm:gap-5 sm:text-xl", on ? "font-bold text-tone" : "text-foreground/80")}>
              <span>{e.effort}</span>
              <span className="flex items-center gap-3">
                <span className={cn("h-7 rounded-md", on ? "bg-tone" : "bg-white/25")} style={{ width: `${(e.cost / 12.68) * 100}%` }} />
              </span>
              <span className="text-right tabular-nums">${e.cost.toFixed(2)}</span>
            </div>
          )
        })}
      </div>
      <figcaption className="mt-5 max-w-[70ch] text-lg leading-relaxed text-foreground/85">
        What one task costs Opus 5.6 at each effort. It solves 56 to 58% of them at every level, so it plans at medium. FrontierCode 2.0,{" "}
        <a href={EFFORTS_SOURCE} className={link}>
          Anthropic's figures
        </a>
        .
      </figcaption>
    </figure>
  )
}

const jobs = (approved: boolean): Job[] => [
  approved
    ? { title: "Double charge", word: "Building", doing: "Keeping one payment key across retries", at: 1 }
    : { title: "Double charge", word: "Waiting for you", doing: "Plan to approve", at: 0, needs: true },
]

function Workflow() {
  const [approved, setApproved] = useState(false)
  const after = useRef<HTMLParagraphElement>(null)
  useEffect(() => {
    // The button that was pressed is gone.
    if (approved) after.current?.focus({ preventScroll: true })
  }, [approved])
  return (
    <div className="grid grid-cols-1 items-start gap-6 lg:grid-cols-[1.25fr_1fr]">
      <Piece dark>
        <div className="grid *:[grid-area:1/1]">
          {/* It keeps its room, so that the page does not jump. */}
          <div className={cn(approved && "invisible")}>
            <PlanCard why="The app sends the booking again when the connection drops, and each try counts as a new payment." steps={PLAN} onApprove={() => setApproved(true)} />
          </div>
          {approved && (
            <p ref={after} tabIndex={-1} className="self-center px-6 text-center text-[17px] leading-7 outline-none">
              Approved. The same agent builds it now, with everything it learned while planning.
            </p>
          )}
        </div>
      </Piece>
      <div>
        <Piece>
          <Tasks jobs={jobs(approved)} />
        </Piece>
        <p className="mt-5 text-lg leading-relaxed sm:px-2">Five steps for every task: plan, build, review, checks, merge. Small ones skip the plan.</p>
      </div>
    </div>
  )
}

const CLIS: [Cli, string, string][] = [
  ["claude", "Claude Code", "leads, plans the double charge and does the security review"],
  ["antigravity", "Antigravity", "gives the double charge its second review"],
  ["opencode", "OpenCode", "builds the other three on free models"],
]

function Plans() {
  return (
    <ul className="grid gap-3">
      {CLIS.map(([cli, name, does]) => (
        <li key={cli} className="grid items-center gap-x-6 gap-y-1 rounded-3xl bg-black/25 px-6 py-6 sm:grid-cols-[2.5rem_14rem_1fr] sm:px-9 sm:py-8">
          <Mark cli={cli} colored className="size-9 max-sm:mb-2" />
          <span className="text-2xl font-bold sm:text-3xl">{name}</span>
          <span className="text-lg text-foreground/85 sm:text-xl">{does}</span>
        </li>
      ))}
    </ul>
  )
}

interface Room {
  id: string
  name: string
  icon: LucideIcon
  tone: string
  tint: string
  title: string
  text: string
  body: ReactNode
}

const ROOMS: Room[] = [
  {
    id: "models",
    name: "Models",
    icon: Route,
    tone: "#54dcc4",
    tint: "#113d3a",
    title: "Each task gets a model that fits it",
    text: "The cheapest one that is good enough. Pick a task to see who got it and why.",
    body: <Models />,
  },
  {
    id: "evidence",
    name: "Evidence",
    icon: BookOpenCheck,
    tone: "#8fa8ff",
    tint: "#252e61",
    title: "More money often buys nothing",
    text: "So the choice rests on published tests and our own reviews. Every rating says what is behind it, even when that is only a judgement.",
    body: <Evidence />,
  },
  {
    id: "reviews",
    name: "Reviews",
    icon: GitPullRequest,
    tone: "#b99bff",
    tint: "#2e2650",
    title: "A risky change gets more reviewers",
    text: "And a small one gets fewer. The reviewer comes from another vendor when one is at least as good at it.",
    body: <Reviews />,
  },
  {
    id: "workflow",
    name: "Workflow",
    icon: Layers,
    tone: "#ff86c3",
    tint: "#44203a",
    title: "Nothing risky is built before the plan gets a yes",
    text: "From the lead or from you. Try it: approve this one.",
    body: <Workflow />,
  },
  {
    id: "plans",
    name: "Plans",
    icon: Coins,
    tone: "#b9d96a",
    tint: "#323d1a",
    title: "The subscriptions you have work as one team",
    text: "One is enough to start. With more, each does what it is best at, on your own login.",
    body: <Plans />,
  },
  {
    id: "limits",
    name: "Limits",
    icon: Gauge,
    tone: "#6fd3ff",
    tint: "#15394d",
    title: "A plan runs out and the work goes on",
    text: "A stopped agent moves to the next model that fits. Nothing new starts on a plan that is 90% used, and quota about to expire is spent first.",
    body: (
      <Piece className="max-w-4xl">
        <Limits
          plans={[
            { cli: "claude", name: "Claude", windows: [[42, "13:10"], [31, "29 Dec"], null] },
            { cli: "antigravity", name: "agy", windows: [null, [93, "28 Dec"], null] },
            { cli: "opencode", name: "OpenCode Go", windows: [[12, "14:30"], [27, "28 Dec"], [38, "10 Jan"]] },
          ]}
          held={{ model: deepseekFree, until: "21:00" }}
        />
      </Piece>
    ),
  },
]

function RoomSection({ room, onEnter }: { room: Room; onEnter: () => void }) {
  const ref = useRef<HTMLElement>(null)
  const here = useInView(ref, { margin: "-50% 0px -50% 0px" })
  useEffect(() => {
    if (here) onEnter()
  }, [here])
  return (
    <section ref={ref} id={room.id} style={{ "--tone": room.tone } as CSSProperties} className="flex scroll-mt-24 flex-col justify-center px-4 py-16 sm:px-10 md:min-h-svh md:scroll-mt-0 lg:px-20">
      <div className="w-full max-w-6xl">
        <h2 className="max-w-[22ch] text-[2rem] leading-[1.08] font-bold tracking-tight text-balance text-tone sm:text-5xl lg:text-6xl">{room.title}</h2>
        <p className="mt-4 max-w-[60ch] text-lg leading-relaxed sm:text-xl">{room.text}</p>
        <div className="mt-9">{room.body}</div>
      </div>
    </section>
  )
}

export function RailPage() {
  const [at, setAt] = useState(0)
  const open = ROOMS[at]
  return (
    <>
      <div className="flex min-h-svh flex-col">
        <header className="flex items-center justify-between px-5 py-4">
          <Logo className="text-lg" />
          <Button asChild variant="ghost" className="text-base">
            <a href={REPO}>GitHub</a>
          </Button>
        </header>
        <div className="mx-auto flex w-full max-w-5xl flex-1 flex-col justify-center gap-10 px-4 pt-4 pb-16 sm:px-10">
          <div>
            <h1 className="text-[2.6rem] leading-[1.04] font-extrabold tracking-[-0.03em] text-balance sm:text-6xl lg:text-7xl">Describe the work. The right agents do it.</h1>
            <p className="mt-6 max-w-[58ch] text-lg leading-relaxed text-foreground/85 sm:text-xl">
              agent-mesh gives each part to a model that fits it, has risky changes reviewed harder, and stays inside the coding plans you already pay for.
            </p>
            <div className="mt-8 flex flex-wrap gap-2.5">
              <Button asChild size="lg" className="h-12 px-6 text-lg font-semibold">
                <a href="#install">Install</a>
              </Button>
              <Button asChild size="lg" variant="secondary" className="h-12 px-6 text-lg font-semibold">
                <a href={WEB_APP}>Open in the browser</a>
              </Button>
            </div>
          </div>
          <div className="font-app text-app-fg lg:[zoom:1.25]">
            <Composer>{MESSAGE}</Composer>
          </div>
        </div>
      </div>

      <main style={{ "--tint": open.tint } as CSSProperties} className="md:flex">
        <nav aria-label="What it does" className="sticky top-0 z-10 flex shrink-0 gap-1 bg-background p-1.5 md:h-svh md:w-28 md:flex-col md:justify-center md:gap-2 md:p-2">
          {ROOMS.map((r, i) => (
            <a
              key={r.id}
              href={`#${r.id}`}
              aria-current={i === at || undefined}
              style={{ "--tone": r.tone, "--room": r.tint } as CSSProperties}
              className={cn(
                "flex min-w-0 flex-1 flex-col items-center gap-1.5 rounded-2xl py-2 text-[0.6875rem] font-semibold outline-none focus-visible:ring-2 focus-visible:ring-foreground md:flex-none md:gap-2 md:py-3 md:text-sm",
                i === at ? "bg-(--room) text-tone" : "text-muted-foreground hover:text-foreground",
              )}
            >
              <span className="grid size-9 place-items-center rounded-xl bg-tone text-ink md:size-12 md:rounded-2xl">
                <r.icon aria-hidden className="size-5 md:size-6" />
              </span>
              {r.name}
            </a>
          ))}
        </nav>
        <div className="min-w-0 flex-1 bg-tint transition-colors duration-500 ease-out md:rounded-l-3xl">
          {ROOMS.map((r, i) => (
            <RoomSection key={r.id} room={r} onEnter={() => setAt(i)} />
          ))}
        </div>
      </main>

      <section id="install" className="px-5 py-20 sm:px-10 md:pl-48 lg:py-28">
        <h2 className="text-4xl font-bold tracking-tight sm:text-6xl">Install agent-mesh</h2>
        <CopyCommand command={INSTALL} className="mt-8 max-w-3xl bg-white/10" />
        <p className="mt-5 max-w-[62ch] text-lg leading-relaxed">
          {NEEDS} Without Go, take a signed build from the{" "}
          <a className={link} href={RELEASES}>
            latest release
          </a>
          .
        </p>
        <h3 className="mt-14 text-xl font-bold">Know this first</h3>
        <ul className="mt-4 grid max-w-6xl gap-x-14 gap-y-5 leading-relaxed text-foreground/85 lg:grid-cols-2">
          {[PERMISSIONS, COST, RELAY, SYSTEMS].map((t) => (
            <li key={t}>{t}</li>
          ))}
        </ul>
        <p className="mt-14 flex flex-wrap gap-x-8 gap-y-3 text-muted-foreground">
          <span>Free under the Apache License 2.0</span>
          <a className={link} href={doc("model-routing.md")}>
            How models are rated
          </a>
          <a className={link} href={doc("compare.md")}>
            How it compares
          </a>
        </p>
      </section>
    </>
  )
}
