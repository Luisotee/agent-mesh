import { AnimatePresence, LazyMotion, domMax, useInView, useReducedMotion } from "motion/react"
import * as m from "motion/react-m"
import { type ReactNode, useEffect, useRef, useState } from "react"
import { AgentRow, type Job, LeadRow, Limits, Mine, PlanCard, Said, Tasks, Tree } from "@/app/parts"
import { CopyCommand } from "@/components/copy-command"
import { Logo } from "@/components/logo"
import { Button } from "@/components/ui/button"
import { COST, INSTALL, NEEDS, PERMISSIONS, RELAY, RELEASES, REPO, SYSTEMS, WEB_APP, doc } from "@/content"
import { cn } from "@/lib/utils"
import { EFFORTS_SOURCE, PLAN, TASKS, deepseekFree, deepseekGo } from "@/story"

interface Stage {
  id: string
  ground: string
  title: string
  text: string
  /** The chat is near black in the app; the lists beside it take the project's colour. */
  side?: boolean
  /** How much larger than in the app, where the card has room for it. */
  zoom?: string
  part: ReactNode
}

const [charge, cancel, calendar, help] = TASKS

const ROADS: Job[] = [
  { title: charge.title, word: "Building", doing: "Keeping one payment key across retries", at: 1 },
  { title: cancel.title, word: "Reviewing", doing: "Security review of #215", at: 2 },
  { title: calendar.title, word: "Checks", doing: "#216, checks running", at: 3 },
  { title: help.title, word: "Merged", doing: "#217 merged", at: 5 },
]

const STAGES: Stage[] = [
  {
    id: "ask",
    ground: "#ffd84d",
    title: "Say it like you would to a colleague",
    text: "Type it or dictate it. A lead agent reads your code, turns your message into separate tasks and asks before it starts.",
    part: (
      <>
        <Mine at="09:12">Some members get charged twice when their connection drops while booking. Find out why and fix it. The calendar is also hard to use on a phone, and people should be able to cancel from their email.</Mine>
        <Said at="09:14">
          <p>I'd make four tasks of this:</p>
          <ol className="grid list-decimal gap-1 pl-5 marker:text-app-muted">
            <li>Find and fix the double charge</li>
            <li>Let people cancel from their email</li>
            <li>Make the calendar work on phones</li>
            <li>Explain cancelling on the help page</li>
          </ol>
          <p>Shall I start?</p>
        </Said>
        <Mine at="09:15">Yes, go.</Mine>
      </>
    ),
  },
  {
    id: "pick",
    ground: "#cfe2ff",
    title: "Hard work gets a strong model, easy work a free one",
    text: "You don't choose. Each task goes to the cheapest model that is good enough for it, across the Claude Code, Antigravity and OpenCode plans you already have.",
    side: true,
    zoom: "lg:[zoom:1.45]",
    part: (
      <>
        <LeadRow now="Waiting on 4 workers" />
        <Tree>
          <AgentRow name={charge.title} word="Planning" model={charge.model} working />
          <AgentRow name={cancel.title} word="Building" model={cancel.model} working />
          <AgentRow name={calendar.title} word="Building" model={calendar.model} working />
          <AgentRow name={help.title} word="Building" model={help.model} working />
        </Tree>
      </>
    ),
  },
  {
    id: "plan",
    ground: "#ffb199",
    title: "The risky part shows you a plan first",
    text: "Nothing is edited until the plan gets a yes, from the lead or from you: you choose per project. Small tasks go straight to work.",
    part: <PlanCard why="The app sends the booking again when the connection drops, and each try counts as a new payment." steps={PLAN} />,
  },
  {
    id: "road",
    ground: "#c9f0e6",
    title: "Every task takes the same road to merged",
    text: "Plan, build, review, checks, merge. The tasks run side by side, each in its own copy of the repo, and you see where each one is.",
    side: true,
    zoom: "lg:[zoom:1.4]",
    part: <Tasks jobs={ROADS} />,
  },
  {
    id: "review",
    ground: "#d5c8ff",
    title: "The bigger the risk, the more eyes on it",
    text: "Money gets two reviewers in turn, a link that skips the login a security review, new help text none. They come from another vendor when one is at least as good at it.",
    side: true,
    zoom: "lg:[zoom:1.3]",
    part: (
      <Tree>
        <AgentRow name={charge.title} word="Reviewing" model={charge.model} working>
          <AgentRow small name={charge.reviews[0].name} word="Reviewed" model={charge.reviews[0].model} done />
          <AgentRow small name={charge.reviews[1].name} word="Reviewing" model={charge.reviews[1].model} working />
        </AgentRow>
        <AgentRow name={cancel.title} word="Reviewing" model={cancel.model} working>
          <AgentRow small name={cancel.reviews[0].name} word="Reviewing" model={cancel.reviews[0].model} working />
          <AgentRow small name={cancel.reviews[1].name} word="Reviewed" model={cancel.reviews[1].model} done />
        </AgentRow>
        <AgentRow name={calendar.title} word="Reviewing" model={calendar.model} working>
          <AgentRow small name={calendar.reviews[0].name} word="Reviewing" model={calendar.reviews[0].model} working />
        </AgentRow>
        <AgentRow name={help.title} word="Finished" model={help.model} done />
      </Tree>
    ),
  },
  {
    id: "limit",
    ground: "#ffc2dd",
    title: "One plan runs out and the work goes on",
    text: "The free model hit its daily limit, so the calendar moved to the next one and kept its conversation. Nothing new starts on a plan that is 90% used, and quota about to expire is spent first.",
    side: true,
    part: (
      <>
        <Limits
          plans={[
            { cli: "claude", name: "Claude", windows: [[42, "13:10"], [31, "29 Dec"], null] },
            { cli: "antigravity", name: "agy", windows: [null, [64, "28 Dec"], null] },
            { cli: "opencode", name: "OpenCode Go", windows: [[12, "14:30"], [27, "28 Dec"], [38, "10 Jan"]] },
          ]}
          held={{ model: deepseekFree, until: "21:00" }}
        />
        <div className="mt-4 rounded-xl bg-black/28 py-1 [&_.absolute.border-b]:hidden [&_li]:pl-1">
          <Tree>
            <AgentRow name={calendar.title} word="Building" model={deepseekGo} working />
          </Tree>
        </div>
      </>
    ),
  },
  {
    id: "report",
    ground: "#b9ec93",
    title: "You read one report",
    text: "What was wrong, what changed, what the reviews caught, and what is left for you.",
    part: (
      <Said at="11:48">
        <p>All four are merged.</p>
        <p>A dropped connection made the app pay again. Each booking now pays once, however often it retries.</p>
        <p>The second reviewer saw that closing the app lost the payment key. That is fixed too.</p>
        <p>
          <strong>For you:</strong> 14 members were charged twice. The list is in #214, and the refunds are yours to make.
        </p>
      </Said>
    ),
  },
]

/** One part of the app on its own piece of the window. `moving` is the pinned one, which changes with the stage. */
function Card({ stage, moving }: { stage: Stage; moving?: boolean }) {
  const ground = cn("rounded-[1.75rem] transition-colors duration-350 ease-out", stage.side ? "bg-app-tint" : "bg-app-bg")
  const part = cn("grid grid-cols-1 p-4 font-app text-app-fg sm:p-6", stage.zoom ?? "lg:[zoom:1.2]")
  if (!moving) {
    return (
      <div className={ground}>
        <div className={part}>{stage.part}</div>
      </div>
    )
  }
  return (
    <div className="relative w-full">
      <m.div layout transition={{ duration: 0.35, ease: [0.23, 1, 0.32, 1] }} style={{ borderRadius: 28 }} className={cn("absolute inset-0", ground)} />
      <AnimatePresence mode="popLayout" initial={false}>
        <m.div
          key={stage.id}
          initial={{ opacity: 0, transform: "translateY(20px)" }}
          animate={{ opacity: 1, transform: "translateY(0px)" }}
          exit={{ opacity: 0, transform: "translateY(-12px)", transition: { duration: 0.12 } }}
          transition={{ duration: 0.35, ease: [0.23, 1, 0.32, 1] }}
          className="relative"
        >
          <div className={part}>{stage.part}</div>
        </m.div>
      </AnimatePresence>
    </div>
  )
}

function Step({ stage, onEnter }: { stage: Stage; onEnter: () => void }) {
  const ref = useRef<HTMLElement>(null)
  const here = useInView(ref, { margin: "-50% 0px -50% 0px" })
  useEffect(() => {
    if (here) onEnter()
  }, [here])
  return (
    // Without the pinned card (narrow, or reduced motion) each stage has its own colour and its own card.
    <section
      ref={ref}
      style={{ "--ground": stage.ground } as React.CSSProperties}
      className="flex flex-col justify-center gap-9 px-4 py-16 max-lg:bg-(--ground) motion-reduce:bg-(--ground) sm:px-10 lg:min-h-svh lg:pl-[max(4rem,calc(50vw-40rem))] lg:motion-safe:w-[46vw]"
    >
      <div className="max-w-[32rem] max-sm:px-1">
        <h2 className="text-[2rem] leading-[1.1] font-bold tracking-tight text-balance sm:text-5xl">{stage.title}</h2>
        <p className="mt-5 text-lg leading-relaxed sm:text-xl">{stage.text}</p>
      </div>
      <div className="max-w-xl lg:motion-safe:hidden">
        <Card stage={stage} />
      </div>
    </section>
  )
}

const link = "rounded-xs underline underline-offset-4 outline-offset-4 focus-visible:outline-2"

export function TaskPage() {
  const [at, setAt] = useState(0)
  return (
    <LazyMotion features={domMax} strict>
      <div className="flex min-h-svh flex-col">
        <header className="mx-auto flex w-full max-w-[84rem] items-center justify-between px-5 py-5 sm:px-10">
          <Logo className="text-lg" />
          <Button asChild variant="ghost" className="text-base">
            <a href={REPO}>GitHub</a>
          </Button>
        </header>
        <div className="mx-auto flex w-full max-w-[84rem] flex-1 flex-col justify-center gap-9 px-5 pt-6 pb-12 sm:px-10 lg:gap-12">
          <h1 className="max-w-[15ch] text-[2.75rem] leading-[1.04] font-bold tracking-[-0.035em] sm:text-7xl xl:text-[6.25rem]">
            <Typed text="Some members get charged twice. Find out why and fix it." />
          </h1>
          <div className="flex flex-col justify-between gap-7 lg:flex-row lg:items-end">
            <p className="max-w-[56ch] text-lg leading-relaxed sm:text-xl">
              <strong className="mb-3 block text-2xl font-bold tracking-tight sm:text-3xl">Write that, and get back a reviewed fix.</strong>
              agent-mesh picks the right model for each part, has the work planned, built and reviewed, and comes back with one report. It runs on the
              coding plans you already pay for.
            </p>
            <div className="flex shrink-0 flex-wrap gap-2.5">
              <Button asChild size="lg" className="h-12 rounded-full px-6 text-lg">
                <a href="#install">Install</a>
              </Button>
              <Button asChild size="lg" variant="secondary" className="h-12 rounded-full bg-muted px-6 text-lg">
                <a href={WEB_APP}>Open in the browser</a>
              </Button>
            </div>
          </div>
        </div>
      </div>

      <main>
        <div className="relative transition-[background-color] duration-500 ease-out lg:motion-safe:bg-(--ground)" style={{ "--ground": STAGES[at].ground } as React.CSSProperties}>
          <div aria-hidden className="pointer-events-none absolute inset-y-0 right-[max(4rem,calc(50vw-40rem))] hidden w-[min(42vw,37rem)] lg:motion-safe:block">
            <div className="sticky top-0 flex h-svh items-center">
              <Card stage={STAGES[at]} moving />
            </div>
          </div>
          {STAGES.map((s, i) => (
            <Step key={s.id} stage={s} onEnter={() => setAt(i)} />
          ))}
        </div>

        <section className="mx-auto max-w-[84rem] px-5 py-20 sm:px-10 sm:py-32">
          <h2 className="max-w-[20ch] text-4xl leading-[1.05] font-bold tracking-tight text-balance sm:text-6xl">The choice of model rests on evidence</h2>
          <div className="mt-12 grid gap-12 lg:grid-cols-2 lg:gap-20">
            <div>
              <h3 className="text-3xl font-bold tracking-tight sm:text-4xl">A quarter cheaper, same result</h3>
              <p className="mt-5 max-w-[48ch] text-lg leading-relaxed sm:text-xl">
                Opus 5.6 solves 56% of FrontierCode 2.0 at medium effort and at high effort, but medium costs $1.35 a task and high costs $1.82. So it plans at medium.{" "}
                <a href={EFFORTS_SOURCE} className={link}>
                  Anthropic's figures
                </a>
              </p>
            </div>
            <div>
              <h3 className="text-3xl font-bold tracking-tight sm:text-4xl">Reasons you can check</h3>
              <p className="mt-5 max-w-[48ch] text-lg leading-relaxed sm:text-xl">
                agent-mesh keeps ratings for 39 models and 12 kinds of work. Each rating says what it rests on: a benchmark, reports from people who use the model, our own
                reviews, or a judgement drawn from those. You can read the list, and overrule it.{" "}
                <a href={doc("model-routing.md")} className={link}>
                  See the reasons
                </a>
              </p>
            </div>
          </div>
        </section>

        <section id="install" className="bg-foreground text-white [--ring:#fff]">
          <div className="mx-auto max-w-[84rem] px-5 py-20 sm:px-10 sm:py-28">
            <h2 className="text-4xl font-bold tracking-tight sm:text-6xl">Install agent-mesh</h2>
            <CopyCommand command={INSTALL} className="mt-9 max-w-3xl bg-white/12" />
            <p className="mt-5 max-w-[60ch] text-lg leading-relaxed">
              {NEEDS} Without Go, take a signed build from the{" "}
              <a href={RELEASES} className={link}>
                latest release
              </a>
              .
            </p>
            <div className="mt-16 grid gap-x-20 gap-y-6 border-t border-white/25 pt-10 leading-relaxed text-white/85 lg:grid-cols-2">
              {[PERMISSIONS, COST, RELAY, SYSTEMS].map((t) => (
                <p key={t}>{t}</p>
              ))}
            </div>
            <p className="mt-14 flex flex-wrap gap-x-8 gap-y-3">
              <span>Free under the Apache License 2.0</span>
              <a href={doc("guide.md")} className={link}>
                User guide
              </a>
              <a href={doc("compare.md")} className={link}>
                How it compares
              </a>
            </p>
          </div>
        </section>
      </main>
    </LazyMotion>
  )
}

/** The sentence, typed once when the page opens. Its full size is held from the start, and it is whole without a script. */
function Typed({ text }: { text: string }) {
  const [shown, setShown] = useState(text.length)
  const still = useReducedMotion()
  useEffect(() => {
    if (still || scrollY > 0) return
    let n = 0
    setShown(n)
    const timer = setInterval(() => {
      setShown(++n)
      if (n >= text.length) clearInterval(timer)
    }, 28)
    return () => clearInterval(timer)
  }, [text, still])
  return (
    <>
      <span className="sr-only">{text}</span>
      <span aria-hidden>
        {text.slice(0, shown)}
        <span className="relative">
          {"\u2060"}
          <span className="absolute top-[0.08em] left-[0.06em] h-[0.95em] w-[0.09em] bg-foreground motion-safe:animate-caret-blink" />
        </span>
        <span className="opacity-0">{text.slice(shown)}</span>
      </span>
    </>
  )
}
