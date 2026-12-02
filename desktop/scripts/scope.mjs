#!/usr/bin/env node
// What the desktop gate has to run for the files a branch changed (decided here, never by the worker).
//
//   node scripts/scope.mjs [--full] [--base REF] [--files-from -]
//
// Prints `key=value` lines: `unit=full|changed|none`, `e2e=full|none|<file> <file>…`, `base=<sha>`, `why=…`.
// Typecheck and build always run (check.sh). The changed files are those of the branch since its merge-base with
// origin/main (committed, uncommitted and untracked), or the paths on stdin with `--files-from -` (the tests).
// A change to the build, the config, the generated code, the harness, `proto/` or `shared/` runs everything; so does
// `--full` or GATES_SCOPE=full. A file the e2e table (e2e/scope.json) doesn't know runs every e2e file.
import { execFileSync } from 'node:child_process'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import path from 'node:path'

const here = path.resolve(import.meta.dirname, '..')
const args = process.argv.slice(2)
const full = args.includes('--full') || process.env.GATES_SCOPE === 'full'
const opt = (name) => (args.includes(name) ? args[args.indexOf(name) + 1] : undefined)

const git = (...a) => execFileSync('git', ['-C', here, ...a], { encoding: 'utf8' }).trim()

function globToRegExp(glob) {
  // `{a,b}` alternatives, `**` across folders, `*` within one.
  let out = ''
  for (let i = 0; i < glob.length; i++) {
    const c = glob[i]
    if (c === '*' && glob[i + 1] === '*') { out += '.*'; i++; if (glob[i + 1] === '/') i++ }
    else if (c === '*') out += '[^/]*'
    else if (c === '{') out += '(?:'
    else if (c === '}') out += ')'
    else if (c === ',') out += glob.lastIndexOf('{', i) > glob.lastIndexOf('}', i) ? '|' : ','
    else out += c.replace(/[.+?^$()|[\]\\]/g, '\\$&')
  }
  return new RegExp(`^${out}$`)
}
const matches = (globs, file) => globs.some((g) => globToRegExp(g).test(file))

/** Paths relative to desktop/, the part's own; null when the file is not the part's at all. */
function relevant(file) {
  if (file.startsWith('desktop/')) return file.slice('desktop/'.length)
  if (file.startsWith('proto/') || file.startsWith('shared/')) return `../${file}`
  return null
}

/** The non-test source files that import `file` (one hop, by the name of the module in the import path). */
function importersOf(file, sourceFiles) {
  const stem = path.basename(file).replace(/\.[cm]?tsx?$/, '')
  const re = new RegExp(`from '(?:\\.{1,2}/)(?:[\\w./-]*/)?${stem.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}'`)
  return sourceFiles.filter((f) => f !== file && re.test(readFileSync(path.join(here, f), 'utf8')))
}

function listSources(dir = '') {
  const out = []
  for (const name of readdirSync(path.join(here, dir || '.'))) {
    const rel = dir ? `${dir}/${name}` : name
    if (name === 'gen' || name === 'node_modules') continue
    if (statSync(path.join(here, rel)).isDirectory()) { if (!dir || dir === 'src' || dir.startsWith('src/') || dir === 'electron') out.push(...listSources(rel)) }
    else if (/^(src|electron)\//.test(rel) && /\.[cm]?tsx?$/.test(rel) && !/\.test\.tsx?$|-fixture\.tsx?$/.test(rel)) out.push(rel)
  }
  return out
}

export function scope(files, table, isFull = false, sourceFiles = listSources('src').concat(listSources('electron'))) {
  const rel = files.map(relevant).filter((f) => f !== null)
  if (isFull) return { unit: 'full', e2e: 'full', why: 'full requested' }
  if (rel.length === 0) return { unit: 'none', e2e: 'none', why: 'no file of desktop/, proto/ or shared/ changed' }
  const everything = [
    '../proto/**', '../shared/**', 'package.json', 'pnpm-*.yaml', 'vite.config.ts', 'vitest.*.config.ts', 'tsconfig*.json',
    'electron/tsconfig.json', 'buf.gen.yaml', 'src/gen/**', 'src/test-setup.ts', 'scripts/**', 'e2e/scope.json', 'electron-builder*', 'build/**', 'index.html',
  ]
  const known = (f) => /^(src|electron|e2e)\//.test(f) || /\.md$/.test(f) || matches(everything, f)
  const wide = rel.find((f) => matches(everything, f) || !known(f))
  if (wide) return { unit: 'full', e2e: 'full', why: `${wide} changes the build, the config or shared code` }
  const helper = rel.find((f) => /^e2e\/[^/]+\.ts$/.test(f) && !/\.(e2e|shots)\.ts$/.test(f))
  const docs = (f) => /\.md$/.test(f)
  const unitTest = (f) => /\.test\.tsx?$|-fixture\.tsx?$/.test(f) // a unit test or its shared fixture
  const source = rel.filter((f) => !docs(f) && !unitTest(f) && (f.startsWith('src/') || f.startsWith('electron/')))
  const e2eTests = rel.filter((f) => /^e2e\/[^/]+\.e2e\.ts$/.test(f)).map((f) => path.basename(f))
  const unit = rel.some((f) => !docs(f)) ? 'changed' : 'none'
  if (helper) return { unit, e2e: 'full', why: `${helper} is shared by every e2e file` }
  if (source.length === 0 && e2eTests.length === 0) return { unit, e2e: 'none', why: 'no app source or e2e test changed' }
  const run = new Set(e2eTests)
  if (source.length) {
    run.add(table.smoke)
    for (const f of source) {
      // The e2e files of the file itself and of the files that import it (one hop): a change reaches the screens built on it.
      for (const g of [f, ...importersOf(f, sourceFiles)]) {
        if (matches(table.core, g)) return { unit, e2e: 'full', why: `${f} is imported by ${g}, core to every screen` }
        const owners = Object.entries(table.files).filter(([, globs]) => matches(globs, g)).map(([name]) => name)
        if (owners.length === 0) return { unit, e2e: 'full', why: g === f ? `${f} is in no e2e entry (e2e/scope.json)` : `${f} is imported by ${g}, in no e2e entry (e2e/scope.json)` }
        owners.forEach((o) => run.add(o))
      }
    }
  }
  return { unit, e2e: [...run].sort().join(' '), why: 'by the files changed' }
}

export function e2eFilesOf(table) {
  return Object.keys(table.files)
}

if (import.meta.url === `file://${process.argv[1]}`) {
  const table = JSON.parse(readFileSync(path.join(here, 'e2e/scope.json'), 'utf8'))
  let files
  let base = ''
  if (opt('--files-from') === '-') {
    files = readFileSync(0, 'utf8').split('\n').map((l) => l.trim()).filter(Boolean)
  } else {
    base = opt('--base') ?? ''
    if (!base) {
      for (const ref of ['origin/main', 'main']) {
        try { base = git('merge-base', 'HEAD', ref); break } catch { /* try the next */ }
      }
    }
    const lines = (s) => s.split('\n').filter(Boolean)
    files = [...new Set([
      ...lines(base ? git('diff', '--name-only', base) : ''),
      ...lines(git('ls-files', '--others', '--exclude-standard', '--full-name', '--', ':/')),
    ])]
  }
  const s = base || files.length ? scope(files, table) : { unit: 'full', e2e: 'full', why: 'no base to compare with' }
  const r = full ? scope(files, table, true) : s
  console.log(`base=${base}\nunit=${r.unit}\ne2e=${r.e2e}\nwhy=${r.why}`)
}
