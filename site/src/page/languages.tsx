// The language list at the foot of each page, and the one line that offers the browser's own language.
import { X } from "lucide-react"
import { useEffect, useState } from "react"
import { Link } from "@/components/link"
import { REPO } from "@/content"
import { PAGES, currentLanguage, en, home, t } from "@/lang"
import { catalogOf, supported } from "../../../web/src/lang"

export function Languages({ of }: { of: { tag: string; name: string; href: string }[] }) {
  if (of.length < 2) return null
  const tag = currentLanguage()
  // The user sends the issue themselves: nothing is sent from the page.
  const report = `${REPO}/issues/new?template=translation.md&title=${encodeURIComponent(`Translation (${tag}): `)}`
  return (
    <nav aria-label={t("Language")} className="mt-8 border-t border-current/25 pt-6 text-base">
      <ul className="flex flex-wrap gap-x-5 gap-y-2">
        {of.map((l) => (
          <li key={l.tag}>
            {l.tag === tag ? (
              <span aria-current="page" lang={l.tag} className="font-bold">
                {l.name}
              </span>
            ) : (
              <a href={l.tag === "en" ? `${l.href}?home` : l.href} hrefLang={l.tag} lang={l.tag} className="rounded-xs underline underline-offset-4 outline-offset-4 focus-visible:outline-2">
                {l.name}
              </a>
            )}
          </li>
        ))}
      </ul>
      {tag !== "en" && (
        <p className="mt-4">
          {t("Translated by models and checked by a second one.")} <Link href={report}>{t("Found a wrong text? Tell us.")}</Link>
        </p>
      )}
    </nav>
  )
}

const OFFER = en("Read this page in {language}", { language: "{language}" })

/** One line, in the browser's language, when the page has it and shows another. It never moves the visitor by itself. */
export function Offer() {
  const [offer, setOffer] = useState<{ tag: string; line: string }>()
  useEffect(() => {
    const carried = PAGES.map(([tag]) => tag)
    let wanted: string | undefined
    for (const asked of navigator.languages) {
      wanted = /^en\b/i.test(asked) ? "en" : supported(asked, carried)
      if (wanted) break
    }
    if (!wanted || wanted === currentLanguage()) return
    const tag = wanted
    const name = PAGES.find(([t]) => t === tag)![1]
    // The line is in the language it offers, so it comes from that catalog.
    void (tag === "en" ? Promise.resolve(undefined) : catalogOf(tag)).then((catalog) => {
      const said = catalog?.texts?.[OFFER] ?? catalog?.patterns?.[OFFER]
      setOffer({ tag, line: (typeof said === "string" ? said : OFFER).replace("{language}", name) })
    })
  }, [])
  if (!offer) return null
  return (
    <aside className="fixed inset-x-3 bottom-3 z-30 mx-auto flex w-fit max-w-full items-center gap-3 rounded-full bg-foreground py-2 pr-2 pl-5 text-base text-white shadow-lg [--ring:#fff]">
      <a href={offer.tag === "en" ? "/?home" : home(offer.tag)} hrefLang={offer.tag} lang={offer.tag} className="underline underline-offset-4">
        {offer.line}
      </a>
      <button type="button" onClick={() => setOffer(undefined)} aria-label={t("Close")} className="grid size-8 shrink-0 place-items-center rounded-full outline-offset-2 hover:bg-white/10 focus-visible:outline-2">
        <X aria-hidden size={16} />
      </button>
    </aside>
  )
}
