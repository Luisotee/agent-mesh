// Writes each page's HTML into the build, so that its text is there before (and without) any script, and the
// agent install page (install.md) from docs/install.md.
import { readFile, writeFile } from "node:fs/promises"
import { installPage } from "./install-doc.mjs"
import { html, privacy } from "../.ssr/prerender.js"

for (const [name, page] of [
  ["index.html", html],
  ["privacy.html", privacy],
]) {
  const file = new URL(`../dist/${name}`, import.meta.url)
  const shell = await readFile(file, "utf8")
  if (!shell.includes("<!--page-->")) throw new Error(`${name} has no place for the page`)
  await writeFile(file, shell.replace("<!--page-->", () => page))
}

// /install.md is docs/install.md (one source): the build fails if a section it depends on is gone or README's prompt differs.
const install = await readFile(new URL("../../docs/install.md", import.meta.url), "utf8")
const readme = await readFile(new URL("../../README.md", import.meta.url), "utf8")
await writeFile(new URL("../dist/install.md", import.meta.url), installPage(install, readme))
