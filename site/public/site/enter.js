// Runs before the page is painted, on the front, the privacy and the Android page.
//
// 1. The browser client used to live at this address and is now at /app/. Its old links and the installed web app go on there;
//    everyone else sees this page, also in a browser that is paired.
//    The target is always this site's own /app/, and nothing of the address is kept: its part after "#" can hold a pairing code.
// 2. An English address goes on to the visitor's language: the one picked here, else the browser's. An address with a
//    language in it always shows that language.
// 3. The language menu of the header, links that work without the page's own script (the privacy and Android pages have
//    none).
// 4. There is no iPhone app: an iPhone or iPad that asks for the Android one is sent to the browser client.
;(() => {
  const { pathname, search, hash } = location
  const query = new URLSearchParams(search)
  // The page's name in its address: "" for the front page.
  const page = /\/(privacy|android)(\.html)?$/.exec(pathname)?.[1] ?? ""
  // An iPad says it is a Mac: a Mac with a touch screen is one.
  const apple = /iPhone|iPad|iPod/.test(navigator.userAgent) || (/Macintosh/.test(navigator.userAgent) && navigator.maxTouchPoints > 1)
  if (page === "android" && apple) {
    document.documentElement.dataset.forwarding = ""
    location.replace("/app/")
    return
  }
  const link = hash.startsWith("#pair=") || hash.startsWith("#/") || query.has("agent")
  // The installed app starts here; its own link back to this page has "?home".
  const standalone = matchMedia("(display-mode: standalone)").matches
  if (!page && (link || (standalone && !query.has("home")))) {
    // The page counts no visit for someone who is only passing through (src/analytics.ts).
    document.documentElement.dataset.forwarding = ""
    location.replace(`/app/${search}${hash}`)
    return
  }

  // The browser client keeps its own choice under the same name (web/src/lang.ts): one choice for this browser.
  const KEY = "agent-mesh.language"
  const chosen = () => {
    try {
      return localStorage.getItem(KEY)
    } catch {
      return null // storage is blocked
    }
  }
  const address = (tag) => `${tag === "en" ? "/" : `/${encodeURIComponent(tag.toLowerCase())}/`}${page}`

  document.addEventListener("click", (event) => {
    const link = event.target.closest?.("a[data-language]")
    // A click that opens a new tab is the browser's.
    if (!link || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    event.preventDefault()
    const tag = link.dataset.language
    try {
      localStorage.setItem(KEY, tag)
    } catch {
      // Nothing is kept: the address says what it can, below.
    }
    if (link.hasAttribute("aria-current")) return link.closest("[popover]").hidePopover()
    const to = new URLSearchParams(location.search)
    to.delete("lang")
    // Without storage, this alone keeps the English page from going on to the browser's language.
    if (tag === "en" && chosen() !== "en") to.set("lang", "en")
    if (standalone && !page) to.set("home", "")
    // In place: "back" would otherwise land on an English address that only sends on again.
    const kept = to.toString()
    location.replace(`${address(tag)}${kept && `?${kept}`}${location.hash}`)
  })

  // Arrows, Home and End move among the menu's languages.
  document.addEventListener("keydown", (event) => {
    const link = event.target.closest?.("#languages a[data-language]")
    if (!link) return
    const links = [...link.closest("ul").querySelectorAll("a[data-language]")]
    const at = links.indexOf(link)
    const to = { ArrowDown: at + 1, ArrowRight: at + 1, ArrowUp: at - 1, ArrowLeft: at - 1, Home: 0, End: links.length - 1 }[event.key]
    if (to === undefined) return
    event.preventDefault()
    links[(to + links.length) % links.length].focus()
  })

  // Only the English pages carry the list (scripts/prerender.mjs).
  const carried = document.currentScript.dataset.languages?.split(",")
  if (!carried || query.get("lang") === "en") return
  // The same matching as `supported` in web/src/lang.ts.
  const supported = (asked) => {
    const [first, ...rest] = asked.split("-")
    const base = first.toLowerCase()
    if (base === "zh") {
      const chinese = rest.some((p) => /^(hant|tw|hk|mo)$/i.test(p)) ? "zh-Hant" : "zh-Hans"
      return carried.find((c) => c === chinese)
    }
    return carried.find((c) => c.split("-")[0] === (base === "in" ? "id" : base))
  }
  let wanted = carried.find((c) => c === chosen())
  for (const asked of navigator.languages) {
    if (wanted) break
    wanted = supported(asked)
  }
  if (!wanted || wanted === "en") return
  document.documentElement.dataset.forwarding = ""
  // Nothing of the English page shows while the other one loads.
  document.documentElement.style.visibility = "hidden"
  // Where the visitor came from, which the next page cannot see; src/analytics.ts reads it once.
  window.name = `agent-mesh.referrer ${document.referrer}`
  location.replace(`${address(wanted)}${search}${hash}`)
})()
