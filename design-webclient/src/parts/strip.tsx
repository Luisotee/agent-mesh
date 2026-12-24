import type { Found } from "@/store"
import { agentsOf, link } from "@/store"
import { cn } from "@/lib/utils"
import { Disc } from "./agent"

/** A lead and its agents in one row, to move between their chats. */
export function Strip({ found, className }: { found: Found; className?: string }) {
  if (!found.lead.workers.length) return null
  return (
    <nav aria-label="Agents of this lead" className={cn("flex shrink-0 gap-1 overflow-x-auto px-3 py-2 scrollbar-none", className)}>
      {agentsOf(found.lead).map((a) => (
        <a
          key={a.id}
          href={link.agent(a.id)}
          aria-current={a.id === found.agent.id ? "page" : undefined}
          className="flex h-11 shrink-0 items-center gap-2.5 rounded-full py-1 pr-4 pl-1.5 text-sm font-semibold hover:bg-foreground/8 aria-[current=page]:bg-foreground/12"
        >
          <Disc agent={a} className="size-8" lead={a.id === found.lead.id} />
          {a.id === found.lead.id ? "Lead" : a.name}
        </a>
      ))}
    </nav>
  )
}
