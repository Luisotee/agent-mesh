import type { ReactNode } from "react"
import { cn } from "@/lib/utils"

export interface Shown {
  /** The chat is near black in the app; the lists beside it take the project's colour. */
  side?: boolean
  /** How much larger than in the app, where there is room for it. */
  zoom?: string
  part: ReactNode
}

/** One part of the app on its own piece of the window. */
export function Card({ side, zoom = "lg:[zoom:1.2]", part }: Shown) {
  return (
    <div className={cn("rounded-[1.75rem] big:[zoom:1.1]", side ? "bg-app-tint" : "bg-app-bg")}>
      <div className={cn("grid grid-cols-1 p-4 font-app text-app-fg sm:p-6", zoom)}>{part}</div>
    </div>
  )
}
