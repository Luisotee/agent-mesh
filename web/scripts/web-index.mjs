// After `vite build`: the build's page is index.html (the web build's is what meshd serves, `--web-dir`);
// the service worker's cache is named for this build (its hash replaces __BUILD__ in sw.js: a new build, a new cache);
// and the icons are drawn into the build (scripts/make-icons.mjs).
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { mkdirSync, readFileSync, renameSync, writeFileSync } from 'node:fs'
import path from 'node:path'

// `node scripts/web-index.mjs [<build dir> <page> <address>]`: dist-web and web.html at `/`, or the hosted build's
// dist-hosted and hosted.html at `/app/` (its assets, service worker and manifest stay at the root).
const [build_ = 'dist-web', page = 'web.html', base = '/'] = process.argv.slice(2)
const dir = path.resolve(import.meta.dirname, '..', build_)
const index = path.join(dir, base.slice(1), 'index.html')
mkdirSync(path.dirname(index), { recursive: true })
renameSync(path.join(dir, page), index)
// index.html names the build's content-hashed files, so its hash is the build's.
const build = createHash('sha256').update(readFileSync(index)).digest('hex').slice(0, 12)
const sw = path.join(dir, 'sw.js')
const stamped = readFileSync(sw, 'utf8').replace('__BUILD__', build).replace('__BASE__', base)
if (stamped.includes('__BUILD__') || stamped.includes('__BASE__')) throw new Error('sw.js has a stamp left to fill in')
writeFileSync(sw, stamped)
const manifest = path.join(dir, 'manifest.webmanifest')
// The installed app keeps its identity ("id") wherever it starts.
writeFileSync(manifest, readFileSync(manifest, 'utf8').replace('"start_url": "/"', `"start_url": "${base}"`))
execFileSync(process.execPath, [path.join(import.meta.dirname, 'make-icons.mjs'), dir], { stdio: 'inherit' })
