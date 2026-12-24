// Writes each page's HTML into the build, so that its text is there before (and without) its script.
import { readFile, writeFile } from "node:fs/promises"
import { pages } from "../.ssr/prerender.js"

for (const [path, html] of Object.entries(pages)) {
  const file = new URL(`../dist/${path}`, import.meta.url)
  const shell = await readFile(file, "utf8")
  if (!shell.includes("<!--page-->")) throw new Error(`${path} has no place for the page`)
  await writeFile(file, shell.replace("<!--page-->", () => html))
}
