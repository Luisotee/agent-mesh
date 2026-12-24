import { type ReactNode, StrictMode } from "react"
import { createRoot, hydrateRoot } from "react-dom/client"

/** Takes over the prerendered page; in `pnpm dev` there is none, so it draws it. */
export function mount(page: ReactNode) {
  const root = document.getElementById("root")!
  const app = <StrictMode>{page}</StrictMode>
  if (root.firstElementChild) hydrateRoot(root, app)
  else createRoot(root).render(app)
}
