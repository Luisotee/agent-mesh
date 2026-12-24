import { Toggle } from '@base-ui/react/toggle'
import { ToggleGroup as BaseToggleGroup } from '@base-ui/react/toggle-group'
import * as React from 'react'
import { cn } from '@/lib/utils'

/**
 * A row of segments with one chosen: the value is a single string (Base UI's group holds a list; this keeps the one and
 * ignores a click on the chosen segment, so something is always chosen).
 */
export function Segments<Value extends string>({ value, onValueChange, label, className, children, disabled }: { value: Value | undefined; onValueChange: (v: Value) => void; label: string; className?: string; children: React.ReactNode; disabled?: boolean }) {
  return (
    <BaseToggleGroup<Value>
      value={value ? [value] : []}
      onValueChange={(v) => {
        const next = v.find((x) => x !== value)
        if (next) onValueChange(next)
      }}
      aria-label={label}
      disabled={disabled}
      className={cn('flex min-w-0 items-center gap-0.5 rounded-md bg-muted p-0.5', className)}
    >
      {children}
    </BaseToggleGroup>
  )
}

export function Segment<Value extends string>({ value, className, ...props }: { value: Value } & Omit<React.ComponentProps<typeof Toggle<Value>>, 'value'>) {
  return (
    <Toggle<Value>
      value={value}
      className={cn('flex h-6 min-w-0 flex-1 items-center justify-center gap-1 truncate rounded px-1.5 text-xs text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring data-disabled:opacity-50 data-pressed:bg-background data-pressed:text-foreground data-pressed:shadow-sm coarse:h-11', className)}
      {...props}
    />
  )
}
