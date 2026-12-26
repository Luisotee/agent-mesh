import { createLucideIcon, BookOpen, Clock, Ellipsis, Hammer, Hourglass, ListChecks, MessageCircleMore, MessageCircleQuestionMark, Moon, PencilLine, ScanEye, Wrench, type LucideIcon } from 'lucide-react'
import { useEffect, useRef, type CSSProperties } from 'react'
import { AgentStep, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { cn } from '@/lib/utils'
import { en, t, tr } from '@/lang'
import { leadAgents, shortName, type Lead } from '../lists'
import { leadAt, type LeadAt } from '../look'
import type { HostLists } from '../use'
import { doing, leadTitle } from '../words'

/**
 * What shows activity, as the desktop app draws it (`app/crates/app/src/{glyphs,motion,lights}.rs`): each acts once as
 * it changes and then is still. Nothing here repeats.
 */

/** A number that grows each time `shows` changes on screen, to key what acts then; 0 for what is seen first. */
export function useActs(shows: unknown): number {
  const was = useRef({ shows, n: 0 })
  if (was.current.shows !== shows) was.current = { shows, n: was.current.n + 1 }
  return was.current.n
}

/** What a working agent's disc draws, by the word its row says, and the two poses it swings through as it takes it up. */
const GLYPHS: Record<string, [LucideIcon, string, string, string?]> = {
  [en('Building')]: [Hammer, 'rotate(-16deg)', 'rotate(24deg)', '15% 85%'],
  [en('Fixing')]: [Wrench, 'rotate(8deg)', 'rotate(-34deg)', '70% 30%'],
  [en('Reviewing')]: [ScanEye, 'scaleY(0.12)', 'none'],
  [en('Researching')]: [BookOpen, 'scaleX(0.3)', 'none'],
  [en('Planning')]: [PencilLine, 'translateX(-3px) rotate(-5deg)', 'translateX(1px)'],
  [en('Checks')]: [ListChecks, 'scale(0.8)', 'scale(1.2)'],
  [en('Answering')]: [MessageCircleMore, 'scale(0.8)', 'scale(1.2)'],
  [en('Quiet')]: [Ellipsis, 'none', 'none'],
}
/** The words of an idle agent that waits, beside those that start with "Waiting". */
const WAITS = new Set([en('Continuing'), en('Next task queued'), en('No report yet')])
export const glyphOf = (word: string): string | undefined => (GLYPHS[word] ? word : word.startsWith('Waiting') || WAITS.has(word) ? en('Waiting') : undefined)

export function Glyph({ word, fallback: Fallback, acted, size }: { word?: string; /** The role's icon, when the word has none. */ fallback: LucideIcon; acted: number; size: number }) {
  const [Icon, a, b, origin] = (word === en('Waiting') ? [Clock, 'none', 'none'] : word ? GLYPHS[word]! : [Fallback, 'none', 'none']) as [LucideIcon, string, string, string?]
  return (
    <span key={acted} className={cn('grid place-items-center', acted > 0 && 'animate-act motion-reduce:animate-none')} style={{ '--act-a': a, '--act-b': b, transformOrigin: origin } as CSSProperties}>
      <Icon aria-hidden style={{ width: size, height: size }} strokeWidth={2} />
    </span>
  )
}

const STEPS = [en('plan'), en('build'), en('review'), en('checks')]

/** A worker's task in four arcs: plan, build, review and checks. Done ones wear the project's colour, the current one is bright. */
export function StepRing({ step, size, need }: { step: AgentStep; size: number; need: boolean }) {
  const part = STEPS[step - 1]
  const said = part ? t('Step {step} of 4: {part}', { step, part: tr(part) }) : t('All four steps done')
  return (
    <svg role="img" aria-label={said} viewBox={`0 0 ${size} ${size}`} style={{ width: size, height: size }} className="absolute inset-0 -rotate-90 fill-none">
      <title>{said}</title>
      {[1, 2, 3, 4].map((part) => (
        <circle key={part} cx={size / 2} cy={size / 2} r={size / 2 - 1} strokeWidth={2} pathLength={100} strokeDasharray="20.6 79.4" strokeDashoffset={-((part - 1) * 25 + 2.2)}
          className={part < step ? 'stroke-tone' : part === step ? (need ? 'stroke-state-needs' : 'stroke-foreground') : 'stroke-tone/25'} />
      ))}
    </svg>
  )
}

/** A solid gear with eight teeth: the working lead. A quarter turn ends as it began. Swapped here when the user picks another. */
function Gear() {
  return (
    <svg aria-hidden viewBox="0 0 24 24" className="size-[13px] fill-current">
      <path fillRule="evenodd" d="M19.80 13.24 22.29 14.56 21.08 17.47 18.39 16.64 16.64 18.39 17.47 21.08 14.56 22.29 13.24 19.80 10.76 19.80 9.44 22.29 6.53 21.08 7.36 18.39 5.61 16.64 2.92 17.47 1.71 14.56 4.20 13.24 4.20 10.76 1.71 9.44 2.92 6.53 5.61 7.36 7.36 5.61 6.53 2.92 9.44 1.71 10.76 4.20 13.24 4.20 14.56 1.71 17.47 2.92 16.64 5.61 18.39 7.36 21.08 6.53 22.29 9.44 19.80 10.76z M8.70 12.00a3.3 3.3 0 1 0 6.6 0a3.3 3.3 0 1 0 -6.6 0z" />
    </svg>
  )
}

/** The hands of a clock: its rim is the badge itself. */
const ClockHands = createLucideIcon('clock-hands', [['path', { d: 'M12 5v7l4.5 2.5', key: 'hands' }]])

const BADGE: Record<Exclude<LeadAt, 'failed'>, [string, LucideIcon | typeof Gear]> = {
  asks: ['bg-state-needs text-onneed', MessageCircleQuestionMark],
  working: ['bg-tone text-ink', Gear],
  held: ['bg-muted-foreground text-background', Hourglass],
  waiting: ['bg-muted-foreground text-background', ClockHands],
  idle: ['bg-foreground text-background', Moon],
}

function LeadBadge({ at }: { at: LeadAt }) {
  const acted = useActs(at)
  const motion = acted > 0 && (at === 'working' ? 'animate-gear motion-reduce:animate-none' : 'animate-pop motion-reduce:animate-none')
  if (at === 'failed')
    return (
      <span key={acted} className={cn('grid size-5 place-items-center', motion)}>
        <svg aria-hidden viewBox="0 0 24 24" className="size-5 fill-destructive">
          <path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3" />
          <path d="M12 9v4M12 17h.01" className="stroke-white" strokeWidth={2.6} strokeLinecap="round" />
        </svg>
      </span>
    )
  const [look, Icon] = BADGE[at]
  return (
    <span key={acted} className={cn('grid size-5 place-items-center rounded-full', look, motion)}>
      <Icon aria-hidden className="size-[13px]" strokeWidth={2.6} />
    </span>
  )
}

/** How many badges show before the rest are a number. */
const BADGES = 3
/** Idle ones before those that go on by themselves, so that one with nothing to do isn't lost in the number. */
const ORDER: LeadAt[] = ['asks', 'failed', 'working', 'idle', 'held', 'waiting']

/** A badge for each lead of a project, those that need the user first. */
export function LeadBadges({ at, leads, className }: { at: HostLists; leads: Lead[]; className?: string }) {
  if (leads.length === 0) return null
  const rows = leads.map((lead) => ({ lead, is: leadAt(lead, at.lists) })).sort((a, b) => ORDER.indexOf(a.is) - ORDER.indexOf(b.is))
  // Each in its row's word, unless anyone of its team needs the user: one other than the lead is named.
  const asked = (lead: Lead) => {
    const asks = (a: Agent) => at.lists.asking.has(a.id)
    const a = lead.agent && asks(lead.agent) ? undefined : leadAgents(lead).find((x) => x !== lead.agent && asks(x))
    return a ? t('{name} needs you', { name: shortName(a) }) : t('Needs you')
  }
  const word = (r: (typeof rows)[number]) => (r.is === 'asks' ? asked(r.lead) : r.lead.agent ? tr(doing(at.host.store.getState(), at.lists, r.lead.agent)) : t('Idle'))
  const said = rows.map((r) => `${leadTitle(r.lead, at.lists)}: ${word(r)}`).join('\n')
  return (
    <span role="img" aria-label={said} title={said} className={cn('flex shrink-0 items-center justify-center gap-0.5', className)}>
      {rows.slice(0, BADGES).map((r) => <LeadBadge key={r.lead.run.id} at={r.is} />)}
      {rows.length > BADGES && <span className="grid h-5 place-items-center rounded-full bg-soft px-1 text-[11px] font-bold text-foreground">+{rows.length - BADGES}</span>}
    </span>
  )
}

/** At most this many lights run at once, and one from a sender to a receiver: of a burst, the rest are not shown at all. */
export const AT_ONCE = 3
/** A message older than this is one caught up on, not one just sent. */
export const OLD_MS = 10_000

export type Point = [number, number]

export type Leg = [Point, Point]

const lengthOf = ([a, b]: Leg) => Math.abs(b[0] - a[0]) + Math.abs(b[1] - a[1])
/** How long a light takes along these stretches, in milliseconds. */
export const travel = (legs: Leg[]) => Math.min(1500, Math.max(700, (legs.reduce((n, l) => n + lengthOf(l), 0) / 360) * 1000))

/** How far a light reaches to its sides (its glow) and past the ends of a stretch. */
const SIDE = 8
const HEAD = 4

/**
 * A light on its way along straight stretches in `box`. Each has a light of its own that shows nothing past its ends, so
 * the tail never cuts a corner. `done` is called when it arrives; what is returned ends it before.
 */
export function comet(box: HTMLElement, legs: Leg[], done: () => void, { tail, glow, over = travel(legs), gone = 0 }: { tail?: string; glow?: string; over?: number; /** How long it is under way already. */ gone?: number } = {}): () => void {
  const whole = legs.reduce((n, l) => n + lengthOf(l), 0)
  let delay = 0
  const parts = legs.map((leg) => {
    const [[x, y], [toX, toY]] = leg
    const [wide, high] = x === toX ? [SIDE, HEAD] : [HEAD, SIDE]
    const [left, top] = [Math.min(x, toX) - wide, Math.min(y, toY) - high]
    const clip = document.createElement('span')
    clip.className = 'absolute overflow-hidden'
    Object.assign(clip.style, { left: `${left}px`, top: `${top}px`, width: `${Math.abs(toX - x) + 2 * wide}px`, height: `${Math.abs(toY - y) + 2 * high}px` })
    clip.innerHTML = '<span class="absolute top-0 left-0 h-2 w-[34px] origin-[30px_4px] opacity-0"><span class="absolute top-[2.5px] left-0 h-[3px] w-[30px] rounded-full bg-linear-to-r from-transparent to-(--tail)"></span><span class="absolute top-0 right-0 size-2 rounded-full bg-foreground"></span></span>'
    const light = clip.firstElementChild as HTMLElement
    // lang:ok a colour
    light.style.setProperty('--tail', tail ?? 'color-mix(in oklab, var(--foreground) 60%, transparent)')
    if (glow) (light.lastElementChild as HTMLElement).style.boxShadow = `0 0 5px 1px ${glow}`
    box.append(clip)
    const turn = Math.atan2(toY - y, toX - x)
    // lang:ok a place
    const at = ([px, py]: Point) => ({ opacity: 1, transform: `translate(${px - left - 30}px, ${py - top - HEAD}px) rotate(${turn}rad)` })
    const duration = (over * lengthOf(leg)) / whole
    const run = light.animate([at(leg[0]), at(leg[1])], { delay, duration, easing: 'linear' })
    run.currentTime = gone
    delay += duration
    return { clip, run }
  })
  const end = () => (parts.forEach((p) => (p.run.cancel(), p.clip.remove())), done())
  parts.at(-1)!.run.onfinish = end
  return end
}

/** The way along the tree from one agent's row to another's: up from each to the first row above both. */
function way(root: HTMLElement, from: string, to: string): Point[][] | undefined {
  const row = (id: string) => root.querySelector<HTMLElement>(`[data-agent="${CSS.escape(id)}"]`)
  const chain = (id: string) => {
    const out = [id]
    for (let p = row(id)?.dataset.parent; p && !out.includes(p); p = row(p)?.dataset.parent) out.push(p)
    return out
  }
  const [ups, downs] = [chain(from), chain(to)]
  const top = ups.find((id) => downs.includes(id))
  if (!top) return undefined
  const origin = root.getBoundingClientRect()
  const spot = (id: string) => {
    const el = row(id)
    const disc = el?.querySelector('[data-disc]')?.getBoundingClientRect()
    if (!el || !disc) return undefined
    // Where the tree's line to this row runs down.
    const trunk = el.closest('li[data-tree]')!.getBoundingClientRect().left - origin.left + 42 + Number(el.dataset.level ?? 0) * 36
    return { left: disc.left - origin.left, y: disc.top + disc.height / 2 - origin.top, foot: disc.bottom - origin.top, x: disc.left + disc.width / 2 - origin.left, trunk }
  }
  const climb = (ids: string[]) => {
    const legs: Point[][] = []
    for (let i = 0; i + 1 < ids.length && ids[i] !== top; i++) {
      const [child, parent] = [spot(ids[i]!), spot(ids[i + 1]!)]
      if (!child || !parent) return undefined
      const corner: Point = [child.trunk, child.y]
      legs.push([[child.left, child.y], corner])
      if (ids[i + 1] === top) return { legs, end: corner }
      legs.push([corner, [child.trunk, parent.foot]])
    }
    return { legs, end: undefined }
  }
  const [up, down, above] = [climb(ups), climb(downs), spot(top)]
  if (!up || !down || !above) return undefined
  const foot: Point = [above.x, above.foot]
  return [...up.legs, [up.end ?? foot, down.end ?? foot], ...down.legs.reverse().map((l) => [...l].reverse())]
}

/**
 * The light that runs once along the tree from who sent a message to who got it. It draws into its own box, so a burst of
 * messages draws no row again. The rows say who they are with `data-agent`, `data-parent` and `data-level`.
 */
export function Lights({ at }: { at: HostLists }) {
  const box = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const flying = new Set<string>()
    return at.host.store.subscribe((s, was) => {
      const m = s.sent
      if (m === was.sent || !m?.from || !m.createdAt || was.messages[m.id] || flying.size >= AT_ONCE || matchMedia('(prefers-reduced-motion: reduce)').matches) return
      const root = box.current?.parentElement
      if (!root) return
      const age = Date.now() + s.clockSkewMs - Number(m.createdAt.seconds) * 1000
      const pair = `${m.from.id} ${m.toId}`
      if (age > OLD_MS || m.from.id === m.toId || flying.has(pair) || s.agents[m.from.id]?.runId !== s.agents[m.toId]?.runId) return
      const legs = way(root, m.from.id, m.toId)?.filter(([a, b]) => a![0] !== b![0] || a![1] !== b![1])
      if (!legs?.length) return
      flying.add(pair)
      comet(box.current!, legs as Leg[], () => flying.delete(pair))
    })
  }, [at.host])
  return <div ref={box} aria-hidden className="pointer-events-none absolute inset-0 overflow-hidden" />
}
