/**
 * The page's language: the catalog of `shared/lang` in use, and the texts drawn from it (docs/languages.md).
 *
 * `t('…')` translates where it stands; `tn` picks a plural; `en('…')` marks a text that code compares or hands on,
 * which stays English until `tr` draws it. A second text says which meaning, for a word with two (`t('Open', 'state')`).
 * A text with no translation shows in English.
 */

/** One translation, or a plural's translation per category. */
type Value = string | Partial<Record<Intl.LDMLPluralRule, string>>
export type Args = Record<string, string | number>

export interface Catalog {
  texts?: Record<string, Value>
  /** Templates of texts made elsewhere (`en`, the daemon's `say`), matched back where they are drawn. */
  patterns?: Record<string, Value>
}

/** The languages a picker offers, each by its own name. */
export const LANGUAGES: readonly (readonly [string, string])[] = [
  ['en', 'English'],
  ['zh-Hans', '简体中文'],
  ['zh-Hant', '繁體中文'],
  ['ja', '日本語'],
  ['ko', '한국어'],
  ['vi', 'Tiếng Việt'],
  ['id', 'Bahasa Indonesia'],
  ['pt-BR', 'Português (Brasil)'],
  ['es', 'Español'],
  ['fr', 'Français'],
  ['de', 'Deutsch'],
  ['it', 'Italiano'],
  ['nl', 'Nederlands'],
  ['sv', 'Svenska'],
  ['ru', 'Русский'],
  ['pl', 'Polski'],
  ['uk', 'Українська'],
  ['cs', 'Čeština'],
  ['sk', 'Slovenčina'],
  ['hu', 'Magyar'],
  ['ro', 'Română'],
  ['bg', 'Български'],
  ['el', 'Ελληνικά'],
  ['tr', 'Türkçe'],
]

/** Where this browser's own choice is kept: the language is the device's, not a host's. */
const CHOICE = 'agent-mesh.language'

/** The language picked in this browser, or null when it follows the browser's. */
export function chosenLanguage(): string | null {
  try {
    const tag = localStorage.getItem(CHOICE)
    return LANGUAGES.some(([t]) => t === tag) ? tag : null
  } catch {
    return null // storage is blocked: the browser's language
  }
}

/** Keep `tag` (null: the browser's language again) and draw the page in it, which takes a reload. */
export function chooseLanguage(tag: string | null): void {
  try {
    if (tag === null) localStorage.removeItem(CHOICE)
    else localStorage.setItem(CHOICE, tag)
  } catch {
    return // storage is blocked: a reload would change nothing
  }
  location.reload()
}

// One language is fetched, when it is used.
const files = import.meta.glob<Catalog>(['../../shared/lang/*.json', '!../../shared/lang/glossary.json'], { import: 'default' })

let language = 'en'
let catalog: Catalog = {}
/** The patterns as expressions, those with the most words first: the closest one answers. */
let patterns: { names: string[]; match: RegExp; to: Value }[] = []

/** The language in use, for `Intl` and `<html lang>`. */
export const currentLanguage = () => language

/** For a date or a time that keeps the browser's own format while the page is in English. */
export const dateLocale = () => (language === 'en' ? undefined : language)

/** The catalog in use: what the service worker keeps a copy of (`web/push.ts`). */
export const currentCatalog = () => catalog

/** The app's language for a browser's (`pt-PT`, `zh-TW`, `de-AT`), when the app carries it. */
export function supported(tag: string, carried: string[]): string | undefined {
  const [first = '', ...rest] = tag.split('-')
  const base = first.toLowerCase()
  if (base === 'zh') {
    const chinese = rest.some((p) => /^(hant|tw|hk|mo)$/i.test(p)) ? 'zh-Hant' : 'zh-Hans'
    return carried.find((c) => c === chinese)
  }
  // The old code for Indonesian, which some browsers still send.
  return carried.find((c) => c.split('-')[0] === (base === 'in' ? 'id' : base))
}

const nameOf = (path: string) => path.slice(path.lastIndexOf('/') + 1, -'.json'.length)

/** The catalog of a carried language, fetched; undefined when it is not carried or the fetch fails. */
export async function catalogOf(tag: string): Promise<Catalog | undefined> {
  const load = Object.entries(files).find(([path]) => nameOf(path) === tag)?.[1]
  try {
    return await load?.()
  } catch {
    return undefined // the file of an older build is gone after an update
  }
}

/** Load the picked language, else the browser's, else stay English. Called before the page is drawn. */
export async function loadLanguage(): Promise<void> {
  const tags = Object.keys(files).map(nameOf)
  let found: string | undefined
  const picked = chosenLanguage()
  for (const wanted of picked ? [picked] : navigator.languages) {
    // A browser that reads English before anything else wants English.
    if (/^en\b/i.test(wanted)) break
    found = supported(wanted, tags)
    if (found) break
  }
  if (!found) return
  const next = await catalogOf(found)
  // None is English until the next load.
  if (next) use(found, next)
}

/** Speak `tag` from here on; `use('en', {})` is English again. The site's prerender draws one language after another. */
export function use(tag: string, next: Catalog) {
  language = tag
  catalog = next
  patterns = Object.entries(next.patterns ?? {})
    .sort(([a], [b]) => literal(b) - literal(a))
    .map(([template, to]) => {
      const names: string[] = []
      const source = template
        .split(/\{(\w+)\}/)
        .map((part, i) => (i % 2 ? (names.push(part), '([\\s\\S]+?)') : part.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')))
        .join('')
      return { names, match: new RegExp(`^${source}$`), to }
    })
  if (typeof document !== 'undefined') document.documentElement.lang = tag
}

const literal = (template: string) => template.replace(/\{\w+\}/g, '').length
const fill = (template: string, args?: Args) => (args ? template.replace(/\{(\w+)\}/g, (all, name: string) => (name in args ? String(args[name]) : all)) : template)
const form = (value: Value | undefined, n: number) => (value && typeof value === 'object' ? (value[new Intl.PluralRules(language).select(n)] ?? value.other) : value)

/** The translation the catalog holds for `text`, in the meaning `context` names, else in its plain one. */
function exact(text: string, context?: string): string | undefined {
  const found = (context !== undefined && catalog.texts?.[`${text}|${context}`]) || catalog.texts?.[text]
  return typeof found === 'string' ? found : undefined
}

/** `t('Open')`, `t('Open', 'state')`, `t('Held until {day}', { day })`. */
export function t(text: string, second?: string | Args, third?: Args): string {
  const [context, args] = typeof second === 'string' ? [second, third] : [undefined, second]
  return fill(exact(text, context) ?? text, args)
}

/** A counted text: `tn('{n} agent stops', '{n} agents stop', count)`. */
export function tn(one: string, other: string, n: number, args?: Args): string {
  return fill(form(catalog.texts?.[other], n) ?? (n === 1 ? one : other), { n, ...args })
}

/** An English text that is translated where it is drawn (`tr`): one that code compares. */
export function en(text: string, second?: string | Args, third?: Args): string {
  return fill(text, typeof second === 'string' ? third : second)
}

/** A text made elsewhere (an `en`, a notice or a label of the daemon) in the page's language. One that matches nothing shows as it came. */
export function tr(text: string, context?: string): string {
  const found = exact(text, context)
  if (found !== undefined) return found
  for (const { names, match, to } of patterns) {
    const matched = match.exec(text)
    if (!matched) continue
    const args = Object.fromEntries(names.map((name, i) => [name, matched[i + 1]!]))
    const translated = form(to, Number(args.n ?? 0))
    if (translated) return fill(translated, args)
  }
  return text
}
