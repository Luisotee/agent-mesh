// The browser client used to live at this address and is now at /app/. Its old links and the installed web app go on there;
// everyone else sees this page, also in a browser that is paired.
// The target is always this site's own /app/, and nothing of the address is kept: its part after "#" can hold a pairing code.
;(() => {
  const { search, hash } = location
  const query = new URLSearchParams(search)
  const link = hash.startsWith("#pair=") || hash.startsWith("#/") || query.has("agent")
  // The installed app starts here; its own link back to this page has "?home".
  const starts = matchMedia("(display-mode: standalone)").matches && !query.has("home")
  if (!link && !starts) return
  // The page counts no visit for someone who is only passing through (src/analytics.ts).
  document.documentElement.dataset.forwarding = ""
  location.replace(`/app/${search}${hash}`)
})()
