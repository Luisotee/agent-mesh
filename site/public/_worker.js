// Passes the page's visit counts on to PostHog (EU), so that a browser only ever talks to this site's own address.
// _routes.json runs this for /ingest/ alone: every other address is a file, served with _headers.
const PASSED = ["content-type", "content-encoding", "user-agent"]

export default {
  async fetch(request) {
    const { pathname, search } = new URL(request.url)
    if (request.method !== "POST" || !pathname.startsWith("/ingest/")) return new Response(null, { status: 404 })
    // Nothing else of the request goes along: no cookie, no authorization, no referrer.
    const headers = new Headers()
    for (const name of PASSED) {
      const value = request.headers.get(name)
      if (value) headers.set(name, value)
    }
    headers.set("x-forwarded-for", request.headers.get("cf-connecting-ip") ?? "")
    const answer = await fetch(`https://eu.i.posthog.com${pathname.slice("/ingest".length)}${search}`, { method: "POST", headers, body: request.body })
    return new Response(answer.body, { status: answer.status, headers: { "content-type": answer.headers.get("content-type") ?? "application/json" } })
  },
}
