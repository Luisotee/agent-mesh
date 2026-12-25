import { Map, Reply } from "lucide-react"
import { type ReactNode, type RefObject, useEffect, useRef, useState } from "react"
import { Card, type Shown } from "@/app/card"
import { AgentRow, type Job, LeadRow, Mine, Note, Said, Tasks, Tree } from "@/app/parts"
import { Link } from "@/components/link"
import { buttonVariants } from "@/components/ui/button"
import { WEB_APP, doc } from "@/content"
import { LEAD, PLAN, TASKS, ember, opus, sonnet } from "@/facts"
import { en, t, tn, tr, tx } from "@/lang"
import { cn } from "@/lib/utils"

interface Stage extends Shown {
  id: string
  ground: string
  /** The first stage has none: the headline stands there. */
  title?: string
  text?: ReactNode
}

const { charge, retry, calendar, cancel } = TASKS

const ROADS: Job[] = [
  { title: charge.title, word: en("Merged"), doing: en("#{number} merged", { number: 214 }), at: 5, pr: "#214" },
  { title: cancel.title, word: en("Checks"), doing: en("#{number}, checks running", { number: 215 }), at: 3 },
  { title: calendar.title, word: en("Reviewing"), doing: en("Review of #{number}", { number: 216 }), at: 2 },
  { title: retry.title, word: en("Building"), doing: en("Sending the payment key with each try"), at: 1 },
]

/** The stages, made where they are drawn: their words are in the page's language. */
const stages = (): Stage[] => [
  {
    id: "ask",
    ground: "#ffffff",
    zoom: "lg:[zoom:1.25]",
    part: (
      <>
        <Mine at="09:12">
          {t("Some members get charged twice when their connection drops while booking. Find out why and fix it. The calendar is also hard to use on a phone, and people should be able to cancel from their email.")}
        </Mine>
        <Said at="09:13">
          <p>{t("I'll split this into four tasks.")}</p>
          <p>{t("The double charge goes first: it's about money.")}</p>
        </Said>
      </>
    ),
  },
  {
    id: "pick",
    ground: "#b9ec93",
    title: t("Hard work gets a strong model, easy work a cheaper one"),
    text: (
      <>
        {t("Each task goes to a model rated good enough for it, on your own machine or on the plans you already pay for. The ratings come from published tests, user reports and our own reviews.")}{" "}
        <Link href={doc("model-routing.md")}>{t("Why these models")}</Link>
      </>
    ),
    side: true,
    zoom: "lg:[zoom:1.5]",
    part: (
      <>
        <LeadRow name={tr(LEAD)} now={tn("Waiting on {n} agent", "Waiting on {n} agents", 4)} />
        <Tree>
          {[charge, retry, calendar, cancel].map((task) => (
            // lang:ok
            <AgentRow key={task.title} name={tr(task.title)} doing={task === charge ? "Planning" : "Building"} model={task.model} />
          ))}
        </Tree>
      </>
    ),
  },
  {
    id: "plan",
    ground: "#ffb199",
    title: t("The risky part is planned first"),
    text: t("The lead reads the plan and approves it before anything is edited, so nothing waits for you. You can ask to see plans first."),
    part: (
      <div className="grid grid-cols-1 gap-2">
        <Note icon={Map} name={tr(charge.title)} verb={t("plan")} />
        <ol className="ml-[45px] grid list-decimal gap-1 pr-1 pb-1 pl-5 text-[14px] leading-[21px] text-app-muted">
          {PLAN.map((s) => (
            <li key={s}>{tr(s)}</li>
          ))}
        </ol>
        <Said at="09:31">
          <p>{t("That's the cause and the right fix. Approved.")}</p>
        </Said>
        <Note icon={Reply} name={t("To {name}", { name: tr(charge.title) })} verb={t("answer")} />
      </div>
    ),
  },
  {
    id: "review",
    ground: "#d5c8ff",
    title: t("The bigger the risk, the more eyes on it"),
    text: t("Money gets two reviewers in turn. A link that skips the login gets a security review. A typo gets none. Reviewers come from another vendor when one is at least as good at it."),
    side: true,
    zoom: "lg:[zoom:1.45]",
    part: (
      <Tree>
        {/* lang:ok */}
        <AgentRow name={tr(charge.title)} doing="Waiting" model={opus}>
          {/* lang:ok */}
          <AgentRow small name={t("First review")} doing="Reviewed" model={ember} />
          {/* lang:ok */}
          <AgentRow small name={t("Second review")} doing="Reviewing" model={sonnet} />
        </AgentRow>
        {/* lang:ok */}
        <AgentRow name={tr(cancel.title)} doing="Waiting" model={cancel.model}>
          {/* lang:ok */}
          <AgentRow small name={t("Security review")} doing="Reviewing" model={sonnet} />
        </AgentRow>
      </Tree>
    ),
  },
  {
    id: "road",
    ground: "#c9f0e6",
    title: t("Every task takes the same road to merged"),
    text: t("Plan, build, review, checks, merge. The tasks run side by side, each in its own copy of the repo."),
    side: true,
    zoom: "lg:[zoom:1.4]",
    part: <Tasks jobs={ROADS} />,
  },
  {
    id: "report",
    ground: "#a8e6ff",
    title: t("You read one report"),
    text: t("What was wrong, what changed, what the reviews caught, and what is left for you."),
    zoom: "lg:[zoom:1.25]",
    part: (
      <Said at="11:48">
        <p>{t("All four are merged.")}</p>
        <p>{t("A booking that is sent twice is now paid once.")}</p>
        <p>{t("The second reviewer saw that closing the tab lost the payment key. That is fixed too.")}</p>
        <p>
          {tx("{who} the members already charged twice are listed in #214. The refunds are yours to make.", { who: <strong>{t("For you:")}</strong> })}
        </p>
      </Said>
    ),
  },
]

/** The stage under the middle of the window, read from where the page is now: nothing of the way there is remembered. */
function useStage(story: RefObject<HTMLDivElement | null>) {
  const [at, setAt] = useState(0)
  useEffect(() => {
    const steps = story.current!.querySelectorAll("[data-step]")
    const read = () => {
      let i = 0
      while (i + 1 < steps.length && steps[i + 1].getBoundingClientRect().top <= innerHeight / 2) i++
      setAt(i)
    }
    read()
    addEventListener("scroll", read, { passive: true })
    addEventListener("resize", read)
    return () => {
      removeEventListener("scroll", read)
      removeEventListener("resize", read)
    }
  }, [story])
  return at
}

/** One message followed to its report. The card stays in place and shows the part of the app the text is about. */
export function Story() {
  const story = useRef<HTMLDivElement>(null)
  const at = useStage(story)
  const STAGES = stages()
  return (
    <div ref={story} className="relative transition-[background-color] duration-500 ease-out lg:motion-safe:bg-(--ground)" style={{ "--ground": STAGES[at].ground } as React.CSSProperties}>
      <div aria-hidden className="pointer-events-none absolute inset-y-0 right-[max(4rem,calc(50vw-40rem))] hidden w-[min(42vw,37rem)] lg:motion-safe:block">
        {/* Every stage's card is there, one on the other, and only the current one shows. */}
        <div className="sticky top-0 grid h-svh items-center">
          {STAGES.map((s, i) => (
            <div
              key={s.id}
              data-card={s.id}
              className={cn(
                "transition-[opacity,translate,visibility] ease-out [grid-area:1/1]",
                i === at ? "delay-100 duration-300" : "invisible translate-y-4 opacity-0 duration-150",
              )}
            >
              <Card {...s} />
            </div>
          ))}
        </div>
      </div>
      {STAGES.map((s) => (
        <Step key={s.id} stage={s} />
      ))}
    </div>
  )
}

function Step({ stage }: { stage: Stage }) {
  return (
    // Without the pinned card (narrow, or reduced motion) each stage has its own colour and its own card.
    <section
      data-step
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
      {/* Where the card is pinned this copy stays for screen readers, which the pinned one is hidden from. */}
      <div className="max-w-xl lg:motion-safe:sr-only">
        <Card {...stage} />
      </div>
    </section>
  )
}

function Opening() {
  return (
    <div className="max-w-[36rem] max-sm:px-1">
      <h1 className="text-[2.6rem] leading-[1.05] font-bold tracking-[-0.03em] sm:text-6xl xl:text-[4.25rem] [&:lang(ja)]:text-4xl sm:[&:lang(ja)]:text-5xl xl:[&:lang(ja)]:text-[3.4rem]">
        <Typed text={t("Some members get charged twice. Find out why and fix it.")} />
      </h1>
      {/* lang:ok */}
      <p className="mt-7 text-xl leading-snug font-bold tracking-tight text-balance sm:text-2xl">{tx("Write that to {name}, and get back a reviewed fix.", { name: <span className="whitespace-nowrap">agent-mesh</span> })}</p>
      {/* lang:ok */}
      <p className="mt-3 text-lg leading-relaxed sm:text-xl">{tx("One coding agent checks its own work and stops when its plan runs out. {name} runs the ones you pay for as a team: another reviews, another takes over.", { name: <span className="whitespace-nowrap">agent-mesh</span> })}</p>
      <div className="mt-8 flex flex-wrap gap-2.5">
        <a href="#install" data-count="install" className={cn(buttonVariants({ size: "lg" }), "h-12 rounded-full px-6 text-lg")}>
          {t("Install")}
        </a>
        <a href={WEB_APP} data-count="open in the browser" className={cn(buttonVariants({ size: "lg", variant: "secondary" }), "h-12 rounded-full bg-muted px-6 text-lg")}>
          {t("Open the web app")}
        </a>
      </div>
      <p className="mt-4 max-w-[52ch] text-base leading-relaxed text-muted-foreground">
        {tx("Free and open source. Runs on your computer and your plans, and {link}.", { link: <Link href="#know-first">{t("agents work without asking")}</Link> })}
      </p>
    </div>
  )
}

/** The sentence, typed once when the page opens. Its full size is held from the start. Until the typing starts it waits
 * unseen (style.css, `data-typed`), so that it is never shown, wiped and typed again; without a script it is whole. */
function Typed({ text }: { text: string }) {
  const [shown, setShown] = useState(text.length)
  const [started, setStarted] = useState(false)
  useEffect(() => {
    setStarted(true)
    // Past three seconds the sentence has shown itself: it stays.
    if (matchMedia("(prefers-reduced-motion: reduce)").matches || scrollY > 0 || performance.now() > 3000) return
    let n = 0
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
      <span aria-hidden data-typed={started ? undefined : ""}>
        {text.slice(0, shown)}
        <span className="relative">
          {"\u2060"}
          <span className="absolute top-[0.08em] left-[0.06em] h-[0.95em] w-[0.09em] bg-foreground motion-safe:animate-caret-blink motion-reduce:hidden" />
        </span>
        <span className="opacity-0">{text.slice(shown)}</span>
      </span>
    </>
  )
}
