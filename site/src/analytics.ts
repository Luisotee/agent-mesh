// lang:file-ok: what is counted, never shown
// Visits counted with PostHog (EU), sent by the page itself: no library of theirs runs on this address, which also
// holds the browser client's keys. The events follow its capture API (posthog.com/docs/api/capture). No cookie, nothing
// stored in the browser: PostHog makes the visitor's number on its side, from a hash that changes every day
// (posthog.com/tutorials/cookieless-tracking). Events go to this site's own /ingest (public/_worker.js). Only on the live
// address, only from a build that was given the project's key, never for someone enter.js is sending on.
const KEY: string | undefined = import.meta.env.VITE_POSTHOG_KEY

/** Whether this build counts at all: the page then says so. */
export const COUNTED = Boolean(KEY)

/** The browser, system and kind of device, named as PostHog names them: it does not read them out of the user agent. */
function machine(ua: string) {
  const first = (names: [RegExp, string][]) => names.find(([sign]) => sign.test(ua))?.[1]
  return {
    $browser: first([[/Edg/, "Microsoft Edge"], [/OPR\//, "Opera"], [/SamsungBrowser/, "Samsung Internet"], [/Firefox|FxiOS/, "Firefox"], [/Chrome|CriOS/, "Chrome"], [/Safari/, "Safari"]]),
    $os: first([[/Android/, "Android"], [/iPhone|iPad|iPod/, "iOS"], [/Windows/, "Windows"], [/Mac OS/, "Mac OS X"], [/CrOS/, "Chrome OS"], [/Linux/, "Linux"]]),
    $device_type: /iPad|Tablet|Android(?!.*Mobi)/.test(ua) ? "Tablet" : /Mobi/.test(ua) ? "Mobile" : "Desktop",
  }
}

export function countVisits() {
  if (!KEY || location.hostname !== "agent-mesh.luisotee.com" || navigator.doNotTrack === "1" || "forwarding" in document.documentElement.dataset) return
  // Read once: PostHog's hash is made of it, so every event of a visit must name the same one.
  const ua = navigator.userAgent
  // Programs that run the page are not visitors.
  if (navigator.webdriver || /bot|crawl|spider|headless|lighthouse/i.test(ua)) return

  /** Ties the events of this one load together; kept nowhere. */
  const view = String(Math.random()).slice(2)
  // Someone enter.js sent on to their language: it noted where they came from.
  const noted = window.name.startsWith("agent-mesh.referrer ")
  // An address goes without what follows "?" or "#".
  const referrer = (noted ? window.name.slice("agent-mesh.referrer ".length) : document.referrer).split(/[?#]/)[0]
  if (noted) window.name = ""
  const send = (event: string, more?: object) => {
    const properties = {
      $cookieless_mode: true,
      $process_person_profile: false,
      // The first four are what PostHog's hash and day are made from, with the address the request comes from.
      $raw_user_agent: ua,
      $host: location.host,
      $timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
      $current_url: location.origin + location.pathname,
      $pathname: location.pathname,
      $referrer: referrer || "$direct",
      $referring_domain: referrer ? new URL(referrer).host : "$direct",
      $browser_language: navigator.language,
      $screen_width: screen.width,
      $screen_height: screen.height,
      $viewport_width: innerWidth,
      $viewport_height: innerHeight,
      $pageview_id: view,
      title: document.title,
      ...machine(ua),
      ...more,
    }
    // "keepalive" lets the last one leave with the page. A visit that cannot be counted is not the visitor's concern.
    void fetch("/ingest/e/", {
      method: "POST",
      keepalive: true,
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ api_key: KEY, event, distinct_id: "$posthog_cookieless", properties }),
    }).catch(() => {})
  }

  send("$pageview")

  // What is clicked: only what the page names with data-count.
  addEventListener("click", (e) => {
    const what = e.target instanceof Element && e.target.closest<HTMLElement>("[data-count]")?.dataset.count
    if (what) send("clicked", { what })
  })

  // On leaving: how long the page was open and how far down it was scrolled.
  let deepest = scrollY
  addEventListener("scroll", () => (deepest = Math.max(deepest, scrollY)), { passive: true })
  addEventListener("pagehide", () => {
    const height = document.documentElement.scrollHeight
    send("$pageleave", {
      $prev_pageview_id: view,
      $prev_pageview_pathname: location.pathname,
      $prev_pageview_duration: performance.now() / 1000,
      $prev_pageview_max_scroll_percentage: height > innerHeight ? Math.min(1, deepest / (height - innerHeight)) : 1,
      $prev_pageview_max_content_percentage: Math.min(1, (deepest + innerHeight) / height),
    })
  })
}
