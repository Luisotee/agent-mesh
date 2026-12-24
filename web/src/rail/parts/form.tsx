import { Switch } from '@base-ui/react/switch'
import { useId, type ReactNode } from 'react'
import { cn } from '@/lib/utils'

export function Toggle({ on, onChange, disabled, ...rest }: { on: boolean; onChange: (v: boolean) => void; disabled?: boolean; id?: string; 'aria-label'?: string; 'aria-describedby'?: string }) {
  return (
    <Switch.Root checked={on} onCheckedChange={onChange} disabled={disabled} {...rest} className="relative inline-flex h-[26px] w-11 shrink-0 cursor-pointer items-center rounded-full bg-disc p-[3px] transition-colors duration-150 data-checked:bg-primary data-disabled:cursor-default data-disabled:opacity-50 coarse:after:absolute coarse:after:-inset-2">
      <Switch.Thumb className="size-5 rounded-full bg-foreground transition-transform duration-150 ease-out data-checked:translate-x-[18px] data-checked:bg-primary-foreground motion-reduce:transition-none" />
    </Switch.Root>
  )
}

/** A choice of on or off, with its name and what it does beside it. */
export function SwitchRow({ label, note, on, onChange, disabled, className }: { label: ReactNode; note?: ReactNode; on: boolean; onChange: (v: boolean) => void; disabled?: boolean; className?: string }) {
  const id = useId()
  return (
    <div className={cn('flex items-center gap-4', className)}>
      <label htmlFor={id} className="flex min-w-0 flex-1 cursor-pointer flex-col text-sm">
        <span className="font-medium">{label}</span>
        {note && <span id={`${id}-note`} className="text-[13px] text-muted-foreground">{note}</span>}
      </label>
      <Toggle id={id} aria-describedby={note ? `${id}-note` : undefined} on={on} onChange={onChange} disabled={disabled} />
    </div>
  )
}
