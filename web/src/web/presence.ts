import type { HostRuntime } from '@/model'
import { setPresence } from '@/actions'

/**
 * Tells the hosts while a person is at this computer (`SetPresence`), so they hold the phone's notifications: input in
 * the last five minutes and the screen not locked, in a browser that can show a notification. Chromium says so for the
 * whole computer once the user allows it in Settings; elsewhere only input in this page counts, so the phone rings.
 */

/** How often it is looked at, and said again while someone is there (the host forgets after 150 s). */
const EVERY = 30_000
/** Idle this long, the person has left; less is someone reading. */
const AWAY = 5 * 60_000

/** The Idle Detection API, which TypeScript's DOM types lack. */
interface Detector extends EventTarget {
  userState: 'active' | 'idle' | null
  screenState: 'locked' | 'unlocked' | null
  start(options: { threshold: number }): Promise<void>
}
interface DetectorClass {
  new (): Detector
  requestPermission(): Promise<PermissionState>
}
const detectors = (): DetectorClass | undefined => (window as { IdleDetector?: DetectorClass }).IdleDetector

export type IdleAccess = 'unsupported' | 'prompt' | 'granted' | 'denied'
export async function idleAccess(): Promise<IdleAccess> {
  if (!detectors()) return 'unsupported'
  try {
    return (await navigator.permissions.query({ name: 'idle-detection' as PermissionName })).state
  } catch {
    return 'unsupported'
  }
}

let detector: Detector | undefined
let touched = -1e12
let look = () => {}

/** Starts the system's detector where it is already allowed: it never asks. */
async function detect(): Promise<void> {
  const Detector = detectors()
  if (detector || !Detector || (await idleAccess()) !== 'granted') return
  const d = new Detector()
  d.addEventListener('change', () => look())
  await d.start({ threshold: AWAY })
  detector = d
}

/** Asks the browser for it; this must run in a click. */
export async function askIdle(): Promise<void> {
  await detectors()?.requestPermission()
  await detect()
  look()
}

/** A phone's or a tablet's browser is no computer: the phone would hold its own notifications back. */
const computer = (): boolean => matchMedia('(pointer: fine)').matches // lang:ok: a media query

const present = (): boolean => {
  if (!computer() || typeof Notification === 'undefined' || Notification.permission !== 'granted') return false
  if (detector?.screenState === 'locked') return false
  const here = performance.now() - touched < AWAY
  return detector ? here || detector.userState === 'active' : here
}

export function startPresence(hosts: () => HostRuntime[]): () => void {
  // The hosts that were told someone is here, to tell them once when they leave.
  const told = new Set<string>() // lang:ok: generic type
  look = () => {
    const there = present()
    for (const host of hosts()) {
      const id = host.info.id
      if (!there && !told.has(id)) continue
      if (there) told.add(id)
      else told.delete(id)
      // A host that is away forgets by itself, and an older one knows nothing of it.
      setPresence(host.client, there).catch(() => {})
    }
  }
  const touch = () => {
    const back = performance.now() - touched >= EVERY
    touched = performance.now()
    // After a pause it is said at once.
    if (back) look()
  }
  const events = ['pointermove', 'pointerdown', 'keydown', 'wheel']
  events.forEach((e) => window.addEventListener(e, touch, { capture: true, passive: true }))
  const timer = setInterval(() => look(), EVERY)
  void detect().catch(() => {})
  return () => {
    clearInterval(timer)
    events.forEach((e) => window.removeEventListener(e, touch, { capture: true }))
    look = () => {}
  }
}
