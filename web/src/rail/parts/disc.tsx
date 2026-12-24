import { Check, Clock, Moon, Pause, Square, X, type LucideIcon } from 'lucide-react'
import { cn } from '@/lib/utils'
import { BADGE_WORD, type Badge, type Status } from '../look'

const BADGE: Record<Badge, { icon?: LucideIcon; className: string }> = {
  need: { className: 'bg-state-needs text-onneed' },
  done: { icon: Check, className: 'bg-state-done text-ondone' },
  pause: { icon: Pause, className: 'bg-state-idle text-background' },
  failed: { icon: X, className: 'bg-state-idle text-background' },
  stopped: { icon: Square, className: 'bg-state-idle text-background' },
  later: { icon: Clock, className: 'bg-foreground text-background' },
  idle: { icon: Moon, className: 'bg-foreground text-background' },
}

/** The turning arc of what is at work, around its parent. Every sign of activity is this one part. */
export function Working({ size, className }: { size: number; className?: string }) {
  const r = size / 2 - 1.3
  return (
    <svg aria-hidden viewBox={`0 0 ${size} ${size}`} style={{ width: size, height: size }} className={cn('pointer-events-none absolute animate-turn fill-none stroke-foreground motion-reduce:animate-none', className)}>
      <circle cx={size / 2} cy={size / 2} r={r} strokeWidth="2.4" strokeLinecap="round" pathLength="100" strokeDasharray="30 100" transform={`rotate(-110 ${size / 2} ${size / 2})`} />
    </svg>
  )
}

export function Crown({ size }: { size: number }) {
  return (
    <svg aria-hidden viewBox="0 0 24 24" style={{ width: size, height: size }} className="pointer-events-none absolute -top-[6%] -left-[8%] -rotate-20 fill-foreground">
      <path d="M2 6.5 7.2 11 12 3.5l4.8 7.5L22 6.5 19.6 19H4.4z" />
    </svg>
  )
}

/** An agent as a round mark: a lead's is filled with the project's colour and wears a crown. */
export function Disc({ icon: Icon, size, lead = false, status, className }: { icon: LucideIcon; size: number; lead?: boolean; status?: Status; className?: string }) {
  const badge = status?.badge
  const inner = size - 6
  const mark = Math.max(16, Math.round(size * 0.36))
  const B = badge && BADGE[badge].icon
  return (
    <span className={cn('relative grid shrink-0 place-items-center', className)} style={{ width: size, height: size }}>
      <span
        className={cn('grid place-items-center rounded-full', lead ? 'bg-tone text-ink' : 'bg-disc text-tone', badge === 'need' && 'ring-2 ring-state-needs/35')}
        style={{ width: inner, height: inner }}
      >
        <Icon aria-hidden style={{ width: inner * 0.42, height: inner * 0.42 }} strokeWidth={2} />
      </span>
      {status?.working && <Working size={size} className="inset-0" />}
      {lead && <Crown size={Math.round(size * 0.44)} />}
      {badge && (
        <span role="img" aria-label={BADGE_WORD[badge]} title={BADGE_WORD[badge]} className={cn('absolute -right-px -bottom-px grid place-items-center rounded-full text-[0.7em] font-extrabold ring-2 ring-(--under,var(--rail-tint))', BADGE[badge].className)} style={{ width: mark, height: mark, fontSize: mark * 0.68 }}>
          {B ? <B aria-hidden strokeWidth={3} style={{ width: mark * 0.6, height: mark * 0.6 }} /> : '!'}
        </span>
      )}
    </span>
  )
}

/** How many wait for the user, or that something is new. */
export function Count({ n, className }: { n: number; className?: string }) {
  if (n === 0) return null
  return <span aria-label={`${n} waiting for you`} className={cn('grid h-[22px] min-w-[22px] place-items-center rounded-full bg-state-needs px-1.5 text-[13px] leading-none font-bold text-onneed tabular-nums', className)}>{n}</span>
}

/** A project's tile: its icon on its colour, how many of its agents wait, and the arc while one is at work. */
export function Tile({ icon: Icon, size, needs = 0, working = false, className }: { icon: LucideIcon; size: number; needs?: number; working?: boolean; className?: string }) {
  return (
    <span className={cn('relative grid shrink-0 place-items-center', className)} style={{ width: size, height: size }}>
      {working && <Working size={Math.round(size * 1.34)} />}
      <span className="grid size-full place-items-center bg-tone text-ink" style={{ borderRadius: size * 0.29 }}>
        <Icon aria-hidden style={{ width: size * 0.5, height: size * 0.5 }} strokeWidth={2} />
      </span>
      <Count n={needs} className="absolute -top-2 -right-2" />
    </span>
  )
}
