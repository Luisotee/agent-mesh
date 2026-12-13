import { modelLine } from '@/models'
import { modelVendor } from '@/vendor'
import { cn } from '@/lib/utils'
import { VendorIcon } from './vendor-icon'

/**
 * The model an agent runs on as one quiet line of text with the provider's mark: "Opus 5.5 · high". No pills. An agent on the
 * CLI's own default (the host does not know which model that is) reads "claude default". `effortInTip` leaves the effort out
 * of the line (a sidebar row is short) and puts it in the tooltip with the model's id. `account` is the added account's name,
 * drawn after the effort; the implicit default stays silent, so a single-account host looks as it did.
 */
export function ModelBadge({ kind, model, effort, atis, account, className, iconClassName, effortInTip }: { kind: string; model: string; effort?: string; atis?: string; account?: string; className?: string; iconClassName?: string; effortInTip?: boolean }) {
  const base = modelLine({ kind, model, effort: effortInTip ? '' : (effort ?? ''), atis })
  const line = account ? `${base} · ${account}` : base
  return (
    <span className={cn('flex min-w-0 items-center gap-1 text-xs text-muted-foreground', className)} title={[model, effort, account ? `account ${account}` : '', atis ? `atis ${atis}` : ''].filter(Boolean).join(' · ') || undefined}>
      <VendorIcon kind={kind} vendor={modelVendor(kind, model)} className={iconClassName} />
      <span className="truncate">{line}</span>
    </span>
  )
}
