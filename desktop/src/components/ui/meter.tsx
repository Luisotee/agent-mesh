import { Meter as Base } from '@base-ui/react/meter'
import { cn } from '@/lib/utils'

export type MeterTone = 'ok' | 'warn' | 'over'

const TONE: Record<MeterTone, string> = { ok: 'stroke-state-done', warn: 'stroke-state-needs', over: 'stroke-destructive' }

const R = 8
const CIRCLE = 2 * Math.PI * R

/** An arc of the ring from `from` to `to` (0 to 100, clockwise from the top): a dash of the circle, `pathLength` free. */
function Arc({ from, to, className }: { from: number; to: number; className: string }) {
  const len = Math.max(0, to - from)
  if (len <= 0) return null
  return (
    <circle
      cx="10"
      cy="10"
      r={R}
      fill="none"
      strokeWidth="3"
      strokeDasharray={`${(len / 100) * CIRCLE} ${CIRCLE}`}
      strokeDashoffset={-(from / 100) * CIRCLE}
      className={className}
    />
  )
}

/**
 * A small ring for a share of a quota (0 to 100): green, amber when it runs ahead of its window, red near the stop reserve. A ring
 * keeps its size where a bar takes what a row leaves over. `mark` is the reserve, where the host starts nothing new, as a
 * percentage: the ring past it is a red-tinted arc, which a fill that reaches it covers; none at 0 or at 100 or more.
 */
export function Meter({ label, value, tone, mark, valueText, className }: { label: string; value: number; tone: MeterTone; mark?: number; /** What a screen reader says of the value (the window, its reset, the reserve). */ valueText?: string; className?: string }) {
  const v = Math.min(100, Math.max(0, value))
  const reserve = mark !== undefined && mark > 0 && mark < 100 ? mark : undefined
  return (
    <Base.Root value={v} aria-label={label} getAriaValueText={valueText ? () => valueText : undefined} className={cn('relative size-5 shrink-0', className)}>
      <svg aria-hidden viewBox="0 0 20 20" className="size-full -rotate-90">
        <circle cx="10" cy="10" r={R} fill="none" strokeWidth="3" className="stroke-muted" />
        {reserve !== undefined && <Arc from={reserve} to={100} className="stroke-destructive/55" />}
        <Arc from={0} to={v} className={TONE[tone]} />
      </svg>
    </Base.Root>
  )
}
