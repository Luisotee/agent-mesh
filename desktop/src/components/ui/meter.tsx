import { Meter as Base } from '@base-ui/react/meter'
import { cn } from '@/lib/utils'

export type MeterTone = 'ok' | 'warn' | 'over'

const TONE: Record<MeterTone, string> = { ok: 'bg-state-done', warn: 'bg-state-needs', over: 'bg-destructive' }

/**
 * A small bar for a share of a quota (0 to 100): green, amber when it runs ahead of its window, red near the stop reserve.
 * `mark` is the reserve line, where the host starts nothing new, as a percentage: the bar past it is a red-tinted zone, which a
 * fill that reaches it covers; none at 0 or at 100 or more.
 */
export function Meter({ label, value, tone, mark, valueText, className }: { label: string; value: number; tone: MeterTone; mark?: number; /** What a screen reader says of the value (the window, its reset, the reserve). */ valueText?: string; className?: string }) {
  const v = Math.min(100, Math.max(0, value))
  const reserve = mark !== undefined && mark > 0 && mark < 100 ? mark : undefined
  return (
    <Base.Root value={v} aria-label={label} getAriaValueText={valueText ? () => valueText : undefined} className={cn('relative min-w-0', className)}>
      <Base.Track className="relative h-1.5 overflow-hidden rounded-full bg-muted">
        {reserve !== undefined && <span aria-hidden data-testid="meter-reserve" style={{ left: `${reserve}%` }} className="absolute inset-y-0 right-0 bg-destructive/55" />}
        <Base.Indicator className={cn('relative h-full rounded-full', TONE[tone])} />
      </Base.Track>
    </Base.Root>
  )
}
