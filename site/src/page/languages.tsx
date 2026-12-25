// The language selector of the header, and the foot's line about translations.
import { Globe } from "lucide-react"
import { Link } from "@/components/link"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import { REPO } from "@/content"
import { PAGES, currentLanguage, t } from "@/lang"

/** The system's own list, each language by its own name. public/site/enter.js goes to the one picked. */
export function LanguageSelect() {
  if (PAGES.length < 2) return null
  return (
    <div className="relative min-w-0">
      <Globe aria-hidden size={16} className="pointer-events-none absolute top-1/2 left-2.5 z-10 max-sm:left-2 -translate-y-1/2" />
      <NativeSelect data-language="" autoComplete="off" aria-label={t("Language")} defaultValue={currentLanguage()} className="max-w-full [&_select]:field-sizing-content [&_select]:cursor-pointer [&_select]:truncate [&_select]:pl-8 max-sm:[&_select]:pr-7 max-sm:[&_select]:pl-7 max-sm:[&>svg]:right-2 [&_select]:hover:bg-muted">
        {PAGES.map(([tag, name]) => (
          <NativeSelectOption key={tag} value={tag} lang={tag}>
            {name}
          </NativeSelectOption>
        ))}
      </NativeSelect>
    </div>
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
