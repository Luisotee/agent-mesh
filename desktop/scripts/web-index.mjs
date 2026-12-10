// After `vite build -c vite.web.config.ts`: the web build's page is index.html, which is what meshd serves (`--web-dir`).
import { renameSync } from 'node:fs'
import path from 'node:path'

const dir = path.resolve(import.meta.dirname, '..', 'dist-web')
renameSync(path.join(dir, 'web.html'), path.join(dir, 'index.html'))
