import "./page/style.css"
import { StrictMode } from "react"
import { createRoot, hydrateRoot } from "react-dom/client"
import { countVisits } from "./analytics"
import { Page } from "./page/page"

// Takes over the prerendered page; in `pnpm dev` there is none, so it draws it.
const root = document.getElementById("root")!
const page = (
  <StrictMode>
    <Page />
  </StrictMode>
)
if (root.firstElementChild) hydrateRoot(root, page)
else createRoot(root).render(page)
countVisits()
