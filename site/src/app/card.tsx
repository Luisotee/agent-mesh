import type { ReactNode } from "react"
import { cn } from "@/lib/utils"

export interface Shown {
  /** The chat is near black in the app; the lists beside it take the project's colour. */
  side?: boolean
  /** How much larger than in the app, where there is room for it. */
  zoom?: string
  part: ReactNode
}

export const cardGround = ({ side }: Shown) => (side ? "bg-app-tint" : "bg-app-bg")

/** One part of the app on its own piece of the window. */
export function Card(shown: Shown) {
  return (
    <div className={cn("rounded-[1.75rem]", cardGround(shown))}>
      <div className={cn("grid grid-cols-1 p-4 font-app text-app-fg sm:p-6", shown.zoom ?? "lg:[zoom:1.2]")}>{shown.part}</div>
    </div>
  )
}
