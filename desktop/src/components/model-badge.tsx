import { FlaskConical } from 'lucide-react'
import { modelLine } from '@/models'
import { modelVendor } from '@/vendor'
import { cn } from '@/lib/utils'
import { VendorIcon } from './vendor-icon'

/**
 * The model an agent runs on as one quiet line of text with the provider's mark: "Opus 5.5 · high". No pills. An agent on the
 * CLI's own default (the host does not know which model that is) reads "claude default". `effortInTip` leaves the effort out
 * of the line (a sidebar row is short) and puts it in the tooltip with the model's id. `account` is the added account's name,
 * drawn after the effort; the implicit default stays silent, so a single-account host looks as it did. `atis` (the latched
 * Claude experiment, when the caller chooses to pass it — agent cards and the composer's model button) draws only a small
 * flask by the model, its value in the flask's tooltip; the full `atis <value>` text stays in the agent's details.
 */
export function ModelBadge({ kind, model, effort, atis, account, className, iconClassName, effortInTip }: { kind: string; model: string; effort?: string; atis?: string; account?: string; className?: string; iconClassName?: string; effortInTip?: boolean }) {
  const base = modelLine({ kind, model, effort: effortInTip ? '' : (effort ?? '') })
  const line = account ? `${base} · ${account}` : base
  const experiment = atis ? `Running in a Claude A/B experiment (atis ${atis})` : ''
  return (
    <span className={cn('flex min-w-0 items-center gap-1 text-xs text-muted-foreground', className)} title={[model, effort, account ? `account ${account}` : ''].filter(Boolean).join(' · ') || undefined}>
      <VendorIcon kind={kind} vendor={modelVendor(kind, model)} className={iconClassName} />
      <span className="truncate">{line}</span>
      {experiment && (
        <span className="pointer-events-auto relative shrink-0" title={experiment} role="img" aria-label={experiment}>
          <FlaskConical aria-hidden className="size-3.5 text-state-needs" />
        </span>
      )}
    </span>
  )
}
