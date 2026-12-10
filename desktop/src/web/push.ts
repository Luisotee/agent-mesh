import { registerPush, testPush, unregisterPush, type MeshClient } from '@/actions'

/**
 * Web push: the browser's own push service (Google's, Apple's or Mozilla's) carries a notification from the host to this
 * browser while the page is closed. The page subscribes with the host's VAPID public key, tells the host the
 * subscription (`RegisterPush`), and the service worker (`public-web/sw.js`) shows what arrives. It is off until the user
 * turns it on, one browser at a time; the push service sees when a push is sent and how big it is, never what it says
 * (the payload is encrypted for this browser's keys).
 */

/** Whether this browser holds a push subscription now: the host pushes its notices, so the page raises none itself (that would be two). */
let subscribed = false
export const pushActive = (): boolean => subscribed

export type PushState = 'unsupported' | 'blocked' | 'off' | 'on'

const b64url = (buf: ArrayBuffer | null): string => {
  if (!buf) return ''
  let s = ''
  for (const b of new Uint8Array(buf)) s += String.fromCharCode(b)
  return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

const fromB64url = (s: string): Uint8Array<ArrayBuffer> => {
  const bin = atob(s.replace(/-/g, '+').replace(/_/g, '/'))
  return Uint8Array.from(bin, (c) => c.charCodeAt(0))
}

/** Whether this browser can take web push at all (iOS only from an installed Home Screen app). */
export const pushSupported = (): boolean => 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window

/** Whether a subscription was made with the host's key: one made with another (the host's key was replaced) is pushed to in vain. */
const madeWith = (sub: PushSubscription, vapidKey: string): boolean => !!vapidKey && b64url(sub.options.applicationServerKey) === vapidKey

/** Where this browser stands: 'on' only for a subscription made with the host's key `vapidKey`, the permission given. */
export async function pushState(vapidKey: string): Promise<PushState> {
  let state: PushState = 'off'
  if (!pushSupported()) state = 'unsupported'
  else if (Notification.permission === 'denied') state = 'blocked'
  else if (Notification.permission === 'granted') {
    const reg = await navigator.serviceWorker.getRegistration()
    const sub = await reg?.pushManager.getSubscription()
    if (sub && madeWith(sub, vapidKey)) state = 'on'
  }
  subscribed = state === 'on'
  return state
}

/**
 * Keeps the host's registration of this browser true, on load: a browser that holds a subscription has it registered
 * again (idempotent: the host may have dropped it, or the browser rotated it, `sw.js` `pushsubscriptionchange`), and one
 * made with another key than the host's now is made again with it. The page raises no notice of its own only once the
 * host holds the subscription: when the host can't be told, the page stays the one that notifies.
 */
export async function syncPush(client: MeshClient, vapidKey: string): Promise<void> {
  subscribed = false
  try {
    if (!pushSupported() || Notification.permission !== 'granted' || !vapidKey) return
    const reg = await navigator.serviceWorker.getRegistration()
    let sub = await reg?.pushManager.getSubscription()
    if (!reg || !sub) return
    if (!madeWith(sub, vapidKey)) {
      await sub.unsubscribe()
      sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: fromB64url(vapidKey) })
    }
    await registerPush(client, { endpoint: sub.endpoint, p256dh: b64url(sub.getKey('p256dh')), auth: b64url(sub.getKey('auth')) })
    subscribed = true
  } catch {
    subscribed = false
  }
}

/**
 * Turns web push on: asks for the permission (this must run in a click), subscribes with the host's key and registers the
 * subscription. A subscription made with another key (the host's key was replaced) is dropped and made again.
 */
export async function enablePush(client: MeshClient, vapidKey: string): Promise<void> {
  if (!vapidKey) throw new Error("This host has no push key, so it can't push to a browser (its log says why).")
  if ((await Notification.requestPermission()) !== 'granted') throw new Error('The browser did not allow notifications. Allow them for this site in its settings.')
  const reg = await navigator.serviceWorker.ready
  let sub = await reg.pushManager.getSubscription()
  const current = sub?.options.applicationServerKey
  if (sub && current && b64url(current) !== vapidKey) {
    await sub.unsubscribe()
    sub = null
  }
  sub ??= await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: fromB64url(vapidKey) })
  await registerPush(client, { endpoint: sub.endpoint, p256dh: b64url(sub.getKey('p256dh')), auth: b64url(sub.getKey('auth')) })
}

/** Turns it off: the host forgets this browser, and the browser drops its subscription. */
export async function disablePush(client: MeshClient): Promise<void> {
  const reg = await navigator.serviceWorker.getRegistration()
  const sub = await reg?.pushManager.getSubscription()
  await unregisterPush(client)
  await sub?.unsubscribe()
}

/** A test notification through the whole road (host, push service, this browser). */
export const sendTestPush = (client: MeshClient) => testPush(client)
