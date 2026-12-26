import { registerPush, testPush, unregisterPush, type MeshClient } from '@/actions'
import { currentCatalog, currentLanguage, t } from '@/lang'

/**
 * Web push: the browser's own push service (Google's, Apple's or Mozilla's) carries a notification from the host to this
 * browser while the page is closed. The page subscribes with the host's VAPID public key, tells the host the
 * subscription (`RegisterPush`), and the service worker (`public-web/sw.js`) shows what arrives. It is off until the user
 * turns it on, one browser at a time; the push service sees when a push is sent and how big it is, never what it says
 * (the payload is encrypted for this browser's keys).
 */

/**
 * A browser holds one push subscription per service worker registration, made with one host's key. So on the hosted page each
 * host has a registration of its own (`own`: its id), under a scope nothing is served at; the page meshd serves has one host
 * and uses the page's registration.
 */
const scopeOf = (own: string): string => `/app/push/${encodeURIComponent(own)}/`

/** The hosts (by `own`, '' for the served page's) that push here now: the host pushes its notices, so the page raises none itself (that would be two). */
const subscribed = new Set<string>()
export const pushActive = (own = ''): boolean => subscribed.has(own)
/** Safari ends a subscription whose pushes show no notification, so there the worker shows every one (`public-web/sw.js`). */
export const alwaysNotifies = (): boolean => /^((?!chrome|chromium|android).)*safari/i.test(navigator.userAgent)
const mark = (own: string, on: boolean) => void (on ? subscribed.add(own) : subscribed.delete(own))

const atScope = async (url: string | undefined, scope: string) => {
  // `getRegistration` answers with whichever registration covers the address, so its scope is checked.
  const reg = await navigator.serviceWorker.getRegistration(url)
  return reg && new URL(reg.scope).pathname === scope ? reg : undefined
}

/** The host's subscription in this browser, made with `vapidKey` or not, and the registration that holds it. */
async function held(vapidKey: string, own: string): Promise<{ reg?: ServiceWorkerRegistration; sub?: PushSubscription }> {
  if (!own) {
    const reg = await navigator.serviceWorker.getRegistration()
    return { reg, sub: (await reg?.pushManager.getSubscription()) ?? undefined }
  }
  const reg = await atScope(scopeOf(own), scopeOf(own))
  const sub = (await reg?.pushManager.getSubscription()) ?? undefined
  if (sub) return { reg, sub }
  // One made before each host had a registration: the page's, and it is this host's if it was made with its key.
  const old = await atScope(undefined, '/')
  const was = (await old?.pushManager.getSubscription()) ?? undefined
  return was && madeWith(was, vapidKey) ? { reg: old, sub: was } : { reg }
}

/** The registration to subscribe on, made and running. */
async function registration(own: string): Promise<ServiceWorkerRegistration> {
  if (!own) return navigator.serviceWorker.ready
  const reg = await navigator.serviceWorker.register('/sw.js', { scope: scopeOf(own) })
  const worker = reg.active ? undefined : (reg.installing ?? reg.waiting)
  if (worker) await new Promise<void>((done) => worker.addEventListener('statechange', () => (worker.state === 'activated' || worker.state === 'redundant') && done()))
  return reg
}

/** The key a host was last seen to push with, to know a subscription of its own after it is signed out of. */
const keyOf = (own: string): string => `agent-mesh.rail.push-key.${own}`

/**
 * Ends a host's pushes here when it is signed out of: its own registration, and a subscription made before each host had one,
 * which sits on the page's: this host's by its key, or because no other host is left.
 */
export async function forgetPush(own: string, last: boolean): Promise<void> {
  subscribed.delete(own)
  if (!('serviceWorker' in navigator)) return
  await (await atScope(scopeOf(own), scopeOf(own)))?.unregister()
  const page = await atScope(undefined, '/')
  const old = await page?.pushManager?.getSubscription()
  if (old && (last || madeWith(old, localStorage.getItem(keyOf(own)) ?? ''))) await old.unsubscribe()
  localStorage.removeItem(keyOf(own))
}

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
export const pushSupported = (): boolean => 'serviceWorker' in navigator && 'PushManager' in window && /* lang:ok: browser API name */ 'Notification' in window

/** Whether a subscription was made with the host's key: one made with another (the host's key was replaced) is pushed to in vain. */
const madeWith = (sub: PushSubscription, vapidKey: string): boolean => !!vapidKey && b64url(sub.options.applicationServerKey) === vapidKey

/** Where this browser stands: 'on' only for a subscription made with the host's key `vapidKey`, the permission given. */
export async function pushState(vapidKey: string, own = ''): Promise<PushState> {
  let state: PushState = 'off'
  if (!pushSupported()) state = 'unsupported'
  else if (Notification.permission === 'denied') state = 'blocked'
  else if (Notification.permission === 'granted') {
    const { sub } = await held(vapidKey, own)
    if (sub && madeWith(sub, vapidKey)) state = 'on'
  }
  mark(own, state === 'on')
  return state
}

/** The service worker draws a push by itself, so it gets a copy of the language's catalog (`sw.js` `translator`); none for English. */
async function keepLanguage(): Promise<void> {
  try {
    const cache = await caches.open('agent-mesh-lang')
    const tag = currentLanguage()
    if (tag === 'en') await cache.delete('/lang.json')
    else await cache.put('/lang.json', new Response(JSON.stringify({ tag, ...currentCatalog() })))
  } catch {
    // Storage is blocked: pushes show in English.
  }
}

/**
 * Keeps the host's registration of this browser true, on load: a browser that holds a subscription has it registered
 * again (idempotent: the host may have dropped it, or the browser rotated it, `sw.js` `pushsubscriptionchange`), and one
 * made with another key than the host's now is made again with it. The page raises no notice of its own only once the
 * host holds the subscription: when the host can't be told, the page stays the one that notifies.
 */
export async function syncPush(client: MeshClient, publicKey: string, own = ''): Promise<void> {
  mark(own, false)
  try {
    if (own && publicKey) {
      // The host's key was replaced: a subscription of its old one, on the page's registration, gets no more pushes.
      const was = localStorage.getItem(keyOf(own))
      if (was && was !== publicKey && 'serviceWorker' in navigator) {
        const old = await (await atScope(undefined, '/'))?.pushManager?.getSubscription()
        if (old && madeWith(old, was)) await old.unsubscribe()
      }
      localStorage.setItem(keyOf(own), publicKey)
    }
    if (!pushSupported() || Notification.permission !== 'granted' || !publicKey) return
    await keepLanguage()
    let { reg, sub } = await held(publicKey, own)
    if (!reg || !sub) return
    if (!madeWith(sub, publicKey)) {
      await sub.unsubscribe()
      sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: fromB64url(publicKey) })
    }
    await registerPush(client, { endpoint: sub.endpoint, p256dh: b64url(sub.getKey('p256dh')), auth: b64url(sub.getKey('auth')) })
    mark(own, true)
  } catch {
    mark(own, false)
  }
}

/**
 * Turns web push on: asks for the permission (this must run in a click), subscribes with the host's key and registers the
 * subscription. A subscription made with another key (the host's key was replaced) is dropped and made again.
 */
export async function enablePush(client: MeshClient, vapidKey: string, own = ''): Promise<void> {
  if (!vapidKey) throw new Error(t("This host has no push key, so it can't push to a browser (its log says why)."))
  if ((await Notification.requestPermission()) !== 'granted') throw new Error(t('The browser did not allow notifications. Allow them for this site in its settings.'))
  await keepLanguage()
  const reg = await registration(own)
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
export async function disablePush(client: MeshClient, vapidKey = '', own = ''): Promise<void> {
  const { sub } = await held(vapidKey, own)
  await unregisterPush(client)
  await sub?.unsubscribe()
  subscribed.delete(own)
}

/** A test notification through the whole road (host, push service, this browser). */
export const sendTestPush = (client: MeshClient) => testPush(client)
