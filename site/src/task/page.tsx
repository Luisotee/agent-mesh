import { Check, CornerDownRight, GitMerge, GitPullRequest } from "lucide-react"
import { AnimatePresence, LazyMotion, domAnimation, useInView } from "motion/react"
import * as m from "motion/react-m"
import { type ReactNode, useEffect, useRef, useState } from "react"
import { CopyCommand } from "@/components/copy-command"
import { Logo } from "@/components/logo"
import { type Cli, Mark } from "@/components/marks"
import { Button } from "@/components/ui/button"
import { COST, INSTALL, NEEDS, PERMISSIONS, RELAY, RELEASES, REPO, SYSTEMS, WEB_APP, doc } from "@/content"
import { cn } from "@/lib/utils"

interface Stage {
  id: string
  ground: string
  title: string
  text: string
  status: string
  cli: Cli
  who: string
  body: ReactNode
}

function Code({ children }: { children: ReactNode }) {
  return <code className="font-mono text-[0.9em]">{children}</code>
}

const DIFF = [
  [" ", "  id: product.id,"],
  [" ", "  name: product.name,"],
  [" ", "  stock: product.stock,"],
  ["+", "  restockedAt: nextDelivery(product),"],
] as const

const PLAN = ["Read the next delivery date from the stock table.", "Add restockedAt to GET /products/:id, null when no delivery is planned.", "Describe the field in the API docs."]

function Plan({ approved }: { approved?: boolean }) {
  return (
    <>
      <ol className="grid list-decimal gap-3 pl-6 text-lg leading-snug marker:text-muted-foreground">
        {PLAN.map((p) => (
          <li key={p} className="pl-1">
            {p}
          </li>
        ))}
      </ol>
      <p className={cn("mt-8 inline-flex items-center gap-2 rounded-full px-5 py-2.5 text-lg font-semibold", approved ? "bg-foreground text-white" : "bg-muted")}>
        {approved && <Check aria-hidden className="size-5" strokeWidth={3} />}
        {approved ? "Approved" : "Waiting for a yes"}
      </p>
    </>
  )
}

const STAGES: Stage[] = [
  {
    id: "plan",
    ground: "#cfe2ff",
    title: "An agent starts inside shop-api and writes a plan",
    text: "It gets its own worktree and loads that repo's rules, skills and hooks. It reads the code first. Until the plan is approved, it edits nothing.",
    status: "Planning",
    cli: "claude",
    who: "Claude Code, in shop-api",
    body: <Plan />,
  },
  {
    id: "approve",
    ground: "#ffd84d",
    title: "The plan gets a yes",
    text: "Your lead agent reads it and approves, or sends it back. If you would rather decide yourself, plans wait for you on the desktop, in the browser or on your phone. Small tasks skip this step.",
    status: "Plan approved",
    cli: "claude",
    who: "Claude Code, in shop-api",
    body: <Plan approved />,
  },
  {
    id: "build",
    ground: "#ffb199",
    title: "It builds, and you carry on",
    text: "The same conversation does the work, so what it learned while planning is kept. It runs the repo's checks and opens a pull request. You can open its terminal at any moment and type.",
    status: "Building",
    cli: "claude",
    who: "Claude Code, in shop-api",
    body: (
      <pre className="-mx-2 overflow-x-auto font-mono text-[0.9375rem] leading-8">
        {DIFF.map(([sign, line]) => (
          <span key={line} className={cn("block rounded-md px-2", sign === "+" && "bg-[#d9f5c5]")}>
            {sign}
            {line}
          </span>
        ))}
      </pre>
    ),
  },
  {
    id: "review",
    ground: "#d5c8ff",
    title: "Another vendor's agent reads the pull request",
    text: "Claude wrote it, so here Antigravity reviews it. The author checks each finding, fixes what holds up and says what it declined. A risky change goes through several model families.",
    status: "In review",
    cli: "antigravity",
    who: "Antigravity, reviewing",
    body: (
      <div className="grid gap-5 text-lg leading-snug">
        <p>
          <Code>nextDelivery</Code> also returns deliveries that were cancelled. Leave those out.
        </p>
        <p className="flex gap-3 text-muted-foreground">
          <CornerDownRight aria-hidden className="mt-0.5 size-5 shrink-0" />
          <span>Right. Fixed in the same pull request.</span>
        </p>
      </div>
    ),
  },
  {
    id: "merged",
    ground: "#b9ec93",
    title: "Merged, and you read one report",
    text: "It has the link, what changed and which checks passed. Per project you choose who merges: the lead once everything passes, or you.",
    status: "Merged",
    cli: "claude",
    who: "Claude Code, in shop-api",
    body: (
      <ul className="grid gap-3.5 text-lg leading-snug">
        {["GET /products/:id sends restockedAt", "The repo's checks passed", "One finding, fixed"].map((t) => (
          <li key={t} className="flex gap-3">
            <Check aria-hidden className="mt-0.5 size-5 shrink-0" strokeWidth={3} />
            {t}
          </li>
        ))}
      </ul>
    ),
  },
]

function Card({ stage, moving }: { stage: Stage; moving?: boolean }) {
  const at = STAGES.indexOf(stage)
  const Icon = stage.id === "merged" ? GitMerge : GitPullRequest
  const inside = (
    <>
      <p className="flex items-center gap-2.5 font-semibold">
        <Mark cli={stage.cli} className="size-5" />
        {stage.who}
      </p>
      <div className="mt-6">{stage.body}</div>
    </>
  )
  return (
    <div className="flex w-full flex-col rounded-[1.75rem] bg-white p-6 sm:p-9">
      <div className="flex items-start gap-3">
        <Icon aria-hidden className="mt-1 size-6 shrink-0" />
        <p className="text-xl leading-snug font-bold sm:text-2xl">Add restockedAt to the product endpoint</p>
      </div>
      <div aria-hidden className="mt-6 grid grid-cols-5 gap-1.5">
        {STAGES.map((s, i) => (
          <span key={s.id} className="h-2 overflow-hidden rounded-full bg-muted">
            <span className={cn("block h-full origin-left rounded-full bg-foreground transition-transform duration-500 ease-out", i <= at ? "scale-x-100" : "scale-x-0")} />
          </span>
        ))}
      </div>
      <p className="mt-3 text-lg">{stage.status}</p>
      <div className={cn("mt-8", moving && "min-h-72")}>
        {moving ? (
          <AnimatePresence mode="wait" initial={false}>
            <m.div
              key={stage.id}
              initial={{ opacity: 0, transform: "translateY(16px)" }}
              animate={{ opacity: 1, transform: "translateY(0px)" }}
              exit={{ opacity: 0, transform: "translateY(-10px)", transition: { duration: 0.14 } }}
              transition={{ duration: 0.35, ease: [0.23, 1, 0.32, 1] }}
            >
              {inside}
            </m.div>
          </AnimatePresence>
        ) : (
          inside
        )}
      </div>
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
      className="flex flex-col justify-center gap-9 px-5 py-16 max-lg:bg-(--ground) motion-reduce:bg-(--ground) sm:px-10 lg:min-h-svh lg:pl-[max(4rem,calc(50vw-40rem))] lg:motion-safe:w-[46vw]"
    >
      <div className="max-w-[34rem]">
        <h2 className="text-[2rem] leading-[1.1] font-bold tracking-tight text-balance sm:text-5xl">{stage.title}</h2>
        <p className="mt-5 text-lg leading-relaxed sm:text-xl">{stage.text}</p>
      </div>
      <div className="max-w-xl lg:motion-safe:hidden">
        <Card stage={stage} />
      </div>
    </section>
  )
}

export function TaskPage() {
  const [at, setAt] = useState(0)
  return (
    <LazyMotion features={domAnimation} strict>
      <div className="flex min-h-svh flex-col">
        <header className="mx-auto flex w-full max-w-[84rem] items-center justify-between px-5 py-5 sm:px-10">
          <Logo className="text-lg" />
          <Button asChild variant="ghost" className="text-base">
            <a href={REPO}>GitHub</a>
          </Button>
        </header>
        <div className="mx-auto flex w-full max-w-[84rem] flex-1 flex-col justify-center gap-9 px-5 pt-6 pb-12 sm:px-10 lg:gap-12">
          <h1 className="text-[2.6rem] leading-[1.04] font-bold tracking-[-0.035em] text-balance sm:text-7xl xl:text-[6.25rem]">
            <Typed text="/delegate add a restockedAt field to the products endpoint in shop-api" />
          </h1>
          <div className="flex flex-col justify-between gap-7 lg:flex-row lg:items-end">
            <p className="max-w-[60ch] text-lg leading-relaxed sm:text-xl">
              Type that in the Claude Code, Antigravity or OpenCode session you already have open. agent-mesh starts an agent inside the other repo, sees it through a plan, a
              build and a review by another vendor's agent, and hands you the pull request.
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
          <div aria-hidden className="pointer-events-none absolute inset-y-0 right-[max(4rem,calc(50vw-40rem))] hidden w-[min(40vw,36rem)] lg:motion-safe:block">
            <div className="sticky top-0 flex h-svh items-center">
              <Card stage={STAGES[at]} moving />
            </div>
          </div>
          {STAGES.map((s, i) => (
            <Step key={s.id} stage={s} onEnter={() => setAt(i)} />
          ))}
        </div>

        <section className="mx-auto max-w-[84rem] px-5 py-20 sm:px-10 sm:py-32">
          <h2 className="max-w-[18ch] text-4xl leading-[1.05] font-bold tracking-tight sm:text-6xl">Now hand over the whole list</h2>
          <div className="mt-10 grid gap-10 text-lg leading-relaxed sm:text-xl lg:grid-cols-2 lg:gap-20">
            <p>
              <Code>/delegate work through TODO.md</Code> sorts a backlog into groups, shows you which worker takes what in which repo and on which model, and waits for one
              go. The groups run side by side, each with its own reviewed pull request.
            </p>
            <p>
              Each task gets a model and effort that fit it. agent-mesh reads the quota of the plans you pay for, starts nothing new on one that is 90% used, and moves a
              worker that hits a limit to the next model.
            </p>
          </div>
        </section>

        <section id="install" className="bg-foreground text-white [--ring:#fff]">
          <div className="mx-auto max-w-[84rem] px-5 py-20 sm:px-10 sm:py-28">
            <h2 className="text-4xl font-bold tracking-tight sm:text-6xl">Install agent-mesh</h2>
            <CopyCommand command={INSTALL} className="mt-9 max-w-3xl bg-white/12" />
            <p className="mt-5 max-w-[60ch] text-lg leading-relaxed">
              {NEEDS} Without Go, take a signed build from the{" "}
              <a href={RELEASES} className="rounded-xs underline underline-offset-4 outline-offset-4 focus-visible:outline-2">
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
              {[
                ["User guide", doc("guide.md")],
                ["How it compares", doc("compare.md")],
              ].map(([t, href]) => (
                <a key={t} href={href} className="rounded-xs underline underline-offset-4 outline-offset-4 focus-visible:outline-2">
                  {t}
                </a>
              ))}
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
  useEffect(() => {
    if (matchMedia("(prefers-reduced-motion: reduce)").matches || scrollY > 0) return
    let n = "/delegate".length
    setShown(n)
    const timer = setInterval(() => {
      setShown(++n)
      if (n >= text.length) clearInterval(timer)
    }, 28)
    return () => clearInterval(timer)
  }, [text])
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
