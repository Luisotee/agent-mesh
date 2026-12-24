import { resolve } from "node:path"
import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { defineConfig } from "vite"

export default defineConfig({
  // Relative, so that the built folder runs from any path.
  base: "./",
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": resolve(import.meta.dirname, "src") } },
  // The browser client is served from the same address and has /assets/. No file is inlined: the page's security policy allows files only.
  build: {
    assetsDir: "site",
    assetsInlineLimit: 0,
    rolldownOptions: { input: ["index.html", "privacy.html"].map((page) => resolve(import.meta.dirname, page)) },
  },
})
