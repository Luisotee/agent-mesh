import { CircleAlert, CircleCheck, CircleDashed, CircleHelp, Gauge, Hourglass, LoaderCircle, Moon, OctagonAlert, OctagonX, Pause, Square } from 'lucide-react'
import { AnimatePresence, m, useReducedMotion } from 'motion/react'
import { useEffect, useRef, useState } from 'react'
import { AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { exitKind } from '@/derive'
import { useWorkersBusy } from '@/hooks'
import { cn } from '@/lib/utils'
import { t } from '@/lang'

/**
 * An agent's state as an icon whose shape differs by state, so it reads without colour: a dashed circle starting,
 * a pause idle, a spinner working (still when the user prefers reduced motion), a warning needing you, a check
 * done, a square stopped by you, a crossed octagon failed, a question mark unknown, a moon retired (stopped on
 * purpose, a message wakes it), an hourglass a lead that is idle while its workers work (`workers`: how many it waits on), a gauge at its usage limit, an octagon with a mark its last turn ended in an error.
 * A changed state cross-fades: the new icon comes in as the old one goes, so a row shows the change instead of blinking.
 */
/** What the icon needs of an agent: the overview rows carry the state only, the store's records the exit too. */
type StateGlyph = Pick<Agent, 'state'> & Partial<Pick<Agent, 'exitCode' | 'stateDetail'>> // lang:ok: type or switch

export function StateIcon({ agent, workers = 0, className }: { agent: StateGlyph; workers?: number; className?: string }) {
  const waiting = agent.state === AgentState.IDLE && workers > 0
  const still = !!useReducedMotion()
  return (
    <span className={cn('relative inline-grid size-4 shrink-0 place-items-center', className)}>
      <AnimatePresence>
        <m.span
          key={waiting ? 'waiting-on-workers' : agent.state === AgentState.EXITED ? `exited:${exitKindOf(agent)}` : String(agent.state)}
          className="col-start-1 row-start-1 grid size-full place-items-center"
          initial={{ opacity: 0, scale: 0.6 }}
          animate={{ opacity: 1, scale: 1 }}
          exit={{ opacity: 0, scale: 0.6 }}
          transition={{ duration: still ? 0 : 0.18 }}
        >
          {waiting ? <Hourglass aria-label={t('waiting on workers')} className={cn('size-full', 'text-state-working')} /> : <Icon agent={agent} />}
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
      return <CircleDashed aria-label={t('starting')} className={cn(shape, 'text-state-idle')} />
    case AgentState.IDLE: // lang:ok: type or switch
      return <Pause aria-label={t('idle')} className={cn(shape, 'text-state-idle')} />
    case AgentState.WORKING: // lang:ok: type or switch
      return <Spinner className={cn(shape, 'text-state-working')} />
    case AgentState.NEEDS_INPUT: // lang:ok: type or switch
      return <CircleAlert aria-label={t('needs you')} className={cn(shape, 'text-state-needs')} />
    case AgentState.EXITED: // lang:ok: type or switch
      switch (exitKindOf(agent)) {
        case 'stopped':
          return <Square aria-label={t('stopped')} className={cn(shape, 'text-state-idle')} />
        case 'finished':
          return <CircleCheck aria-label={t('done')} className={cn(shape, 'text-state-done')} />
        default: // lang:ok: type or switch
          return <OctagonX aria-label={t('failed')} className={cn(shape, 'text-state-failed')} />
      }
    case AgentState.RETIRED:
      return <Moon aria-label={t('retired')} className={cn(shape, 'text-state-idle')} />
    case AgentState.LIMITED: // lang:ok: type or switch
      return <Gauge aria-label={t('at its limit')} className={cn(shape, 'text-state-needs')} />
    case AgentState.ERROR: // lang:ok: type or switch
      return <OctagonAlert aria-label={t('error')} className={cn(shape, 'text-state-failed')} />
    default: // lang:ok: type or switch
      return <CircleHelp aria-label={t('unknown')} className={cn(shape, 'text-state-unknown')} />
  }
}

// One observer for every spinner: an icon scrolled out of its list or tab strip holds still, since a running CSS
// animation costs style work each frame even when nothing shows it (about 20% of a core with 56 of them, profiled).
const seenBy = new Map<Element, (on: boolean) => void>()
let observer: IntersectionObserver | undefined
const watch = (el: Element, set: (on: boolean) => void) => {
  observer ??= new IntersectionObserver((es) => es.forEach((e) => seenBy.get(e.target)?.(e.isIntersecting)))
  seenBy.set(el, set)
  observer.observe(el)
  return () => {
    seenBy.delete(el)
    observer?.unobserve(el)
  }
}

/** The working icon: it spins only while it is on screen (always, where there is no IntersectionObserver). */
function Spinner({ className }: { className?: string }) {
  const ref = useRef<SVGSVGElement>(null)
  const [seen, setSeen] = useState(typeof IntersectionObserver === 'undefined')
  useEffect(() => {
    const el = ref.current
    if (!el || typeof IntersectionObserver === 'undefined') return
    return watch(el, setSeen)
  }, [])
  return <LoaderCircle ref={ref} aria-label={t('working')} className={cn(className, seen && 'animate-spin motion-reduce:animate-none')} />
}

/** A state icon that knows the host: a lead idle while its workers work shows the hourglass, not the pause. */
export function AgentStateIcon({ hostId, agent, className }: { hostId: string; agent: Agent; className?: string }) {
  return <StateIcon agent={agent} workers={useWorkersBusy(hostId, agent)} className={className} />
}
