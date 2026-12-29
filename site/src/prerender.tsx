import { type ReactNode, StrictMode } from "react"
import { renderToString } from "react-dom/server"
import { type Catalog, use } from "../../web/src/lang"
import { PAGES } from "./lang"
import { meta } from "./meta"
import { Android } from "./page/android"
import { Page } from "./page/page"
import { Privacy } from "./page/privacy"

/** Every language with a page, by its tag. */
export const tags = PAGES.map(([tag]) => tag)

const draw = (page: ReactNode) => renderToString(<StrictMode>{page}</StrictMode>)

/** One language's pages and what their heads say, with its catalog; "en" is the source and has none. */
export function render(tag: string, catalog: Catalog) {
  use(tag, catalog)
  const head = meta()
  return { meta: head, page: draw(<Page />), privacy: draw(<Privacy />), android: draw(<Android />) }
}
