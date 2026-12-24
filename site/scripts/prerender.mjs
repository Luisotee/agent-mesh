// Writes each page's HTML into the build, so that its text is there before (and without) any script.
import { readFile, writeFile } from "node:fs/promises"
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
