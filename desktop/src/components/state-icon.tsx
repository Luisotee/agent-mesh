import { CircleAlert, CircleCheck, CircleDashed, CircleHelp, Gauge, LoaderCircle, Moon, OctagonAlert, OctagonX, Pause, Square } from 'lucide-react'
import { AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { exitKind } from '@/derive'
import { cn } from '@/lib/utils'

/**
 * An agent's state as an icon whose shape differs by state, so it reads without colour: a dashed circle starting,
 * a pause idle, a spinner working (still when the user prefers reduced motion), a warning needing you, a check
 * done, a square stopped by you, a crossed octagon failed, a question mark unknown, a moon retired (stopped on
 * purpose, a message wakes it), a gauge at its usage limit, an octagon with a mark its last turn ended in an error.
 */
export function StateIcon({ agent, className }: { agent: Pick<Agent, 'state'> & Partial<Pick<Agent, 'exitCode' | 'stateDetail'>>; className?: string }) {
  // A changed state is a different icon, drawn new: it fades in. The spinner has its own animation, which the fade would override.
  const c = cn('size-4 shrink-0 animate-state-in motion-reduce:animate-none', className)
  switch (agent.state) {
    case AgentState.STARTING:
      return <CircleDashed aria-label="starting" className={cn(c, 'text-state-idle')} />
    case AgentState.IDLE:
      return <Pause aria-label="idle" className={cn(c, 'text-state-idle')} />
    case AgentState.WORKING:
      return <LoaderCircle aria-label="working" className={cn('size-4 shrink-0', className, 'animate-spin text-state-working motion-reduce:animate-none')} />
    case AgentState.NEEDS_INPUT:
      return <CircleAlert aria-label="needs you" className={cn(c, 'text-state-needs')} />
    case AgentState.EXITED:
      switch (exitKind({ exitCode: agent.exitCode ?? 0, stateDetail: agent.stateDetail ?? '' })) {
        case 'stopped':
          return <Square aria-label="stopped" className={cn(c, 'text-state-idle')} />
        case 'finished':
          return <CircleCheck aria-label="done" className={cn(c, 'text-state-done')} />
        default:
          return <OctagonX aria-label="failed" className={cn(c, 'text-state-failed')} />
      }
    case AgentState.RETIRED:
      return <Moon aria-label="retired" className={cn(c, 'text-state-idle')} />
    case AgentState.LIMITED:
      return <Gauge aria-label="at its limit" className={cn(c, 'text-state-needs')} />
    case AgentState.ERROR:
      return <OctagonAlert aria-label="error" className={cn(c, 'text-state-failed')} />
    default:
      return <CircleHelp aria-label="unknown" className={cn(c, 'text-state-unknown')} />
  }
}
