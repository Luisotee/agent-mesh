import { execFileSync } from 'node:child_process'
import { readdirSync, readFileSync } from 'node:fs'
import path from 'node:path'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { defineConfig } from 'vitest/config'

/** The themes are files outside web/ (`../shared/themes`, shared with the apps): a build without them would start blank. */
const themeFiles = (): import('vite').Plugin => ({
  name: 'agent-mesh-theme-files',
  buildStart() {
    const dir = path.resolve(import.meta.dirname, '../shared/themes')
    let found: string[] = []
    try {
      found = readdirSync(dir).filter((f) => f.endsWith('.json'))
    } catch {
      // Reported below.
    }
    if (found.length === 0) this.error(`no theme files in ${dir}: build from a checkout that has shared/themes beside web/`)
  },
})

/** What the page calls itself in About: the release the checkout carries (`release/VERSION`) and its commit, where git can say. */
function build(): string {
  const said = (read: () => string) => {
    try {
      return read().trim()
    } catch {
      return ''
    }
  }
  const version = said(() => readFileSync(path.resolve(import.meta.dirname, '../release/VERSION'), 'utf8'))
  const commit = said(() => execFileSync('git', ['rev-parse', '--short=12', 'HEAD'], { cwd: import.meta.dirname, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] }))
  return [version, commit && `(${commit})`].filter(Boolean).join(' ')
}

/** What both builds share. The manifest and the service worker are plain files at the root of a build (scripts/web-index.mjs finishes them). */
export const common = {
  base: '/',
  publicDir: 'public-web',
  define: { __BUILD__: JSON.stringify(build()) },
  plugins: [react(), tailwindcss(), themeFiles()],
  resolve: { alias: { '@': path.resolve(import.meta.dirname, 'src') } },
}

/**
 * The page meshd serves (`pnpm build:web` → `dist-web/`; `meshd --web-dir`). Its Content-Security-Policy is meshd's HTTP
 * header, not a tag here, since the policy has to match the origin the page is served from. The entry is `web.html`;
 * `scripts/web-index.mjs` renames it after the build, since meshd serves the folder's index.html.
 */
export default defineConfig({
  ...common,
  build: { outDir: 'dist-web', emptyOutDir: true, target: ['es2022', 'safari16'], rollupOptions: { input: path.resolve(import.meta.dirname, 'web.html') } },
  test: {
    environment: 'jsdom',
    setupFiles: ['src/test-setup.ts'],
    include: ['src/**/*.test.{ts,tsx}'],
    // The full suite runs a file per worker; on a loaded machine a test's real timers (a menu, an expiry) can outrun the 5 s default.
    testTimeout: 20_000,
    // Vitest counts visible CPUs, which on a cgroup-limited host (12 seen, 3 allowed) oversubscribes fourfold and starves those timers.
    maxWorkers: 4,
  },
})
