import { AnimatePresence, motion, useReducedMotion } from "motion/react"
import { Button } from "@/components/ui/button"
import { Questionnaire, QuestionnaireChoice, QuestionnaireChoiceDescription, QuestionnaireChoices, QuestionnaireError, QuestionnaireInput, QuestionnaireItem, QuestionnaireSubmit, QuestionnaireTitle } from "@/components/ui/questionnaire"
import type { Agent } from "@/data"
import { cn } from "@/lib/utils"
import { useMesh } from "@/store"
import { Disc } from "./agent"

function Plan({ agent, title, steps }: { agent: Agent; title: string; steps: string[] }) {
  const { answer } = useMesh()
  return (
    <>
      <p className="font-semibold text-pretty">{title}</p>
      <ol className="mt-3 grid list-decimal gap-2 pl-5 leading-relaxed marker:text-muted-foreground">
        {steps.map((s) => (
          <li key={s} className="pl-1">
            {s}
          </li>
        ))}
      </ol>
      <div className="mt-4 flex gap-2">
        <Button className="touch h-9 flex-1 bg-need px-5 font-semibold text-need-ink hover:bg-need/85 @sm:flex-none" onClick={() => answer(agent, "Approved.")}>
          Approve plan
        </Button>
        <Button variant="secondary" className="touch h-9 flex-1 px-4 @sm:flex-none" onClick={() => answer(agent, "Change the plan: leave the API docs out.")}>
          Ask for changes
        </Button>
      </div>
    </>
  )
}

function Question({ agent, title, choices }: { agent: Agent; title: string; choices: { value: string; label: string; detail?: string }[] }) {
  const { answer } = useMesh()
  return (
    <Questionnaire
      items={[{ name: "answer", required: true, choices }]}
      onSubmit={(e) => {
        e.preventDefault()
        answer(agent, String(new FormData(e.currentTarget).get("answer")))
      }}
    >
      <QuestionnaireItem name="answer" required>
        <QuestionnaireTitle className="mb-0 font-semibold">{title}</QuestionnaireTitle>
        <QuestionnaireChoices>
          {choices.map((c) => (
            <QuestionnaireChoice key={c.value} value={c.value}>
              {c.label}
              {c.detail && <QuestionnaireChoiceDescription>{c.detail}</QuestionnaireChoiceDescription>}
            </QuestionnaireChoice>
          ))}
          <QuestionnaireInput aria-label="Another answer" placeholder="Another answer" className="md:text-base" />
        </QuestionnaireChoices>
        <QuestionnaireError />
      </QuestionnaireItem>
      <QuestionnaireSubmit className="touch h-9 bg-need @sm:self-start px-5 font-semibold text-need-ink hover:bg-need/85">Answer</QuestionnaireSubmit>
    </Questionnaire>
  )
}

/** What waits for the user, from any of these agents. It leaves by fading once answered. */
export function Asks({ agents, className }: { agents: Agent[]; className?: string }) {
  const still = useReducedMotion()
  return (
    <AnimatePresence initial={false}>
      {agents.map(
        (a) =>
          a.ask && (
            <motion.section key={a.id} aria-label={`${a.name} asks`} exit={{ opacity: 0, scale: still ? 1 : 0.97 }} transition={{ duration: 0.18, ease: [0.23, 1, 0.32, 1] }} className={cn("@container rounded-2xl bg-field p-4", className)}>
              <p className="mb-3 flex items-center gap-2.5 text-sm font-semibold text-need-text">
                <Disc agent={a} className="size-7" ring={false} />
                {a.name} asks
                {a.repo && <span className="ml-auto font-normal text-muted-foreground">{a.repo}</span>}
              </p>
              {a.ask.kind === "plan" ? <Plan agent={a} {...a.ask} /> : <Question agent={a} {...a.ask} />}
            </motion.section>
          ),
      )}
    </AnimatePresence>
  )
}
