import { useSyncExternalStore } from 'react'

/**
 * How much room the window has, in three layouts (the web client's; Electron always has `desktop`, whatever its window's
 * width, since its window has a minimum). `phone`: one column, the sidebar a drawer and the side panel a sheet.
 * `tablet`: the sidebar a strip of icons (its drawer opens over the content) and the side panel a sheet. `desktop`: the
 * sidebar, the main pane and the side panel side by side.
 */
export type Layout = 'phone' | 'tablet' | 'desktop'

export const PHONE_MAX = 767
export const TABLET_MAX = 1099

export function layoutFor(width: number): Layout {
  return width <= PHONE_MAX ? 'phone' : width <= TABLET_MAX ? 'tablet' : 'desktop'
}

const queries = () => [`(max-width: ${PHONE_MAX}px)`, `(max-width: ${TABLET_MAX}px)`].map((q) => window.matchMedia(q))

function subscribe(cb: () => void): () => void {
  const qs = queries()
  qs.forEach((q) => q.addEventListener('change', cb))
  return () => qs.forEach((q) => q.removeEventListener('change', cb))
}

/** The window's layout, now and as it is resized or turned. */
export function useViewportLayout(): Layout {
  return useSyncExternalStore(subscribe, () => layoutFor(window.innerWidth), () => 'desktop')
}

/** Whether the main pointer is a finger (a phone or a tablet): the controls get bigger targets and no hover-only parts. */
export function useCoarsePointer(): boolean {
  return useSyncExternalStore(
    (cb) => {
      const q = window.matchMedia('(pointer: coarse)')
      q.addEventListener('change', cb)
      return () => q.removeEventListener('change', cb)
    },
    () => window.matchMedia('(pointer: coarse)').matches,
    () => false,
  )
}
