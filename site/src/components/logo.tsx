import { Waypoints } from "lucide-react"
import { cn } from "@/lib/utils"

export function Logo({ className }: { className?: string }) {
  return (
    <span className={cn("inline-flex items-center gap-2.5 font-bold", className)}>
      <Waypoints aria-hidden className="size-[1.1em]" />
      {/* lang:ok */}
      <span data-name="">agent-mesh</span>
    </span>
  )
}
