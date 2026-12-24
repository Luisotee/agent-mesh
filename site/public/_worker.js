// Passes the page's visit counts on to PostHog (EU), so that a browser only ever talks to this site's own address.
// _routes.json runs this for /ingest/ alone: every other address is a file, served with _headers.
//
// The browser client on this same address keeps its hosts' tokens in the browser, so what this answers with must never
// act as a page of the site: one path is passed on, and nothing of PostHog's answer comes back but how it went.

const PASSED = ["content-type", "content-encoding", "user-agent"]

function answer(status) {
  return new Response(status === 200 ? '{"status":1}' : '{"status":0}', {
    status,
    headers: { "content-type": "application/json", "x-content-type-options": "nosniff", "content-security-policy": "default-src 'none'; sandbox" },
  })
}

export default {
  async fetch(request) {
    const { origin, pathname, search } = new URL(request.url)
    // The one path the page's library posts to.
    if (request.method !== "POST" || pathname !== "/ingest/e/") return answer(404)
    // This site's own pages only. The site's Referrer-Policy lets a browser say "null" for its own origin in a beacon;
    // it then still marks the request same-origin.
    const from = request.headers.get("origin")
    if (from !== origin && !(from === "null" && request.headers.get("sec-fetch-site") === "same-origin")) return answer(403)
    // Nothing else of the request goes along: no cookie, no authorization, no referrer.
    const headers = new Headers()
    for (const name of PASSED) {
      const value = request.headers.get(name)
      if (value) headers.set(name, value)
    }
    headers.set("x-forwarded-for", request.headers.get("cf-connecting-ip") ?? "")
    const upstream = await fetch(`https://eu.i.posthog.com/e/${search}`, { method: "POST", headers, body: request.body })
    // A refusal stays one, so that the library does not send the same thing again and again.
    return answer(upstream.ok ? 200 : upstream.status >= 400 ? upstream.status : 502)
  },
}
