import { Chip, Chips } from '@/components/ui/chip'
import { modelLabel } from '@/models'
import { modelVendor } from '@/vendor'
import { cn } from '@/lib/utils'
import { VendorIcon } from './vendor-icon'

/**
 * The model an agent runs on, as a short label with the provider's mark, and its effort beside it as a chip. An agent
 * on the CLI's own default (the host does not know which model that is) reads "CLI default", with the CLI's name.
 */
export function ModelBadge({ kind, model, effort, className, iconClassName }: { kind: string; model: string; effort?: string; className?: string; iconClassName?: string }) {
  const label = model ? modelLabel(model) : `${kind || 'CLI'} default`
  return (
    <Chips className={cn('min-w-0', className)}>
      <VendorIcon kind={kind} vendor={modelVendor(kind, model)} className={iconClassName} />
      <Chip title={model || undefined}>{label}</Chip>
      {effort && <Chip>{effort}</Chip>}
    </Chips>
  )
}
