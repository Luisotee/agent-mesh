/**
 * Installing the web client as an app (a PWA). Chromium offers it through `beforeinstallprompt`, which the page keeps
 * until the user asks (the palette's "Install as an app"); Safari has no such event, so there the palette says how
 * (Share, Add to Home Screen) when the page is not already installed.
 */
interface InstallPrompt extends Event {
  prompt(): Promise<void>
  userChoice: Promise<{ outcome: 'accepted' | 'dismissed' }>
}

let deferred: InstallPrompt | undefined

/** Starts listening; called once when the web client starts. */
export function watchInstall(): void {
  window.addEventListener('beforeinstallprompt', (e) => {
    e.preventDefault()
    deferred = e as InstallPrompt
  })
  window.addEventListener('appinstalled', () => (deferred = undefined))
}

/** True once the page runs as an installed app (its own window or the Home Screen). */
export function isInstalled(): boolean {
  return window.matchMedia('(display-mode: standalone)').matches || (navigator as Navigator & { standalone?: boolean }).standalone === true
}

/** What the palette offers: the browser's own install, or the words for Safari's, or nothing (installed already, or no way). */
export function installOffer(ua: string = navigator.userAgent): 'prompt' | 'ios' | undefined {
  if (isInstalled()) return undefined
  if (deferred) return 'prompt'
  return /iPhone|iPad|iPod/.test(ua) || (/Macintosh/.test(ua) && navigator.maxTouchPoints > 1) ? 'ios' : undefined
}

/** Asks the browser to install the page. */
export async function install(): Promise<void> {
  const p = deferred
  if (!p) return
  deferred = undefined
  await p.prompt()
  await p.userChoice
}
