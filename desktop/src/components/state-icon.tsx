import { CircleAlert, CircleCheck, CircleDashed, CircleHelp, Gauge, LoaderCircle, Moon, OctagonAlert, OctagonX, Pause, Square } from 'lucide-react'
import { AnimatePresence, m, useReducedMotion } from 'motion/react'
import { AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { exitKind } from '@/derive'
import { cn } from '@/lib/utils'

/**
 * An agent's state as an icon whose shape differs by state, so it reads without colour: a dashed circle starting,
 * a pause idle, a spinner working (still when the user prefers reduced motion), a warning needing you, a check
 * done, a square stopped by you, a crossed octagon failed, a question mark unknown, a moon retired (stopped on
 * purpose, a message wakes it), a gauge at its usage limit, an octagon with a mark its last turn ended in an error.
 * A changed state cross-fades: the new icon comes in as the old one goes, so a row shows the change instead of blinking.
 */
/** What the icon needs of an agent: the overview rows carry the state only, the store's records the exit too. */
type StateGlyph = Pick<Agent, 'state'> & Partial<Pick<Agent, 'exitCode' | 'stateDetail'>>

export function StateIcon({ agent, className }: { agent: StateGlyph; className?: string }) {
  const still = !!useReducedMotion()
  return (
    <span className={cn('relative inline-grid size-4 shrink-0 place-items-center', className)}>
      <AnimatePresence>
        <m.span
          key={agent.state === AgentState.EXITED ? `exited:${exitKindOf(agent)}` : String(agent.state)}
          className="col-start-1 row-start-1 grid size-full place-items-center"
          initial={{ opacity: 0, scale: 0.6 }}
          animate={{ opacity: 1, scale: 1 }}
          exit={{ opacity: 0, scale: 0.6 }}
          transition={{ duration: still ? 0 : 0.18 }}
        >
          <Icon agent={agent} />
        </m.span>
      </AnimatePresence>
    </span>
  )
}

const exitKindOf = (agent: StateGlyph) => exitKind({ exitCode: agent.exitCode ?? 0, stateDetail: agent.stateDetail ?? '' })

function Icon({ agent }: { agent: StateGlyph }) {
  const shape = 'size-full'
  switch (agent.state) {
    case AgentState.STARTING:
      return <CircleDashed aria-label="starting" className={cn(shape, 'text-state-idle')} />
    case AgentState.IDLE:
      return <Pause aria-label="idle" className={cn(shape, 'text-state-idle')} />
    case AgentState.WORKING:
      return <LoaderCircle aria-label="working" className={cn(shape, 'animate-spin text-state-working motion-reduce:animate-none')} />
    case AgentState.NEEDS_INPUT:
      return <CircleAlert aria-label="needs you" className={cn(shape, 'text-state-needs')} />
    case AgentState.EXITED:
      switch (exitKindOf(agent)) {
        case 'stopped':
          return <Square aria-label="stopped" className={cn(shape, 'text-state-idle')} />
        case 'finished':
          return <CircleCheck aria-label="done" className={cn(shape, 'text-state-done')} />
        default:
          return <OctagonX aria-label="failed" className={cn(shape, 'text-state-failed')} />
      }
    case AgentState.RETIRED:
      return <Moon aria-label="retired" className={cn(shape, 'text-state-idle')} />
    case AgentState.LIMITED:
      return <Gauge aria-label="at its limit" className={cn(shape, 'text-state-needs')} />
    case AgentState.ERROR:
      return <OctagonAlert aria-label="error" className={cn(shape, 'text-state-failed')} />
    default:
      return <CircleHelp aria-label="unknown" className={cn(shape, 'text-state-unknown')} />
  }
}
