import { Dialog as Base } from '@base-ui/react/dialog'
import * as React from 'react'
import { cn } from '@/lib/utils'

const SIDES = {
  left: 'inset-y-0 left-0 w-[min(20rem,88vw)] border-r pt-[env(safe-area-inset-top)] pb-[env(safe-area-inset-bottom)] pl-[env(safe-area-inset-left)] data-ending-style:-translate-x-full data-starting-style:-translate-x-full',
  right: 'inset-y-0 right-0 w-[min(22rem,88vw)] border-l pt-[env(safe-area-inset-top)] pb-[env(safe-area-inset-bottom)] pr-[env(safe-area-inset-right)] data-ending-style:translate-x-full data-starting-style:translate-x-full',
  bottom: 'inset-x-0 bottom-0 max-h-[85dvh] rounded-t-xl border-t pb-[env(safe-area-inset-bottom)] data-ending-style:translate-y-full data-starting-style:translate-y-full',
} as const

/**
 * A panel that slides over the content from an edge: the sidebar's drawer, the side panel's sheet where the window has
 * no room beside the open agent. It is a modal dialog (focus kept inside, Esc and a tap outside close it).
 */
export function Sheet({ open, onOpenChange, side, label, className, children }: { open: boolean; onOpenChange: (open: boolean) => void; side: keyof typeof SIDES; label: string; className?: string; children: React.ReactNode }) {
  return (
    <Base.Root open={open} onOpenChange={onOpenChange}>
      <Base.Portal>
        <Base.Backdrop className="fixed inset-0 z-40 bg-black/60 transition-opacity duration-150 data-ending-style:opacity-0 data-starting-style:opacity-0 motion-reduce:transition-none" />
        <Base.Popup
          aria-label={label}
          // A touch opens it without putting the cursor in its first field, which would raise the on-screen keyboard.
          initialFocus={(type) => type !== 'touch'}
          className={cn('fixed z-50 flex flex-col bg-surface shadow-xl outline-none transition-transform duration-200 ease-out motion-reduce:transition-none', SIDES[side], className)}
        >
          <Base.Title className="sr-only">{label}</Base.Title>
          {children}
        </Base.Popup>
      </Base.Portal>
    </Base.Root>
  )
}
