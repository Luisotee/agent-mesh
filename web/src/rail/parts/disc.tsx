import { Check, Clock, Cog, Moon, Pause, Square, X, type LucideIcon } from 'lucide-react'
import type { AgentStep } from '@/gen/agentmesh/v1/types_pb'
import { cn } from '@/lib/utils'
import type { Project } from '../lists'
import { BADGE_WORD, projectIcon, toneStyle, type Badge, type Status } from '../look'
import { Glyph, StepRing, useActs } from './activity'
import { t, tr } from '@/lang'

const BADGE: Record<Badge, { icon?: LucideIcon; className: string }> = {
  need: { className: 'bg-state-needs text-onneed' },
  working: { icon: Cog, className: 'bg-tone text-ink' },
  done: { icon: Check, className: 'bg-state-done text-ondone' },
  pause: { icon: Pause, className: 'bg-state-idle text-background' },
  failed: { icon: X, className: 'bg-state-idle text-background' },
  stopped: { icon: Square, className: 'bg-state-idle text-background' },
  later: { icon: Clock, className: 'bg-muted-foreground text-background' },
  idle: { icon: Moon, className: 'bg-foreground text-background' },
}

/** The turning arc of what is being made ready, around its parent. */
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

/**
 * An agent as a round mark: lit in the project's colour while it works, else an outline. A lead wears a crown, a worker
 * the ring of its task.
 */
export function Disc({ icon, size, lead = false, status, questions = 0, className, lit = status?.working ?? true, does, says, step }: { icon: LucideIcon; size: number; lead?: boolean; status?: Status; /** How many of its questions wait: from two on its mark counts them. */ questions?: number; className?: string; /** A lead is lit while anyone of its team works. */ lit?: boolean; /** The word for what it does, which gives it its icon. */ does?: string; /** The word its row says, which its badge says too. */ says?: string; step?: AgentStep }) {
  const badge = status?.badge
  const inner = size - 6
  const mark = Math.max(16, Math.round(size * 0.36))
  const B = badge && BADGE[badge].icon
  const acted = useActs(`${lit} ${does}`)
  const word = badge && (badge === 'need' ? BADGE_WORD.need : (says ?? BADGE_WORD[badge]))
  return (
    <span data-disc className={cn('relative grid shrink-0 place-items-center', className)} style={{ width: size, height: size }}>
      <span
        key={acted}
        className={cn('grid place-items-center rounded-full', !lit ? 'border border-tone/70 text-tone' : lead ? '[background:var(--rail-lead,var(--color-tone))] text-ink' : 'bg-tone text-ink', badge === 'need' && 'ring-2 ring-state-needs/35', acted > 0 && lit && 'animate-pop motion-reduce:animate-none')}
        style={{ width: inner, height: inner }}
      >
        <Glyph word={does} fallback={icon} acted={acted} size={inner * 0.45} />
      </span>
      {step !== undefined && <StepRing step={step} size={size} need={badge === 'need'} />}
      {lead && <Crown size={Math.round(size * 0.44)} />}
      {badge && (
        <span role="img" aria-label={tr(word!)} title={tr(word!)} className={cn('absolute -right-px -bottom-px grid place-items-center rounded-full text-[0.7em] font-extrabold ring-2 ring-(--under,var(--rail-tint))', BADGE[badge].className)} style={{ width: mark, height: mark, fontSize: mark * 0.68 }}>
          {B ? <B aria-hidden strokeWidth={3} style={{ width: mark * 0.6, height: mark * 0.6 }} /> : questions > 1 ? questions : '!'}
        </span>
      )}
    </span>
  )
}

/** How many wait for the user, or that something is new. */
export function Count({ n, className }: { n: number; className?: string }) {
  if (n === 0) return null
  return <span aria-label={t('{n} waiting for you', { n })} className={cn('grid h-[22px] min-w-[22px] place-items-center rounded-full bg-state-needs px-1.5 text-[13px] leading-none font-bold text-onneed tabular-nums', className)}>{n}</span>
}

/** Something new for the user, in what nothing waits for them. */
export const NewDot = ({ className }: { className?: string }) => <span role="img" aria-label={t('New for you')} title={t('New for you')} className={cn('size-2 shrink-0 rounded-full bg-foreground', className)} />

interface Marks { size: number; unread?: boolean; className?: string } // lang:ok: type
/** Something new in what nothing of it asks; what its leads are at is on the badges under it. */
const Mark = ({ unread }: Marks) => (unread ? <NewDot className="absolute -top-1 -right-1 size-3 ring-3 ring-background" /> : null)

/** A super project folded to one tile: its repos' icons, or only their colours when there are many. */
export function GroupTile({ project: p, projects, ...marks }: Marks & { project: Project; projects: Project[] }) {
  const { size, className } = marks
  const few = p.parts.length <= 4
  return (
    <span className={cn('relative grid shrink-0 place-items-center', className)} style={{ width: size, height: size }}>
      <span className={cn('grid size-full place-content-center gap-[3px] bg-disc', few ? 'grid-cols-[auto_auto]' : 'grid-cols-[auto_auto_auto]')} style={{ borderRadius: size * 0.29 }}>
        {p.parts.slice(0, 9).map((x) => {
          const Icon = projectIcon(x, projects)
          const edge = size * (few ? 0.35 : 0.21)
          return <span key={x.key} style={{ ...toneStyle(x, projects), width: edge, height: edge }} className="grid place-items-center rounded-[4px] bg-tone text-ink">{few && <Icon aria-hidden style={{ width: edge * 0.62, height: edge * 0.62 }} strokeWidth={2.2} />}</span>
        })}
      </span>
      <Mark {...marks} />
    </span>
  )
}

/** A project's tile: its icon on its colour. */
export function Tile({ icon: Icon, hollow = false, ...marks }: Marks & { icon: LucideIcon; /** Only its outline, for the leads across a super project. */ hollow?: boolean }) {
  const { size, className } = marks
  return (
    <span className={cn('relative grid shrink-0 place-items-center', className)} style={{ width: size, height: size }}>
      <span className={cn('grid size-full place-items-center', hollow ? 'border-2 border-tone text-tone' : 'bg-tone text-ink')} style={{ borderRadius: size * 0.29 }}>
        <Icon aria-hidden style={{ width: size * 0.5, height: size * 0.5 }} strokeWidth={2} />
      </span>
      <Mark {...marks} />
    </span>
  )
}
