// Counts visits with PostHog (EU): no cookie, nothing stored in the browser, no recording, no profile of a person.
// Events go to this site's own /ingest (public/_worker.js). Only on the live address, only from a build that was given
// the project's key, and never for someone enter.js is sending on to the browser client.
const KEY: string | undefined = import.meta.env.VITE_POSTHOG_KEY

/** Whether this build counts at all: the page then says so. */
export const COUNTED = Boolean(KEY)

/** An address loses what follows "?" or "#": either can hold what is nobody's business, a pairing code among it. */
function bare(value: unknown): unknown {
  if (typeof value === "string") return value.replace(/^([a-z][a-z0-9+.-]*:\/\/[^?#]*)[?#].*$/is, "$1")
  if (Array.isArray(value)) return value.map(bare)
  // Plain objects only: anything else, the event's Date among them, would come out empty.
  if (value && Object.getPrototypeOf(value) === Object.prototype) return Object.fromEntries(Object.entries(value).map(([k, v]) => [k, bare(v)]))
  return value
}

export function countVisits() {
  // Do Not Track is asked here: the library's own switch for it does nothing in cookieless mode.
  if (!KEY || location.hostname !== "agent-mesh.luisotee.com" || navigator.doNotTrack === "1" || "forwarding" in document.documentElement.dataset) return
  // Loaded at the first idle moment, so that it is no part of showing the page.
  const load = () =>
    void import("posthog-js/dist/module.slim.no-external").then(({ default: posthog }) => {
      posthog.init(KEY, {
        api_host: "/ingest",
        ui_host: "https://eu.posthog.com",
        cookieless_mode: "always",
        person_profiles: "never",
        autocapture: false,
        capture_pageview: true,
        // Says how far down the page was scrolled.
        capture_pageleave: true,
        disable_session_recording: true,
        disable_external_dependency_loading: true,
        advanced_disable_flags: true,
        save_campaign_params: false,
        // The words searched for, which the SDK reads out of a search engine's referrer.
        property_denylist: ["ph_keyword"],
        before_send: (event) => event && (bare(event) as typeof event),
      })
      // What is clicked: only what the page names with data-count.
      addEventListener("click", (e) => {
        const what = e.target instanceof Element && e.target.closest<HTMLElement>("[data-count]")?.dataset.count
        if (what) posthog.capture("clicked", { what })
      })
    })
  if ("requestIdleCallback" in window) requestIdleCallback(load, { timeout: 1500 })
  else setTimeout(load, 1000)
}
