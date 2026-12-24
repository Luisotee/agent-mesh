import { StrictMode } from "react"
import { renderToString } from "react-dom/server"
import { Page } from "./page/page"

export const html = renderToString(
  <StrictMode>
    <Page />
  </StrictMode>,
)
