import '@testing-library/jest-dom/vitest'
import { cleanup } from '@testing-library/react'
import { afterEach, vi } from 'vitest'

// jsdom has no matchMedia: `viewport.ts` asks it for the window's layout (and whether the pointer is coarse).
// Answer from the jsdom window's width, as a browser would; a fine pointer, never standalone.
if (typeof window !== 'undefined' && !window.matchMedia) {
  window.matchMedia = (query: string): MediaQueryList => {
    const max = /\(max-width:\s*(\d+)px\)/.exec(query)
    const min = /\(min-width:\s*(\d+)px\)/.exec(query)
    const matches = (max ? window.innerWidth <= Number(max[1]) : true) && (min ? window.innerWidth >= Number(min[1]) : true) && !/pointer:\s*coarse/.test(query) && !/display-mode:\s*standalone/.test(query)
    const list = {
      matches,
      media: query,
      onchange: null,
      addListener: vi.fn(),
      removeListener: vi.fn(),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      dispatchEvent: vi.fn(() => false),
    } as unknown as MediaQueryList
    return list
  }
}

// jsdom has no canvas or createImageBitmap: `attachments.ts` thumbnail() needs both to draw an image's preview.
// Stub just enough for a thumbnail to come out as a data URL, as a browser's would.
if (typeof window !== 'undefined') {
  if (!('createImageBitmap' in window)) {
    ;(window as unknown as { createImageBitmap: unknown }).createImageBitmap = async () => ({ width: 10, height: 10, close: () => {} })
  }
  const proto = window.HTMLCanvasElement?.prototype as unknown as { getContext?: unknown; toDataURL?: unknown } | undefined
  // jsdom's own getContext is not implemented (it logs and yields nothing), so replace it outright.
  if (proto) proto.getContext = () => ({ drawImage: () => {} })
  if (proto) proto.toDataURL = () => 'data:image/webp;base64,stub'
}

// jsdom's window is 1024 wide, a tablet layout (the sidebar is a rail there, with no footer):
// these suites were written for Electron's desktop window, so widen jsdom's to one.
try { Object.defineProperty(window, 'innerWidth', { value: 1280, configurable: true }) } catch { /* already wide enough */ }

// jsdom has no ResizeObserver (the dock observes its width): no size ever changes under a test, so nothing to report.
if (typeof window !== 'undefined' && !('ResizeObserver' in window)) {
  class ResizeObserverStub {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  }
  ;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
  ;(globalThis as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
}

// jsdom has no scrollIntoView (the pairing panel scrolls a made link into view): a no-op is all a test can see.
if (typeof window !== 'undefined' && window.HTMLElement && !window.HTMLElement.prototype.scrollIntoView) {
  window.HTMLElement.prototype.scrollIntoView = () => {}
}

// The window's layout is kept in localStorage (`layout.ts`): none of it may leak into the next test.
afterEach(() => {
  cleanup()
  if (typeof localStorage !== 'undefined') localStorage.clear()
})
