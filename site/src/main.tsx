import "./page/style.css"
import { StrictMode } from "react"
import { createRoot, hydrateRoot } from "react-dom/client"
import { catalogOf, use } from "../../web/src/lang"
import { countVisits } from "./analytics"
import { Page } from "./page/page"

// Takes over the prerendered page; in `pnpm dev` there is none, so it draws it.
function start() {
  const root = document.getElementById("root")!
  const page = (
    <StrictMode>
      <Page />
    </StrictMode>
  )
  if (root.firstElementChild) hydrateRoot(root, page)
  else createRoot(root).render(page)
}

// A translated page is taken over once its words are here; without them it stays as it was drawn.
const tag = document.documentElement.lang
if (tag === "en") start()
else
  void catalogOf(tag).then((catalog) => {
    if (!catalog) return
    use(tag, catalog)
    start()
  })
countVisits()
