import type { ReactNode } from "react"

export function Link({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a href={href} className="rounded-xs underline underline-offset-4 outline-offset-4 focus-visible:outline-2">
      {children}
    </a>
  )
}
