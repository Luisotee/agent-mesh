// Writes each page's HTML into the build, so that its text is there before (and without) any script: English at the
// root, each other language in a folder of its own, with a sitemap. Then the agent install page (install.md) from
// docs/install.md.
import { createHash } from "node:crypto"
import { existsSync } from "node:fs"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { installPage } from "./install-doc.mjs"
import { render, tags } from "../.ssr/prerender.js"

const ORIGIN = "https://agent-mesh.luisotee.com"
const dist = new URL("../dist/", import.meta.url)
const escape = (text) => text.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll('"', "&quot;")
const address = (tag, path) => `${ORIGIN}/${tag === "en" ? "" : `${tag.toLowerCase()}/`}${path}`
/** Every language's address of one page, for search engines: `x-default` is the English one. */
const alternates = (path) => (tags.length < 2 ? [] : [...tags.map((t) => [t, address(t, path)]), ["x-default", address("en", path)]])

const shells = {}
for (const name of ["index.html", "privacy.html", "android.html"]) shells[name] = await readFile(new URL(name, dist), "utf8")
for (const [name, shell] of Object.entries(shells)) if (!shell.includes("<!--page-->")) throw new Error(`${name} has no place for the page`)
// Browsers keep enter.js for hours, and the page and it change together: its address carries what it holds.
const enter = createHash("sha256").update(await readFile(new URL("site/enter.js", dist))).digest("hex").slice(0, 10)
for (const name of Object.keys(shells)) {
  const versioned = shells[name].replace(/(<script src="[^"]*\/enter\.js)"/, `$1?v=${enter}"`)
  if (versioned === shells[name]) throw new Error(`${name} does not load enter.js`)
  shells[name] = versioned
}
const catalog = async (tag) => (tag === "en" ? {} : JSON.parse(await readFile(new URL(`../../shared/lang/${tag}.json`, import.meta.url), "utf8")))
const english = render("en", {}).meta

for (const tag of tags) {
  const { meta, page, privacy, android } = render(tag, await catalog(tag))
  const dir = tag === "en" ? dist : new URL(`${tag.toLowerCase()}/`, dist)
  await mkdir(dir, { recursive: true })
  for (const [name, html, path] of [
    ["index.html", page, ""],
    ["privacy.html", privacy, "privacy"],
    ["android.html", android, "android"],
  ]) {
    let out = shells[name]
    if (tag === "en") {
      // public/site/enter.js sends a visitor of the English pages on to their language: these are the ones there are.
      out = out.replace(/<script src="[^"]*\/enter\.js\?v=\w+"/, (found) => `${found} data-languages="${tags}"`)
    } else {
      // The shell is English: its head is rewritten, and its files are one folder up.
      out = out.replace('<html lang="en">', `<html lang="${tag}">`).replaceAll('="./', '="../')
      for (const key of Object.keys(english)) out = out.replaceAll(`"${english[key]}"`, () => `"${escape(meta[key])}"`).replaceAll(`>${english[key]}<`, () => `>${escape(meta[key])}<`)
      out = out.replace(`rel="canonical" href="${address("en", path)}"`, `rel="canonical" href="${address(tag, path)}"`).replace(`property="og:url" content="${address("en", path)}"`, `property="og:url" content="${address(tag, path)}"`)
      // Its own picture for a shared link, where scripts/previews.sh took one.
      const picture = `site/preview-${tag.toLowerCase()}.png`
      if (existsSync(new URL(picture, dist))) out = out.replaceAll("/site/preview.png", `/${picture}`)
    }
    const links = alternates(path).map(([t, href]) => `<link rel="alternate" hreflang="${t}" href="${href}" />\n    `).join("")
    out = out.replace("</head>", () => `${links}</head>`).replace("<!--page-->", () => html)
    await writeFile(new URL(name, dir), out)
  }
}

const urls = ["", "privacy", "android"].flatMap((path) => tags.map((tag) => `  <url><loc>${address(tag, path)}</loc></url>`))
await writeFile(new URL("sitemap.xml", dist), `<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n${urls.join("\n")}\n</urlset>\n`)

// /install.md is docs/install.md (one source): the build fails if a section it depends on is gone or README's prompt differs.
const install = await readFile(new URL("../../docs/install.md", import.meta.url), "utf8")
const readme = await readFile(new URL("../../README.md", import.meta.url), "utf8")
await writeFile(new URL("../dist/install.md", import.meta.url), installPage(install, readme))
