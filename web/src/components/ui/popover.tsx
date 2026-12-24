import { Popover as Base } from '@base-ui/react/popover'
import * as React from 'react'
import { cn } from '@/lib/utils'

/** A panel that opens from a button and holds controls (a menu holds only actions): the model picker. */
export function Popover({ trigger, children, side = 'top', align = 'start', onOpenChange, className }: { trigger: React.ReactElement<Record<string, unknown>>; children: React.ReactNode; side?: 'top' | 'bottom' | 'left' | 'right'; align?: 'start' | 'center' | 'end'; onOpenChange?: (open: boolean) => void; className?: string }) {
  return (
    <Base.Root onOpenChange={(open) => onOpenChange?.(open)}>
      <Base.Trigger render={trigger} />
      <Base.Portal>
        <Base.Positioner side={side} align={align} sideOffset={4} className="z-50">
          <Base.Popup
            className={cn(
              'w-72 max-w-[calc(100vw-1rem)] origin-(--transform-origin) rounded-2xl border bg-popover p-2 text-sm text-foreground shadow-2xl shadow-black/40 outline-none transition-[scale,opacity] duration-100 ease-out motion-reduce:transition-none data-ending-style:scale-95 data-ending-style:opacity-0 data-starting-style:scale-95 data-starting-style:opacity-0',
              className,
            )}
          >
            {children}
          </Base.Popup>
        </Base.Positioner>
      </Base.Portal>
    </Base.Root>
  )
}
