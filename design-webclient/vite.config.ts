import { resolve } from "node:path"
import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { defineConfig } from "vite"

const root = import.meta.dirname
const page = (path: string) => resolve(root, path, "index.html")

export default defineConfig({
  // Relative, so that the built folder runs from any path.
  base: "./",
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": resolve(root, "src") } },
  build: { rollupOptions: { input: { index: page("."), rail: page("rail"), inbox: page("inbox"), pages: page("pages"), columns: page("columns") } } },
})
