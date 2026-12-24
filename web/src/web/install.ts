import { useSyncExternalStore } from 'react'

/**
 * Installing the web client as an app (a PWA). Chromium offers it through `beforeinstallprompt`, which the page keeps
 * until the user asks (About's "Install as an app"); Safari has no such event, so there the page says how
 * (Share, Add to Home Screen) when the page is not already installed.
 */
interface InstallPrompt extends Event {
  prompt(): Promise<void>
  userChoice: Promise<{ outcome: 'accepted' | 'dismissed' }>
}

let deferred: InstallPrompt | undefined
const listeners = new Set<() => void>()
const set = (p: InstallPrompt | undefined) => {
  deferred = p
  listeners.forEach((f) => f())
}

/** Starts listening; called once when the web client starts. */
export function watchInstall(): void {
  window.addEventListener('beforeinstallprompt', (e) => {
    e.preventDefault()
    set(e as InstallPrompt)
  })
  window.addEventListener('appinstalled', () => set(undefined))
}

/** True once the page runs as an installed app (its own window or the Home Screen). */
export function isInstalled(): boolean {
  return window.matchMedia('(display-mode: standalone)').matches || (navigator as Navigator & { standalone?: boolean }).standalone === true
}

/** What the page offers: the browser's own install, or the words for Safari's, or nothing (installed already, or no way). */
export function installOffer(ua: string = navigator.userAgent): 'prompt' | 'ios' | undefined {
  if (isInstalled()) return undefined
  if (deferred) return 'prompt'
  return /iPhone|iPad|iPod/.test(ua) || (/Macintosh/.test(ua) && navigator.maxTouchPoints > 1) ? 'ios' : undefined
}

/** Asks the browser to install the page. */
export async function install(): Promise<void> {
  const p = deferred
  if (!p) return
  set(undefined)
  await p.prompt()
  await p.userChoice
}

export const useInstallOffer = () => useSyncExternalStore((f) => (listeners.add(f), () => void listeners.delete(f)), () => installOffer())
