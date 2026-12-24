import path from 'node:path'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { defineConfig } from 'vite'

/**
 * The web client's build (`pnpm build:web` → `dist-rail/`): the app's page for a browser, which meshd serves (`meshd
 * --web-dir`). The page's Content-Security-Policy is meshd's HTTP header, not a tag here, since the policy has to match
 * the origin the page is served from. The entry is `rail.html` (`index.html` is Electron's); `scripts/web-index.mjs` renames
 * it after the build, since meshd serves the folder's index.html.
 */
export default defineConfig({
  base: '/',
  // The manifest and the service worker are plain files at the root of the build (scripts/web-index.mjs finishes them).
  publicDir: 'public-web',
  plugins: [react(), tailwindcss()],
  resolve: { alias: { '@': path.resolve(import.meta.dirname, 'src') } },
  build: { outDir: 'dist-rail', emptyOutDir: true, target: ['es2022', 'safari16'], rollupOptions: { input: path.resolve(import.meta.dirname, 'rail.html') } },
})
