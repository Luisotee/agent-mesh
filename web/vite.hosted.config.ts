import path from 'node:path'
import { defineConfig } from 'vite'
import { common } from './vite.config'

/**
 * The hosted web client's build (`pnpm build:hosted` → `dist-hosted/`, by scripts/build-hosted.sh, which first builds
 * the WebAssembly client into src/web/wasm/): the page a public site serves, whose hosts are reached through their
 * relay, end to end encrypted (docs/relay.md, "Browser clients"). Its Content-Security-Policy is the site's HTTP header
 * (the doc gives it). `VITE_DEFAULT_RELAY` names the relay the sign-in screen offers first.
 */
export default defineConfig({
  ...common,
  build: {
    outDir: 'dist-hosted',
    emptyOutDir: true,
    target: ['es2022', 'safari16'],
    // The WebAssembly file is ~12 MB: never inline it.
    assetsInlineLimit: 0,
    rollupOptions: { input: path.resolve(import.meta.dirname, 'hosted.html') },
  },
})
