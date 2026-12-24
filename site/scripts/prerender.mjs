// Writes the page's HTML into the build, so that its text is there before (and without) its script.
import { readFile, writeFile } from "node:fs/promises"
import { html } from "../.ssr/prerender.js"

const file = new URL("../dist/index.html", import.meta.url)
const shell = await readFile(file, "utf8")
if (!shell.includes("<!--page-->")) throw new Error("index.html has no place for the page")
await writeFile(file, shell.replace("<!--page-->", () => html))
