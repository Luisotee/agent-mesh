// The browser client used to live at this address and is now at /app/. Its old links, and people who use it, go on there.
// The target is always this site's own /app/, and nothing of the address is kept: its part after "#" can hold a pairing code.
;(() => {
  const { search, hash } = location
  const query = new URLSearchParams(search)
  const link = hash.startsWith("#pair=") || hash.startsWith("#/") || query.has("agent")
  const paired = () => {
    try {
      const hosts = JSON.parse(localStorage.getItem("agent-mesh.web.hosts"))
      return Array.isArray(hosts) && hosts.length > 0
    } catch {
      return false
    }
  }
  const uses = () => matchMedia("(display-mode: standalone)").matches || paired()
  // The client links back to this page with "?home".
  if (!link && (query.has("home") || !uses())) return
  // The page counts no visit for someone who is only passing through (src/analytics.ts).
  document.documentElement.dataset.forwarding = ""
  location.replace(`/app/${search}${hash}`)
})()
