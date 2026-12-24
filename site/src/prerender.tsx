import { StrictMode } from "react"
import { renderToStaticMarkup, renderToString } from "react-dom/server"
import { HomePage } from "./home/page"
import { RailPage } from "./rail/page"
import { TaskPage } from "./task/page"

/** The HTML of each page, by its path in the build. */
export const pages: Record<string, string> = {
  "index.html": renderToStaticMarkup(<HomePage />),
  "rail/index.html": renderToString(<StrictMode><RailPage /></StrictMode>),
  "task/index.html": renderToString(<StrictMode><TaskPage /></StrictMode>),
}
