import { useEffect } from 'react'

/**
 * The on-screen keyboard covers the bottom of the page without resizing the layout viewport (iOS Safari, and Chrome
 * with the keyboard overlaying): `visualViewport` is what is left, so the gap under it is published as `--keyboard-inset`,
 * which the app's frame pads its bottom with. The composer and the terminal, at the bottom of the frame, stay in view.
 */
export function useKeyboardInset(): void {
  useEffect(() => {
    const vv = window.visualViewport
    if (!vv) return
    const root = document.documentElement
    const set = () => {
      // A pinch zoom shrinks the visual viewport too, and is no keyboard: while zoomed there is no inset.
      const gap = vv.scale > 1.01 ? 0 : Math.max(0, Math.round(window.innerHeight - vv.height - vv.offsetTop))
      root.style.setProperty('--keyboard-inset', gap > 80 ? `${gap}px` : '0px')
    }
    set()
    vv.addEventListener('resize', set)
    vv.addEventListener('scroll', set)
    return () => {
      vv.removeEventListener('resize', set)
      vv.removeEventListener('scroll', set)
      root.style.removeProperty('--keyboard-inset')
    }
  }, [])
}
