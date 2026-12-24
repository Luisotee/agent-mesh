import { Check, Crown, Moon } from "lucide-react"
import type { CSSProperties, ReactNode } from "react"
import { Mark } from "@/components/marks"
import { type Agent, type Project, STATE_WORDS, STEPS_DONE } from "@/data"
import { cn } from "@/lib/utils"
import { works } from "@/store"

/** Sets a project's colours for everything inside; goes with the class `tone`. */
export const toneOf = (project: Project) => ({ "--tone": project.tone, "--tint-dark": project.tint }) as CSSProperties

/** Yellow: this many questions wait for the user. */
export function Waiting({ count, className }: { count: number; className?: string }) {
  if (!count) return null
  return (
    <span className={cn("grid size-5 shrink-0 place-items-center rounded-full bg-need text-xs font-bold text-need-ink tabular-nums", className)}>
      {count}
      <span className="sr-only"> waiting for you</span>
    </span>
  )
}

/** White: a lead finished or wrote. */
export function Unread({ className }: { className?: string }) {
  return (
    <span className={cn("block size-2.5 shrink-0 rounded-full bg-foreground", className)}>
      <span className="sr-only">New message</span>
    </span>
  )
}

/** An agent's disc: a crown for a lead, an arc while it works, a badge for what it waits on; `plain` is the disc alone. No library has one. */
export function Disc({ agent, lead, className = "size-11", ring = true, plain }: { agent: Agent; lead?: boolean; className?: string; ring?: boolean; plain?: boolean }) {
  const Icon = agent.icon
  if (plain)
    return (
      <span aria-hidden className={cn("grid shrink-0 place-items-center rounded-full", lead ? "bg-tone text-ink" : "bg-disc text-tone-text", className)}>
        <Icon className="size-[46%]" />
      </span>
    )
  return (
    <span aria-hidden className={cn("relative grid shrink-0 place-items-center rounded-full", lead ? "bg-tone text-ink" : "bg-disc text-tone-text", className)}>
      {ring && works(agent.state) && <span className="absolute -inset-1 rounded-full border-2 border-transparent border-t-foreground motion-safe:animate-[spin_1.6s_linear_infinite]" />}
      {lead && <Crown className="absolute -top-[22%] -left-[14%] size-[38%] -rotate-[20deg] fill-foreground text-foreground" />}
      <Icon className="size-[46%]" />
      {agent.ask && <Badge className="bg-need font-extrabold text-need-ink">!</Badge>}
      {agent.state === "merged" && (
        <Badge className="bg-done text-done-ink">
          <Check className="size-3" strokeWidth={3.5} />
        </Badge>
      )}
      {agent.state === "idle" && (
        <Badge className="bg-foreground text-background">
          <Moon className="size-2.5" strokeWidth={3} />
        </Badge>
      )}
    </span>
  )
}

function Badge({ className, children }: { className: string; children: ReactNode }) {
  return <span className={cn("absolute -right-1 -bottom-1 grid size-4 place-items-center rounded-full text-[0.6875rem] leading-none", className)}>{children}</span>
}

/** A super project says which repos it holds. */
export function Repos({ project, className }: { project: Project; className?: string }) {
  if (!project.repos) return null
  return <span className={cn("text-sm font-normal text-muted-foreground", className)}>{project.repos.join(", ")}</span>
}

export function Tile({ project, className = "size-12 rounded-2xl" }: { project: Project; className?: string }) {
  const Icon = project.icon
  return (
    <span aria-hidden style={toneOf(project)} className={cn("tone grid shrink-0 place-items-center bg-tone text-ink", className)}>
      <Icon className="size-1/2" />
    </span>
  )
}

export function Model({ agent, className }: { agent: Pick<Agent, "cli" | "model" | "effort">; className?: string }) {
  return (
    <span className={cn("inline-flex min-w-0 items-center gap-1.5 text-muted-foreground", className)}>
      <Mark cli={agent.cli} className="size-3 shrink-0" />
      <span className="truncate">
        {agent.model} {agent.effort}
      </span>
    </span>
  )
}

export function StateWord({ agent, className }: { agent: Agent; className?: string }) {
  return <span className={cn("shrink-0", agent.ask && "font-semibold text-need-text", className)}>{agent.ask ? STATE_WORDS.needs : STATE_WORDS[agent.state]}</span>
}

/** The five steps of a task: plan, build, review, checks, merge. */
export function Steps({ agent, className }: { agent: Agent; className?: string }) {
  const done = STEPS_DONE[agent.state]
  return (
    <span aria-hidden className={cn("grid grid-cols-5 gap-1", className)}>
      {[0, 1, 2, 3, 4].map((i) => (
        <span key={i} className={cn("h-1 rounded-full bg-foreground/15", i < done && "bg-done", i === done && (agent.ask ? "bg-need" : "bg-foreground"))} />
      ))}
    </span>
  )
}
