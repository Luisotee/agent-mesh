// /privacy: the text of docs/privacy.md under its line, so the site and the repo cannot say two things. That file holds
// paragraphs, **bold**, links and `code` only, and this reads no more than that.
import text from "../../../docs/privacy.md?raw"
import { Link } from "@/components/link"
import { Logo } from "@/components/logo"
import { doc } from "@/content"
import { currentLanguage, home, privacyOf, t, tr, tx } from "@/lang"
import { Header } from "./header"
import { Translated } from "./languages"

const PIECE = /(\*\*[^*]+\*\*|\[[^\]]+\]\([^)]+\)|`[^`]+`|https:\/\/[A-Za-z0-9._~:/?#[\]@!$&'*+,;=%-]*[A-Za-z0-9_~/#@&=+%-])/

function inline(paragraph: string) {
  // With a capturing group, the pieces that matched are the odd ones.
  return paragraph.split(PIECE).map((piece, i) => {
    if (i % 2 === 0) return piece
    if (piece.startsWith("**")) return <strong key={i}>{piece.slice(2, -2)}</strong>
    if (piece.startsWith("`")) return <code key={i} className="font-mono text-[0.9em]">{piece.slice(1, -1)}</code>
    const [, label, to] = piece.match(/^\[(.+)\]\((.+)\)$/) ?? [piece, piece, piece]
    return (
      <Link key={i} href={to.startsWith("https:") ? to : doc(to)}>
        {label}
      </Link>
    )
  })
}

const [title, ...paragraphs] = text.split("\n---\n")[1].trim().split(/\n{2,}/) // as scripts/lang.py reads them

export function Privacy() {
  return (
    <main className="mx-auto max-w-[42rem] px-5 pt-6 pb-24 text-lg leading-relaxed">
      <Header
        logo={
          // "?home": the installed web app would otherwise be sent on to the client.
          <a href={`${home()}?home`} className="inline-block rounded-xs outline-offset-4 focus-visible:outline-2">
            <Logo className="text-lg" />
          </a>
        }
        className="pt-0 pb-0"
        page="privacy"
      />
      <h1 className="mt-14 text-4xl leading-[1.05] font-bold tracking-tight break-words hyphens-auto sm:text-5xl">{tr(title).replace(/\*\*/g, "")}</h1>
      {currentLanguage() !== "en" && (
        <p className="mt-6">{tx("This is a translation. The {link} is the one that counts.", { link: <Link href={`${privacyOf("en")}?lang=en`}>{t("English text")}</Link> })}</p>
      )}
      {paragraphs.map((p) => (
        <p key={p} className="mt-6">
          {inline(tr(p))}
        </p>
      ))}
      <Translated />
    </main>
  )
}
