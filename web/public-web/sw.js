// The web client's service worker. It exists so the page can be installed, and it caches only what can never be stale:
// the build's content-hashed files under /assets/ (a new build has new names). The page, this file and the manifest are
// never cached, so the app is never older than the daemon that serves it, and no API call (a POST, always to the
// origin's registry paths) goes through it. scripts/web-index.mjs puts the build's hash in the cache's name below, which
// makes a new build a new cache and drops the old one.
const CACHE = 'agent-mesh-assets-__BUILD__'
// Where the client is: `/` on the page meshd serves, `/app/` on the hosted one, whose `/` is another page.
const BASE = '__BASE__'
// The page's language, kept here by `src/web/push.ts`: a new build leaves it.
const LANG = 'agent-mesh-lang'

self.addEventListener('install', () => self.skipWaiting())

self.addEventListener('activate', (event) => {
  event.waitUntil(
    (async () => {
      for (const key of await caches.keys()) if (key !== CACHE && key !== LANG) await caches.delete(key)
      await self.clients.claim()
    })(),
  )
})

const OFFLINE = `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>agent-mesh</title>
<style>body{margin:0;display:grid;place-items:center;min-height:100vh;background:#19181d;color:#fbf9ff;font:15px system-ui,sans-serif;text-align:center;padding:24px}p{max-width:28em;color:#c0bccb}</style>
<div><h1 style="font-size:18px">agent-mesh can't reach its daemon</h1><p>This page comes from the machine that runs meshd, and it isn't answering: it is off, asleep or out of reach. Reload once it is back.</p></div>`

self.addEventListener('fetch', (event) => {
  const req = event.request
  const url = new URL(req.url)
  if (req.method !== 'GET' || url.origin !== self.location.origin) return
  // A navigation to `/` too: an app installed before the client moved opens there.
  if (url.pathname.startsWith('/assets/')) {
    event.respondWith(
      (async () => {
        const cache = await caches.open(CACHE)
        const hit = await cache.match(req)
        if (hit) return hit
        const res = await fetch(req)
        if (res.ok) await cache.put(req, res.clone())
        return res
      })(),
    )
  } else if (req.mode === 'navigate' && (url.pathname.startsWith(BASE) || url.pathname === '/')) {
    event.respondWith(fetch(req).catch(() => new Response(OFFLINE, { status: 503, headers: { 'content-type': 'text/html; charset=utf-8' } })))
  }
})

/** A notice's English in the page's language: the same matching as `src/lang.ts` `tr`. One that matches nothing shows as it came. */
async function translator() {
  try {
    const kept = await (await caches.open(LANG)).match('/lang.json')
    if (!kept) return (text) => text
    const { tag, texts = {}, patterns = {} } = await kept.json()
    const rules = new Intl.PluralRules(tag)
    const literal = (template) => template.replace(/\{\w+\}/g, '').length
    const sorted = Object.entries(patterns).sort(([a], [b]) => literal(b) - literal(a))
    return (text) => {
      if (typeof texts[text] === 'string') return texts[text]
      for (const [template, to] of sorted) {
        const names = []
        const source = template
          .split(/\{(\w+)\}/)
          .map((part, i) => (i % 2 ? (names.push(part), '([\\s\\S]+?)') : part.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')))
          .join('')
        const match = new RegExp(`^${source}$`).exec(text)
        if (!match) continue
        const args = Object.fromEntries(names.map((name, i) => [name, match[i + 1]]))
        const form = to && typeof to === 'object' ? (to[rules.select(Number(args.n || 0))] ?? to.other) : to
        if (typeof form === 'string') return form.replace(/\{(\w+)\}/g, (all, name) => args[name] ?? all)
      }
      return text
    }
  } catch {
    return (text) => text
  }
}

// Web push: meshd pushes what its user marked to notify, encrypted for this browser (the payload is the notice as JSON:
// {v, daemon, seq, kind, title, body, agent, tab, at}). One notification per agent: the tag replaces the one before it.
self.addEventListener('push', (event) => {
  let n = {}
  try {
    n = event.data ? event.data.json() : {}
  } catch {
    n = { title: 'agent-mesh', body: event.data ? event.data.text() : '' }
  }
  // A page in front shows its own card, and there a browser needs no notification of the push (`src/rail/cards.ts`).
  // Safari drops a subscription whose pushes show none, so there every push shows one and the page none of its own.
  const safari = /^((?!chrome|chromium|android).)*safari/i.test(self.navigator.userAgent)
  event.waitUntil(
    (async () => {
      const windows = await self.clients.matchAll({ type: 'window', includeUncontrolled: true })
      if (!safari && windows.some((c) => c.focused && new URL(c.url).pathname.startsWith(BASE))) return
      const say = await translator()
      await self.registration.showNotification(say(n.title || 'agent-mesh'), {
        body: say(n.body || ''),
        tag: n.agent || n.kind || 'agent-mesh',
        icon: '/icon-192.png',
        data: { agent: n.agent || '', tab: n.tab || '', daemon: n.daemon || '' },
      })
    })(),
  )
})

// The browser rotated the subscription (Firefox does, Chrome sometimes): subscribe again with the same key. The worker holds
// no token, so the host learns the new endpoint when the page next loads (`src/web/push.ts` `syncPush`).
self.addEventListener('pushsubscriptionchange', (event) => {
  const old = event.oldSubscription
  if (!old || !old.options || !old.options.applicationServerKey) return
  event.waitUntil(
    self.registration.pushManager
      .subscribe({ userVisibleOnly: true, applicationServerKey: old.options.applicationServerKey })
      .catch(() => {}),
  )
})

// A click opens the agent the notice is about: the open page is told, and none open starts one at ?agent=…&tab=…&daemon=…
self.addEventListener('notificationclick', (event) => {
  event.notification.close()
  const { agent, tab, daemon } = event.notification.data || {}
  event.waitUntil(
    (async () => {
      const windows = await self.clients.matchAll({ type: 'window', includeUncontrolled: true })
      const pages = windows.filter((c) => new URL(c.url).pathname.startsWith(BASE))
      const page = pages.find((c) => c.visibilityState === 'visible') || pages[0]
      if (page) {
        // Told first: a browser may refuse the focus, and the agent still opens.
        page.postMessage({ type: 'notice-click', agent, tab, daemon })
        await page.focus()
        return
      }
      const q = new URLSearchParams()
      if (agent) q.set('agent', agent)
      if (tab) q.set('tab', tab)
      if (daemon) q.set('daemon', daemon)
      await self.clients.openWindow(q.toString() ? BASE + '?' + q : BASE)
    })(),
  )
})
