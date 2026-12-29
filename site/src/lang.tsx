// The page's language is its address: `/` is English, `/de/` German, and so on. The texts and their catalogs are those
// of the browser client (web/src/lang.ts), so the app parts drawn here say what the app says.
import { Fragment, type ReactNode } from "react"
import { LANGUAGES, currentLanguage, t } from "../../web/src/lang"

export { currentLanguage, en, t, tn, tr } from "../../web/src/lang"

/** The languages that have a page: those with a catalog that holds texts (vite.config.ts), English first. */
export const PAGES = LANGUAGES.filter(([tag]) => tag === "en" || __LANGS__.includes(tag))

/** A language's front page, and its privacy page. */
export const home = (tag = currentLanguage()) => (tag === "en" ? "/" : `/${tag.toLowerCase()}/`)
export const privacyOf = (tag = currentLanguage()) => `${home(tag)}privacy`
/** The page that gets the Android app onto a phone. */
export const androidOf = (tag = currentLanguage()) => `${home(tag)}android`
/** A page besides the front one, as its address names it. */
export type SubPage = "privacy" | "android"
export const pageOf = (page: SubPage | undefined, tag = currentLanguage()) => `${home(tag)}${page ?? ""}`

/** A sentence with elements in it: `tx("Write that to {name}.", { name: <b>agent-mesh</b> })`. */
export function tx(text: string, parts: Record<string, ReactNode>): ReactNode {
  return t(text)
    .split(/\{(\w+)\}/)
    .map((piece, i) => <Fragment key={i}>{i % 2 ? parts[piece] : piece}</Fragment>)
}
