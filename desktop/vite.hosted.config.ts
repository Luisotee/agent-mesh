import path from 'node:path'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { defineConfig } from 'vite'

/**
 * The hosted web client's build (`pnpm build:hosted` → `dist-hosted/`, by scripts/build-hosted.sh, which first builds
 * the WebAssembly client into src/web/wasm/): the page a public site serves, whose hosts are reached through their
 * relay, end to end encrypted (docs/relay.md, "Browser clients"). Its Content-Security-Policy is the site's HTTP header
 * (the doc gives it). `VITE_DEFAULT_RELAY` names the relay the sign-in screen offers first.
 */
export default defineConfig({
  base: '/',
  publicDir: 'public-web',
  plugins: [react(), tailwindcss()],
  resolve: { alias: { '@': path.resolve(import.meta.dirname, 'src') } },
  build: {
    outDir: 'dist-hosted',
    emptyOutDir: true,
    target: ['es2022', 'safari16'],
    // The WebAssembly file is ~12 MB: never inline it.
    assetsInlineLimit: 0,
    rollupOptions: { input: path.resolve(import.meta.dirname, 'hosted.html') },
  },
})
