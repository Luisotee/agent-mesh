// The web client's service worker. It exists so the page can be installed, and it caches only what can never be stale:
// the build's content-hashed files under /assets/ (a new build has new names). The page, this file and the manifest are
// never cached, so the app is never older than the daemon that serves it, and no API call (a POST, always to the
// origin's registry paths) goes through it. scripts/web-index.mjs puts the build's hash in the cache's name below, which
// makes a new build a new cache and drops the old one.
const CACHE = 'agent-mesh-assets-__BUILD__'

self.addEventListener('install', () => self.skipWaiting())

self.addEventListener('activate', (event) => {
  event.waitUntil(
    (async () => {
      for (const key of await caches.keys()) if (key !== CACHE) await caches.delete(key)
      await self.clients.claim()
    })(),
  )
})

const OFFLINE = `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>agent-mesh</title>
<style>body{margin:0;display:grid;place-items:center;min-height:100vh;background:#282a36;color:#f8f8f2;font:15px system-ui,sans-serif;text-align:center;padding:24px}p{max-width:28em;color:#bfc4d9}</style>
<div><h1 style="font-size:18px">agent-mesh can't reach its daemon</h1><p>This page comes from the machine that runs meshd, and it isn't answering: it is off, asleep or out of reach. Reload once it is back.</p></div>`

self.addEventListener('fetch', (event) => {
  const req = event.request
  const url = new URL(req.url)
  if (req.method !== 'GET' || url.origin !== self.location.origin) return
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
  } else if (req.mode === 'navigate') {
    event.respondWith(fetch(req).catch(() => new Response(OFFLINE, { status: 503, headers: { 'content-type': 'text/html; charset=utf-8' } })))
  }
})

// Web push (PR 3) adds its handlers here.
