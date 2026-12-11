import { modelLine } from '@/models'
import { modelVendor } from '@/vendor'
import { cn } from '@/lib/utils'
import { VendorIcon } from './vendor-icon'

/**
 * The model an agent runs on as one quiet line of text with the provider's mark: "Opus 5.5 · high". No pills. An agent on the
 * CLI's own default (the host does not know which model that is) reads "claude default". `effortInTip` leaves the effort out
 * of the line (a sidebar row is short) and puts it in the tooltip with the model's id. `dense` is for a card's second line: the
 * model's label is what gives way (it ends in an ellipsis), the effort stays whole.
 */
export function ModelBadge({ kind, model, effort, atis, className, iconClassName, effortInTip, dense }: { kind: string; model: string; effort?: string; atis?: string; className?: string; iconClassName?: string; effortInTip?: boolean; dense?: boolean }) {
  const line = modelLine({ kind, model, effort: effortInTip || dense ? '' : (effort ?? ''), atis: dense ? '' : atis })
  const title = [model, effort, atis ? `atis ${atis}` : ''].filter(Boolean).join(' · ') || undefined
  if (dense) {
    return (
      <span className={cn('flex min-w-0 items-center gap-1 text-xs text-muted-foreground', className)} title={title}>
        <VendorIcon kind={kind} vendor={modelVendor(kind, model)} className={iconClassName} />
        <span className="min-w-0 truncate">{line}</span>
        {effort && <span className="shrink-0">· {effort}</span>}
        {atis && <span className="shrink-0">· atis {atis}</span>}
      </span>
    )
  }
  return (
    <span className={cn('flex min-w-0 items-center gap-1 text-xs text-muted-foreground', className)} title={title}>
      <VendorIcon kind={kind} vendor={modelVendor(kind, model)} className={iconClassName} />
      <span className="truncate">{line}</span>
    </span>
  )
}
