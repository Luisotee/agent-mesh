// The language menu of the header, and the foot's line about translations.
import { Check, ChevronDown, Globe } from "lucide-react"
import type { CSSProperties } from "react"
import { Link } from "@/components/link"
import { Button } from "@/components/ui/button"
import { REPO } from "@/content"
import { PAGES, currentLanguage, home, privacyOf, t } from "@/lang"
import { cn } from "@/lib/utils"

/** By each language's own name, in the order of the alphabets: Latin, then Greek, Cyrillic, Korean, Japanese and Chinese.
 * The same on every page, so a name is found by someone who can't read the page around it. */
const ordered = () => {
  const collator = new Intl.Collator("en")
  return [...PAGES].sort(([, x], [, y]) => collator.compare(x, y))
}

/** The page's font has no Vietnamese or Cyrillic letters: these names are written in the app's, whole. */
const APPS_FONT = ["vi", "ru", "uk", "bg"]

/** The button and its list. The browser's popover opens and closes it (Escape, a click outside, focus back on the button),
 * with no script of the page; public/site/enter.js goes to the language picked. */
export function LanguageMenu({ privacy }: { privacy?: boolean }) {
  if (PAGES.length < 2) return null
  const current = currentLanguage()
  const rows = (columns: number) => Math.ceil(PAGES.length / columns)
  return (
    <>
      <Button
        variant="outline"
        popoverTarget="languages"
        className="h-9 min-w-0 shrink gap-1.5 rounded-full pr-2.5 pl-3 text-sm [anchor-name:--languages] has-[+:popover-open]:bg-muted max-sm:gap-1 max-sm:pr-2 max-sm:pl-2.5 focus-visible:border-border focus-visible:ring-0 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid not-supports-[selector(:popover-open)]:hidden [&:has(+:popover-open)>svg:last-child]:rotate-180"
      >
        <Globe aria-hidden />
        <span className="sr-only">{t("Language")}: </span>
        <span className="truncate">{PAGES.find(([tag]) => tag === current)?.[1]}</span>
        <ChevronDown aria-hidden className="text-muted-foreground transition-transform duration-150 motion-reduce:transition-none" />
      </Button>
      {/* Under the button and flush with its right edge; on a phone, where it is wider than the room left of that edge,
          against the screen's. A browser without anchors has it at the header's corner. */}
      <nav
        id="languages"
        popover="auto"
        aria-label={t("Language")}
        className="absolute inset-auto top-16 right-2 m-0 max-w-[calc(100%-1rem)] -translate-y-1 rounded-2xl border bg-background p-1.5 text-foreground opacity-0 shadow-[0_2px_8px_rgb(20_23_31/0.08),0_24px_48px_-16px_rgb(20_23_31/0.28)] transition-[opacity,translate,display,overlay] transition-discrete duration-150 ease-out [position-anchor:--languages] open:translate-y-0 open:opacity-100 sm:right-10 supports-[position-anchor:--a]:top-[anchor(bottom)] sm:supports-[position-anchor:--a]:right-[anchor(right)] supports-[position-anchor:--a]:mt-2 motion-reduce:translate-y-0 motion-reduce:transition-none starting:open:-translate-y-1 starting:open:opacity-0 motion-reduce:starting:open:translate-y-0 not-supports-[selector(:popover-open)]:hidden"
      >
        <ul
          className="grid grid-flow-col grid-rows-[repeat(var(--two),auto)] gap-y-0.5 sm:gap-x-1 sm:grid-rows-[repeat(var(--three),auto)]"
          style={{ "--two": rows(2), "--three": rows(3) } as CSSProperties}
        >
          {ordered().map(([tag, name]) => (
            <li key={tag}>
              <a
                href={privacy ? privacyOf(tag) : home(tag)}
                hrefLang={tag}
                lang={tag}
                data-language={tag}
                aria-current={tag === current ? "true" : undefined}
                autoFocus={tag === current}
                className={cn(
                  "group/language flex min-h-11 items-center justify-between gap-1 rounded-[10px] px-2 text-[0.9375rem] whitespace-nowrap outline-offset-[-2px] hover:bg-muted/55 focus-visible:outline-2 focus-visible:outline-ring aria-[current]:bg-muted aria-[current]:font-semibold sm:min-h-10 sm:gap-4 sm:px-3",
                  APPS_FONT.includes(tag) && "font-app",
                )}
              >
                {name}
                <Check aria-hidden size={15} strokeWidth={2.5} className="invisible group-aria-[current]/language:visible" />
              </a>
            </li>
          ))}
        </ul>
      </nav>
    </>
  )
}

export function Translated() {
  const tag = currentLanguage()
  if (tag === "en") return null
  // The user sends the issue themselves: nothing is sent from the page.
  const report = `${REPO}/issues/new?template=translation.md&title=${encodeURIComponent(`Translation (${tag}): `)}`
  return (
    <p className="mt-8 border-t border-current/25 pt-6 text-base">
      {t("Translated by models and checked by a second one.")} <Link href={report}>{t("Found a wrong text? Tell us.")}</Link>
    </p>
  )
}
