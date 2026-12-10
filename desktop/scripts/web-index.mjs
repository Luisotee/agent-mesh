// After `vite build -c vite.web.config.ts`: the web build's page is index.html, which is what meshd serves (`--web-dir`);
// the service worker's cache is named for this build (its hash replaces __BUILD__ in sw.js: a new build, a new cache);
// and the icons are drawn into the build (scripts/make-icons.mjs --web).
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { readFileSync, renameSync, writeFileSync } from 'node:fs'
import path from 'node:path'

// `node scripts/web-index.mjs [<build dir> <page>]`: dist-web and web.html, or the hosted build's dist-hosted and hosted.html.
const dir = path.resolve(import.meta.dirname, '..', process.argv[2] ?? 'dist-web')
renameSync(path.join(dir, process.argv[3] ?? 'web.html'), path.join(dir, 'index.html'))
// index.html names the build's content-hashed files, so its hash is the build's.
const build = createHash('sha256').update(readFileSync(path.join(dir, 'index.html'))).digest('hex').slice(0, 12)
const sw = path.join(dir, 'sw.js')
const stamped = readFileSync(sw, 'utf8').replace('__BUILD__', build)
if (stamped.includes('__BUILD__')) throw new Error('sw.js has no build stamp to fill in')
writeFileSync(sw, stamped)
execFileSync(process.execPath, [path.join(import.meta.dirname, 'make-icons.mjs'), '--web', dir], { stdio: 'inherit' })
