import { StrictMode } from "react"
import { renderToString } from "react-dom/server"
import { Page } from "./page/page"
import { Privacy } from "./page/privacy"

export const html = renderToString(
  <StrictMode>
    <Page />
  </StrictMode>,
)

export const privacy = renderToString(
  <StrictMode>
    <Privacy />
  </StrictMode>,
)
