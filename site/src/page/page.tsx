import type { ReactNode } from "react"
import { CopyCommand } from "@/components/copy-command"
import { Logo } from "@/components/logo"
import { Mark } from "@/components/marks"
import { Button } from "@/components/ui/button"
import { COST, INSTALL, NEEDS, PERMISSIONS, RELAY, RELEASES, REPO, SYSTEMS, doc } from "@/content"
import { CLIS, EFFORTS, EFFORTS_SOURCE } from "@/facts"
import { cn } from "@/lib/utils"
import { Story } from "./story"

function Link({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a href={href} className="rounded-xs underline underline-offset-4 outline-offset-4 focus-visible:outline-2">
      {children}
    </a>
  )
}

function Part({ title, text, className, children }: { title: string; text?: ReactNode; className?: string; children: ReactNode }) {
  return (
    <section className={className}>
      <div className="mx-auto max-w-[80rem] px-5 py-20 sm:px-10 sm:py-32 xl:px-0">
        <h2 className="max-w-[20ch] text-4xl leading-[1.05] font-bold tracking-tight text-balance sm:text-6xl">{title}</h2>
        {text && <p className="mt-6 max-w-[56ch] text-lg leading-relaxed sm:text-xl">{text}</p>}
        <div className="mt-12 sm:mt-16">{children}</div>
      </div>
    </section>
  )
}

function Costs() {
  const most = Math.max(...EFFORTS.map((e) => e.cost))
  return (
    <figure>
      <dl className="grid gap-4">
        {EFFORTS.map((e) => {
          const picked = e.effort === "Medium"
          return (
            <div key={e.effort} className={cn("grid grid-cols-[5.5rem_1fr_4rem] items-center gap-3 sm:grid-cols-[8rem_1fr_6rem] sm:gap-5 sm:text-xl", picked && "font-bold")}>
              <dt>{e.effort}</dt>
              <dd className="contents">
                <span aria-hidden className={cn("h-8 rounded-md", picked ? "bg-[#1f9d55]" : "bg-foreground/20")} style={{ width: `${(e.cost / most) * 100}%` }} />
                <span className="text-right tabular-nums">${e.cost.toFixed(2)}</span>
              </dd>
            </div>
          )
        })}
      </dl>
      <figcaption className="mt-8 max-w-[62ch] text-lg leading-relaxed">
        What one task costs Opus 5.6 at each effort. It solves 56 to 58% of them at every level, so agent-mesh has it plan at medium. FrontierCode 2.0, <Link href={EFFORTS_SOURCE}>Anthropic's figures</Link>.
      </figcaption>
    </figure>
  )
}

/** Short texts side by side, each with its own heading. */
function Notes({ of }: { of: { title: string; text: ReactNode }[] }) {
  return (
    <div className="grid gap-x-16 gap-y-12 lg:grid-cols-3">
      {of.map((n) => (
        <div key={n.title}>
          <h3 className="text-2xl font-bold tracking-tight">{n.title}</h3>
          <p className="mt-3 max-w-[42ch] text-lg leading-relaxed">{n.text}</p>
        </div>
      ))}
    </div>
  )
}

const MORE: [string, string, string][] = [
  ["Work on a schedule", "Start work at a set time, or when a pull request opens, a check fails or you deploy.", "guide.md#schedules"],
  ["Mail, calendar and files", "Connect Google or Todoist once. Sending, sharing and deleting wait for your yes.", "guide.md#mail-calendar-files-and-tasks"],
  ["Your own browser", "Let an agent use the browser you are signed in to.", "guide.md#your-own-browser"],
  ["Models on your machine", "Ollama, LM Studio or llama.cpp take a share of the work.", "configuration.md#make-it-yours"],
  ["Recorded meetings", "A meeting becomes a transcript, and an agent lists its decisions and tasks.", "guide.md#voice-and-recordings"],
  ["Server audits", "An agent scans a server and ranks what to fix. You approve each fix by number.", "guide.md#the-ones-that-work-on-their-own"],
]

export function Page() {
  return (
    <>
      <header className="absolute inset-x-0 top-0 z-10 mx-auto flex max-w-[84rem] items-center justify-between px-5 py-5 sm:px-8">
        <Logo className="text-lg" />
        <Button asChild variant="ghost" className="text-base">
          <a href={REPO}>GitHub</a>
        </Button>
      </header>
      <main>
        <Story />

        <Part
          title="More money often buys nothing"
          text={
            <>
              So the choice of model rests on evidence: published tests, reports from people who use a model, and our own reviews. Each rating names what is behind it, even when that is only a judgement.{" "}
              <Link href={doc("model-routing.md")}>Read the reasons</Link>
            </>
          }
        >
          <Costs />
        </Part>

        <Part
          className="bg-[#f1f3f6]"
          title="Bring the CLIs you have"
          text="One is enough to start. With more, they work as one team, each on your own login."
        >
          <ul className="grid gap-x-20 lg:grid-cols-2">
            {CLIS.map((c) => (
              <li key={c.name} className="flex gap-5 border-t border-foreground/15 py-7">
                <Mark cli={c.mark} className="mt-0.5 size-8 shrink-0" />
                <div>
                  <h3 className="text-2xl font-bold tracking-tight">{c.name}</h3>
                  <p className="mt-1.5 text-lg">{c.plan}</p>
                </div>
              </li>
            ))}
          </ul>
          <p className="mt-10 max-w-[62ch] text-lg leading-relaxed">
            Codex is built from its documentation and not yet run by us, and Copilot only works when you name it. <Link href={doc("install.md")}>What each CLI can do</Link>
          </p>
          <p className="mt-4 max-w-[62ch] text-lg leading-relaxed">
            Some models learn from what you send them. <Link href={doc("configuration.md")}>One setting</Link> keeps all of those out.
          </p>
        </Part>

        <Part title="Every agent knows how you work">
          <Notes
            of={[
              { title: "The repo's own rules", text: "An agent starts inside the repo, with its CLAUDE.md or AGENTS.md, its skills and its hooks." },
              { title: "Your preferences", text: "Say once how you like things done. Every agent on every CLI is told when it starts." },
              { title: "Notes on a project", text: "What isn't in the code stays in private notes. Only agents on models you trust with them get to read them." },
            ]}
          />
        </Part>

        <Part className="bg-[#ffd84d]" title="Your other machines join in">
          <Notes
            of={[
              { title: "Agents anywhere", text: "Pair a server or a second PC, and a lead starts agents there too. They show up beside the others." },
              { title: "One store for all", text: "A machine you pair as your own shares your servers, notes and keys. Agents there use the keys without seeing them." },
              { title: "Follow it from anywhere", text: "Read along and answer from the desktop app, a browser or an Android phone." },
            ]}
          />
        </Part>

        <Part title="And when you need it">
          <ul className="grid gap-x-16 gap-y-10 sm:grid-cols-2">
            {MORE.map(([name, text, at]) => (
              <li key={name}>
                <h3 className="text-xl font-bold tracking-tight">
                  <Link href={doc(at)}>{name}</Link>
                </h3>
                <p className="mt-2 max-w-[46ch] text-lg leading-relaxed">{text}</p>
              </li>
            ))}
          </ul>
        </Part>

        <section id="install" className="bg-foreground text-white [--ring:#fff]">
          <div className="mx-auto max-w-[80rem] px-5 py-20 sm:px-10 sm:py-28 xl:px-0">
            <h2 className="text-4xl font-bold tracking-tight sm:text-6xl">Install agent-mesh</h2>
            <CopyCommand command={INSTALL} className="mt-9 max-w-3xl bg-white/12" />
            <p className="mt-5 max-w-[60ch] text-lg leading-relaxed">
              {NEEDS} Without Go, take a signed build from the <Link href={RELEASES}>latest release</Link>.
            </p>
            <h3 className="mt-16 border-t border-white/25 pt-10 text-2xl font-bold tracking-tight">Know this first</h3>
            <ul className="mt-6 grid gap-x-20 gap-y-6 text-lg leading-relaxed text-white/85 lg:grid-cols-2">
              {[PERMISSIONS, COST, RELAY, SYSTEMS].map((t) => (
                <li key={t}>{t}</li>
              ))}
            </ul>
            <p className="mt-14 flex flex-wrap gap-x-8 gap-y-3 text-lg">
              <span>Free under the Apache License 2.0</span>
              <Link href={doc("guide.md")}>User guide</Link>
              <Link href={doc("compare.md")}>How it compares</Link>
            </p>
          </div>
        </section>
      </main>
    </>
  )
}
