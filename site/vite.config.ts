import { resolve } from "node:path"
import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { defineConfig } from "vite"

const root = import.meta.dirname
const page = (path: string) => resolve(root, path, "index.html")

export default defineConfig(({ isSsrBuild }) => ({
  // Relative, so that the built folder runs from any path.
  base: "./",
  plugins: [react(), tailwindcss()],
  server: { fs: { allow: [resolve(root, "..")] } },
  resolve: { alias: { "@": resolve(root, "src") } },
  build: isSsrBuild
    ? {}
    : { rollupOptions: { input: { index: page("."), rail: page("rail"), task: page("task"), manual: page("manual"), mesh: page("mesh") } } },
}))
