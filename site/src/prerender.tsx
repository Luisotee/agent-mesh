import { StrictMode } from "react"
import { renderToStaticMarkup, renderToString } from "react-dom/server"
import { HomePage } from "./home/page"
import { ManualPage } from "./manual/page"
import { MeshPage } from "./mesh/page"
import { RailPage } from "./rail/page"
import { TaskPage } from "./task/page"

/** The HTML of each page, by its path in the build. */
export const pages: Record<string, string> = {
  "index.html": renderToStaticMarkup(<HomePage />),
  "manual/index.html": renderToStaticMarkup(<ManualPage />),
  "rail/index.html": renderToString(<StrictMode><RailPage /></StrictMode>),
  "task/index.html": renderToString(<StrictMode><TaskPage /></StrictMode>),
  "mesh/index.html": renderToString(<StrictMode><MeshPage /></StrictMode>),
}
