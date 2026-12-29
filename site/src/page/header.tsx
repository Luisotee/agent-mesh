// The top of each page: where it leads home, the language, and GitHub.
import type { ReactNode } from "react"
import { buttonVariants } from "@/components/ui/button"
import { REPO } from "@/content"
import type { SubPage } from "@/lang"
import { cn } from "@/lib/utils"
import { LanguageMenu } from "./languages"

export function Header({ logo, className, page }: { logo: ReactNode; className?: string; page?: SubPage }) {
  return (
    <header className={cn("flex items-center justify-between gap-2 py-5", className)}>
      {/* The narrowest phones keep the mark alone, so that the language keeps its name. */}
      <div className="shrink-0 max-[359px]:[&_[data-name]]:sr-only">{logo}</div>
      <div className="flex min-w-0 items-center gap-1 sm:gap-3">
        <LanguageMenu page={page} />
        <a href={REPO} data-count="github" className={buttonVariants({ variant: "ghost", className: "text-base max-sm:px-1 max-sm:text-sm" })}>
          {/* lang:ok */}
          GitHub
        </a>
      </div>
    </header>
  )
}
