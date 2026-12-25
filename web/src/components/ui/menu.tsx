import { ContextMenu } from '@base-ui/react/context-menu'
import { Menu as Base } from '@base-ui/react/menu'
import { Check, ChevronRight, MoreHorizontal } from 'lucide-react'
import * as React from 'react'
import { cn } from '@/lib/utils'
import { tr } from '@/lang'
import { SkeletonLines } from './skeleton'

/**
 * One entry of a menu: an action, one that opens a second menu beside it (`submenu`: on hover, or with the right arrow, Enter
 * or a click; the left arrow and Esc close it), a line between groups, or a row of skeleton bars while what it lists is read.
 */
export type MenuEntry =
  | { label: string; onSelect: () => void; destructive?: boolean; disabled?: boolean; hint?: string; /** A mark before the label (a vendor's). */ icon?: React.ReactNode; /** Marks the entry that is current (a radio in a picker). */ checked?: boolean }
  | { label: string; submenu: MenuEntry[]; hint?: string; icon?: React.ReactNode; disabled?: boolean }
  | { heading: string }
  | { loading: string }
  | 'separator'

const POPUP =
  'z-50 min-w-56 max-w-[calc(100vw-1rem)] max-h-(--available-height) overflow-y-auto origin-(--transform-origin) rounded-2xl border bg-popover p-1.5 text-sm font-medium text-foreground shadow-2xl shadow-black/40 outline-none transition-[scale,opacity] duration-100 ease-out motion-reduce:transition-none data-ending-style:scale-95 data-ending-style:opacity-0 data-starting-style:scale-95 data-starting-style:opacity-0'
const ITEM =
  'flex cursor-default items-center gap-3 rounded-[10px] px-3 py-2 outline-none coarse:py-3 select-none data-disabled:opacity-50 data-highlighted:bg-accent data-highlighted:text-accent-foreground'

/** A row's name; one that can't be picked has why under it, to be read whole. */
const Named = ({ label, why }: { label: string; why?: string }) => (
  <span className="min-w-0 flex-1">
    {label}
    {why && <span className="block max-w-72 text-xs text-muted-foreground">{why}</span>}
  </span>
)

function Items({ entries }: { entries: MenuEntry[] }) {
  // A heading and the entries after it (to the next heading or line) are one labelled group.
  const out: React.ReactNode[] = []
  let group: React.ReactNode[] | undefined
  let label = ''
  const flush = (key: number) => {
    if (group) out.push(<Base.Group key={`g${key}`}><Base.GroupLabel className="px-3 pt-1.5 pb-1 text-[13px] font-semibold text-muted-foreground">{label}</Base.GroupLabel>{group}</Base.Group>)
    group = undefined
  }
  entries.forEach((e, i) => {
    if (e === 'separator') {
      flush(i)
      out.push(<Base.Separator key={i} className="mx-3 my-1.5 h-px bg-border" />)
    } else if ('heading' in e) {
      flush(i)
      group = []
      label = e.heading
    } else if ('loading' in e) {
      // A disabled item, not a live region: an ARIA menu takes only menuitem, group and separator children.
      const row = (
        <Base.Item key={i} disabled className={cn(ITEM, 'pointer-events-none')}>
          <SkeletonLines lines={2} className="flex-1 py-0" />
          <span className="sr-only">{tr(e.loading)}</span>
        </Base.Item>
      )
      if (group) group.push(row)
      else out.push(row)
    } else if ('submenu' in e) {
      const item = (
        <Base.SubmenuRoot key={i}>
          <Base.SubmenuTrigger disabled={e.disabled} label={e.label} className={cn(ITEM, 'data-popup-open:bg-accent')}>
            {e.icon}
            <Named label={e.label} why={e.disabled ? e.hint : undefined} />
            {!e.disabled && e.hint && <span className="max-w-40 truncate text-xs text-muted-foreground">{e.hint}</span>}
            <ChevronRight aria-hidden className="size-3.5 text-muted-foreground" />
          </Base.SubmenuTrigger>
          <Base.Portal>
            <Base.Positioner side="right" align="start" sideOffset={-2} alignOffset={-5} className="z-50">
              <Base.Popup className={POPUP}>
                <Items entries={e.submenu} />
              </Base.Popup>
            </Base.Positioner>
          </Base.Portal>
        </Base.SubmenuRoot>
      )
      if (group) group.push(item)
      else out.push(item)
    } else {
      const radio = e.checked !== undefined
      const item = (
        <Base.Item key={i} disabled={e.disabled} onClick={e.onSelect} {...(radio ? { role: 'menuitemradio', 'aria-checked': e.checked } : {})} className={cn(ITEM, e.destructive && 'text-destructive')}>
          {e.icon}
          <Named label={e.label} why={e.disabled ? e.hint : undefined} />
          {!e.disabled && e.hint && <span className="text-xs text-muted-foreground">{e.hint}</span>}
          {e.checked && <Check aria-hidden className="size-3.5" />}
        </Base.Item>
      )
      if (group) group.push(item)
      else out.push(item)
    }
  })
  flush(entries.length)
  return out
}

/** A menu behind a button (the ⋯ on a row, the footer's + and Hosts). */
export function ActionMenu({ entries, trigger, side = 'bottom', align = 'start', onOpenChange }: { entries: MenuEntry[]; trigger: React.ReactElement<Record<string, unknown>>; side?: 'top' | 'bottom' | 'left' | 'right'; align?: 'start' | 'center' | 'end'; /** Told when it opens or closes: a menu that lists what a host has reads it then. */ onOpenChange?: (open: boolean) => void }) {
  return (
    <Base.Root onOpenChange={(open) => onOpenChange?.(open)}>
      <Base.Trigger render={trigger} />
      <Base.Portal>
        <Base.Positioner side={side} align={align} sideOffset={4} className="z-50">
          <Base.Popup className={POPUP}>
            <Items entries={entries} />
          </Base.Popup>
        </Base.Positioner>
      </Base.Portal>
    </Base.Root>
  )
}

/** The ⋯ button that opens a row's menu: shown on hover and focus of the row (`group`), and always while open. */
export function MoreButton({ label, entries, className }: { label: string; entries: MenuEntry[]; className?: string }) {
  return (
    <ActionMenu
      entries={entries}
      trigger={
        <button
          type="button"
          aria-label={label}
          className={cn('grid size-6 shrink-0 place-items-center rounded text-muted-foreground opacity-0 outline-none coarse:size-9 coarse:opacity-100 group-hover:opacity-100 group-focus-within:opacity-100 hover:bg-muted hover:text-foreground focus-visible:opacity-100 focus-visible:ring-2 focus-visible:ring-ring data-popup-open:opacity-100', className)}
        >
          <MoreHorizontal className="size-4" />
        </button>
      }
    />
  )
}

/**
 * Right-click (or Shift+F10, or the menu key) anywhere in the children opens the same entries as the row's ⋯ button.
 * The children keep their own element: the trigger renders as a `div` around them.
 */
export function RowContextMenu({ entries, children, className }: { entries: MenuEntry[]; children: React.ReactNode; className?: string }) {
  return (
    <ContextMenu.Root>
      <ContextMenu.Trigger className={cn('[-webkit-touch-callout:none]', className)}>{children}</ContextMenu.Trigger>
      <ContextMenu.Portal>
        <ContextMenu.Positioner className="z-50">
          <ContextMenu.Popup className={POPUP}>
            <Items entries={entries} />
          </ContextMenu.Popup>
        </ContextMenu.Positioner>
      </ContextMenu.Portal>
    </ContextMenu.Root>
  )
}
