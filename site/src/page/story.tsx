import { AnimatePresence, LazyMotion, domMax, useInView, useReducedMotion } from "motion/react"
import * as m from "motion/react-m"
import { type ReactNode, useEffect, useRef, useState } from "react"
import { AgentRow, type Job, LeadRow, Limits, Mine, PlanCard, Ran, Said, Tasks, Tree } from "@/app/parts"
import { Button } from "@/components/ui/button"
import { WEB_APP } from "@/content"
import { cn } from "@/lib/utils"
import { PLAN, TASKS, ember, flash, sonnet, terra } from "@/facts"

interface Stage {
  id: string
  ground: string
  /** The first stage has none: the headline stands there. */
  title?: string
  text?: string
  /** The chat is near black in the app; the lists beside it take the project's colour. */
  side?: boolean
  /** How much larger than in the app, where the card has room for it. */
  zoom?: string
  part: ReactNode
}

const { charge, retry, calendar, cancel } = TASKS

const ROADS: Job[] = [
  { title: charge.title, word: "Merged", doing: "#214 merged", at: 5 },
  { title: cancel.title, word: "Checks", doing: "#215, checks running", at: 3 },
  { title: retry.title, word: "Reviewing", doing: "Review of #88", at: 2 },
  { title: calendar.title, word: "Building", doing: "Bigger buttons on small screens", at: 1 },
]

const STAGES: Stage[] = [
  {
    id: "ask",
    ground: "#ffffff",
    zoom: "lg:[zoom:1.25]",
    part: (
      <>
        <Mine at="09:12">
          Some members get charged twice when their connection drops while booking. Find out why and fix it. The calendar is also hard to use on a phone, and people should be able to cancel from their
          email.
        </Mine>
        <Said at="09:13">
          <p>This touches two repos: the site sends the booking and the API takes the payment.</p>
          <p>I'll look at the server's log first, then split the work.</p>
        </Said>
      </>
    ),
  },
  {
    id: "server",
    ground: "#ffd84d",
    title: "It looks on your server itself",
    text: "Your servers, notes and keys are in one store, shared by the machines you own. An agent uses a key by its name and never sees it.",
    zoom: "lg:[zoom:1.25]",
    part: (
      <>
        <Ran summary="Ran 2 commands" commands={["mesh ssh --host courtside -- journalctl -u api --since -7d", "mesh secret run payments-read -- /usr/local/bin/charges --twice"]} />
        <Said at="09:16">
          <p>Found it. When the connection drops, the site sends the booking again and the API charges again.</p>
          <p>It happened to 14 members this week.</p>
        </Said>
      </>
    ),
  },
  {
    id: "team",
    ground: "#cfe2ff",
    title: "One lead, every repo it takes",
    text: "Put your repos in a super project, and one lead splits the work between them. Each agent works inside its own repo, by that repo's rules.",
    side: true,
    zoom: "lg:[zoom:1.5]",
    part: <Team />,
  },
  {
    id: "pick",
    ground: "#b9ec93",
    title: "Hard work gets a strong model, easy work a cheaper one",
    text: "You don't choose. Each task goes to the cheapest model rated good enough for it, across the plans you already pay for.",
    side: true,
    zoom: "lg:[zoom:1.5]",
    part: <Team models />,
  },
  {
    id: "plan",
    ground: "#ffb199",
    title: "The risky part shows you a plan first",
    text: "Nothing is edited until the plan gets a yes, from the lead or from you: you choose per project. Small tasks go straight to work.",
    part: <PlanCard why="A booking that is sent twice is paid twice, because the API can't tell a second try from a new booking." steps={PLAN} />,
  },
  {
    id: "review",
    ground: "#d5c8ff",
    title: "The bigger the risk, the more eyes on it",
    text: "Money gets two reviewers in turn, a link that skips the login a security review, a typo none. They come from another vendor when one is at least as good at it.",
    side: true,
    zoom: "lg:[zoom:1.45]",
    part: (
      <Tree>
        <AgentRow name={charge.title} doing="Waiting" repo={charge.repo} model={charge.model}>
          <AgentRow small name="First review" doing="Reviewed" repo={charge.repo} model={ember} />
          <AgentRow small name="Second review" doing="Reviewing" repo={charge.repo} model={sonnet} />
        </AgentRow>
        <AgentRow name={cancel.title} doing="Waiting" repo={cancel.repo} model={cancel.model}>
          <AgentRow small name="Security review" doing="Reviewing" repo={cancel.repo} model={sonnet} />
        </AgentRow>
      </Tree>
    ),
  },
  {
    id: "limit",
    ground: "#ffc2dd",
    title: "One plan runs out and the work goes on",
    text: "Codex hit its five-hour limit, so an agent on OpenCode Go took over the calendar from its last commit. You decide how much of each plan stays free for you.",
    side: true,
    part: (
      <>
        <Limits
          plans={[
            { cli: "claude", name: "Claude", windows: [[42, "13:10"], [31, "29 Dec"], null] },
            { cli: "other", name: "Codex", windows: [[100, "13:40"], [58, "30 Dec"], null] },
            { cli: "antigravity", name: "agy", windows: [null, [64, "28 Dec"], null] },
            { cli: "opencode", name: "OpenCode Go", windows: [[12, "14:30"], [27, "28 Dec"], [38, "10 Jan"]] },
            { cli: "xai", name: "Grok Build", windows: [null, [22, "29 Dec"], null] },
          ]}
          held={{ model: terra, until: "13:40" }}
        />
        <div className="mt-4 rounded-xl bg-black/28 py-1 [&_.absolute.border-b]:hidden [&_li]:pl-1">
          <Tree>
            <AgentRow name={calendar.title} doing="Building" repo={calendar.repo} model={flash} />
          </Tree>
        </div>
      </>
    ),
  },
  {
    id: "road",
    ground: "#c9f0e6",
    title: "Every task takes the same road to merged",
    text: "Plan, build, review, checks, merge. The tasks run side by side, each in its own copy of the repo.",
    side: true,
    zoom: "lg:[zoom:1.4]",
    part: <Tasks jobs={ROADS} />,
  },
  {
    id: "report",
    ground: "#a8e6ff",
    title: "You read one report",
    text: "What was wrong, what changed, what the reviews caught, and what is left for you.",
    zoom: "lg:[zoom:1.25]",
    part: (
      <Said at="11:48">
        <p>All four are merged, the API first.</p>
        <p>A booking that is sent twice is now paid once.</p>
        <p>The second reviewer saw that closing the tab lost the payment key. That is fixed too.</p>
        <p>
          <strong>For you:</strong> 14 members were charged twice. The list is in #214, and the refunds are yours to make.
        </p>
      </Said>
    ),
  },
]

/** The lead and its four agents, with each one's repo or its model. */
function Team({ models }: { models?: boolean }) {
  return (
    <>
      <LeadRow now="Waiting on 4 agents" />
      <Tree>
        {[charge, retry, calendar, cancel].map((t) => (
          <AgentRow key={t.title} name={t.title} doing={t === charge ? "Planning" : "Building"} repo={t.repo} model={models ? t.model : undefined} />
        ))}
      </Tree>
    </>
  )
}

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
      className={cn(
        "flex flex-col justify-center gap-9 px-4 py-16 max-lg:bg-(--ground) motion-reduce:bg-(--ground) sm:px-10 lg:min-h-svh lg:pl-[max(4rem,calc(50vw-40rem))] lg:motion-safe:w-[50vw]",
        !stage.title && "pt-24 lg:pt-20",
      )}
    >
      {stage.title ? (
        <div className="max-w-[32rem] max-sm:px-1">
          <h2 className="text-[2rem] leading-[1.1] font-bold tracking-tight text-balance sm:text-5xl">{stage.title}</h2>
          <p className="mt-5 text-lg leading-relaxed sm:text-xl">{stage.text}</p>
        </div>
      ) : (
        <Opening />
      )}
      <div className="max-w-xl lg:motion-safe:hidden">
        <Card stage={stage} />
      </div>
    </section>
  )
}

function Opening() {
  return (
    <div className="max-w-[36rem] max-sm:px-1">
      <h1 className="text-[2.6rem] leading-[1.05] font-bold tracking-[-0.03em] sm:text-6xl xl:text-[4.25rem]">
        <Typed text="Some members get charged twice. Find out why and fix it." />
      </h1>
      <p className="mt-7 text-xl leading-snug font-bold tracking-tight sm:text-2xl">Write that, and get back a reviewed fix.</p>
      <p className="mt-3 text-lg leading-relaxed sm:text-xl">agent-mesh runs the coding agents you already pay for as one team: it picks the model for each task, and has the work built and reviewed.</p>
      <div className="mt-8 flex flex-wrap gap-2.5">
        <Button asChild size="lg" className="h-12 rounded-full px-6 text-lg">
          <a href="#install">Install</a>
        </Button>
        <Button asChild size="lg" variant="secondary" className="h-12 rounded-full bg-muted px-6 text-lg">
          <a href={WEB_APP}>Open in the browser</a>
        </Button>
      </div>
    </div>
  )
}

/** One message followed to its report. The card stays in place and shows the part of the app the text is about. */
export function Story() {
  const [at, setAt] = useState(0)
  return (
    <LazyMotion features={domMax} strict>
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
