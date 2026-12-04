import { Meter as Base } from '@base-ui/react/meter'
import { cn } from '@/lib/utils'

export type MeterTone = 'ok' | 'warn' | 'over'

const TONE: Record<MeterTone, string> = { ok: 'bg-state-done', warn: 'bg-state-needs', over: 'bg-destructive' }

/**
 * A small bar for a share of a quota (0 to 100): green, amber when it runs ahead of its window, red near the stop reserve.
 * `mark` is a tick at a point of the bar (the reserve line: where the host starts nothing new), as a percentage; none at 0 or
 * 100 or more. `thin` is the footer's hairline height.
 */
export function Meter({ label, value, tone, mark, valueText, thin, className }: { label: string; value: number; tone: MeterTone; mark?: number; thin?: boolean; /** What a screen reader says of the value (the window, its reset, the reserve). */ valueText?: string; className?: string }) {
  const v = Math.min(100, Math.max(0, value))
  return (
    <Base.Root value={v} aria-label={label} getAriaValueText={valueText ? () => valueText : undefined} className={cn('relative min-w-0', className)}>
      <Base.Track className={cn('overflow-hidden rounded-full bg-muted', thin ? 'h-1' : 'h-1.5')}>
        <Base.Indicator className={cn('h-full rounded-full', TONE[tone])} />
      </Base.Track>
      {mark !== undefined && mark > 0 && mark < 100 && <span aria-hidden data-testid="meter-mark" style={{ left: `${mark}%` }} className="absolute -top-0.5 -bottom-0.5 w-0.5 -translate-x-1/2 rounded-full bg-foreground/70" />}
    </Base.Root>
  )
}
