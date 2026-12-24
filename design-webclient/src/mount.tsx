import { type ReactNode, StrictMode } from "react"
import { createRoot } from "react-dom/client"
import { TooltipProvider } from "@/components/ui/tooltip"
import { PlaceSheet } from "@/parts/places"
import { MeshProvider } from "@/store"

/** Dark unless the visitor chose light here before, or the address says `?light`. */
function theme() {
  let light = location.search.includes("light")
  try {
    light ||= localStorage.getItem("design-theme") === "light"
  } catch {}
  document.documentElement.classList.toggle("dark", !light)
}

export function mount(app: ReactNode) {
  theme()
  createRoot(document.getElementById("root")!).render(
    <StrictMode>
      <MeshProvider>
        <TooltipProvider>
          {app}
          <PlaceSheet />
        </TooltipProvider>
      </MeshProvider>
    </StrictMode>,
  )
}
