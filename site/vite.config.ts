import { readdirSync, readFileSync } from "node:fs"
import { resolve } from "node:path"
import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { defineConfig } from "vite"
import { extractPrompt } from "./scripts/install-doc.mjs"

// The languages whose catalog holds texts: each gets its own pages.
const catalogs = resolve(import.meta.dirname, "../shared/lang")
const translated = readdirSync(catalogs)
  .filter((file) => file.endsWith(".json") && file !== "glossary.json")
  .filter((file) => Object.keys(JSON.parse(readFileSync(resolve(catalogs, file), "utf8")).texts ?? {}).length > 0)
  .map((file) => file.slice(0, -".json".length))

export default defineConfig({
  // Relative, so that the built folder runs from any path.
  base: "./",
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": resolve(import.meta.dirname, "src") } },
  // The landing page's prompt comes from docs/install.md at build time, so only the prompt ships in the page's code.
  define: {
    __LANGS__: JSON.stringify(translated),
    __INSTALL_PROMPT__: JSON.stringify(extractPrompt(readFileSync(resolve(import.meta.dirname, "../docs/install.md"), "utf8"))),
  },
  // The browser client is served from the same address and has /assets/. No file is inlined: the page's security policy allows files only.
  build: {
    assetsDir: "site",
    assetsInlineLimit: 0,
    rolldownOptions: { input: ["index.html", "privacy.html", "android.html"].map((page) => resolve(import.meta.dirname, page)) },
  },
})
