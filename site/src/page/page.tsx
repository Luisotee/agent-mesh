import type { ReactNode } from "react"
import { COUNTED } from "@/analytics"
import { Card } from "@/app/card"
import { AgentRow, Limits, Ran, Said, Tree } from "@/app/parts"
import { CopyCommand } from "@/components/copy-command"
import { Link } from "@/components/link"
import { Logo } from "@/components/logo"
import { Mark } from "@/components/marks"
import { buttonVariants } from "@/components/ui/button"
import { COST, INSTALL, NEEDS, PERMISSIONS, PROMPT, RELAY, RELEASES, REPO, SYSTEMS, doc } from "@/content"
import { CLIS, TASKS, ember, sonnet } from "@/facts"
import { cn } from "@/lib/utils"
import { BackToInstall } from "./back-to-install"
import { Story } from "./story"
import { SuperProject } from "./super"

const WIDTH = "mx-auto max-w-[80rem] px-5 sm:px-10 xl:px-0"

function Heading({ title, text }: { title: string; text?: ReactNode }) {
  return (
    <>
      <h2 className="max-w-[20ch] text-4xl leading-[1.05] font-bold tracking-tight text-balance sm:text-6xl">{title}</h2>
      {text && <p className="mt-6 max-w-[56ch] text-lg leading-relaxed sm:text-xl">{text}</p>}
    </>
  )
}

function Part({ title, text, className, children }: { title: string; text?: ReactNode; className?: string; children: ReactNode }) {
  return (
    <section className={className}>
      <div className={cn(WIDTH, "py-20 sm:py-32")}>
        <Heading title={title} text={text} />
        <div className="mt-12 sm:mt-16">{children}</div>
      </div>
    </section>
  )
}

/** A part that shows one thing of the app beside its text. */
function Beside({ title, text, className, children }: { title: string; text: ReactNode; className?: string; children: ReactNode }) {
  return (
    <section className={className}>
      <div className={cn(WIDTH, "grid items-center gap-12 py-20 sm:py-32 lg:grid-cols-2 lg:gap-20")}>
        <div className="[&_h2]:sm:text-5xl">
          <Heading title={title} text={text} />
        </div>
        <div className="w-full max-w-xl">{children}</div>
      </div>
    </section>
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

export function Page() {
  return (
    <>
      <a href="#content" className="sr-only z-30 rounded-full bg-foreground px-5 py-3 text-base text-white focus:not-sr-only focus:fixed focus:top-3 focus:left-3">
        Skip to content
      </a>
      <header className="absolute inset-x-0 top-0 z-10 mx-auto flex max-w-[84rem] items-center justify-between px-5 py-5 sm:px-8">
        <Logo className="text-2xl" />
        <a href={REPO} data-count="github" className={buttonVariants({ variant: "ghost", className: "text-base" })}>
          GitHub
        </a>
      </header>
      <BackToInstall />
      <main id="content" tabIndex={-1} className="outline-none">
        <Story />

        <Part className="bg-[#f1f3f6]" title="One lead, every repo it takes" text="Put your repos in a super project, a group you work on together, and one lead splits the work between them. Each agent works inside its own repo, by that repo's rules.">
          <SuperProject />
        </Part>

        <Part title="Bring the CLIs you have" text="One is enough to start. With more, they work as one team, each on your own login.">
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
            <Link href={doc("install.md")}>What each CLI can do</Link>. Some models learn from what you send them: <Link href={doc("configuration.md")}>one setting</Link> keeps all of those out.
          </p>
        </Part>

        <Beside
          className="bg-[#f1f3f6]"
          title="One plan runs out and the work goes on"
          text="When a plan hits its limit, another agent takes the work over from its last commit. You decide how much of each plan stays free for you."
        >
          <Card
            side
            part={
              <>
                <Limits
                  plans={[
                    { cli: "claude", name: "Claude", windows: [[42, "13:10"], [31, "29 Dec"], null] },
                    { cli: "antigravity", name: "Antigravity", windows: [null, [64, "28 Dec"], null] },
                    { cli: "opencode", name: "OpenCode Go", windows: [[100, "13:40"], [58, "28 Dec"], [38, "10 Jan"]] },
                    { cli: "xai", name: "Grok Build", windows: [null, [22, "29 Dec"], null] },
                  ]}
                  held={{ model: ember, until: "13:40" }}
                />
                <div className="mt-4 rounded-xl bg-black/28 py-1 [&_.absolute.border-b]:hidden [&_li]:pl-1">
                  <Tree>
                    <AgentRow name={TASKS.retry.title} doing="Building" model={sonnet} />
                  </Tree>
                </div>
              </>
            }
          />
        </Beside>

        <Part title="Every agent knows how you work">
          <Notes
            of={[
              { title: "The repo's own rules", text: "An agent starts inside the repo, with its CLAUDE.md or AGENTS.md, its skills and its hooks." },
              { title: "Your preferences", text: "Say once how you like things done. Every agent on every CLI is told when it starts." },
              { title: "Notes on a project", text: "What isn't in the code stays in private notes. Only agents on models you trust with them get to read them." },
            ]}
          />
        </Part>

        <Beside
          className="bg-[#f1f3f6]"
          title="It works on your servers"
          text="Your agents know your servers, and use a key by its name without ever seeing it. Ask for a server audit and it ranks what to fix; you approve each fix by number."
        >
          <Card
            part={
              <>
                <Ran summary="Ran 2 commands" commands={["mesh ssh --host courtside -- journalctl -u api --since -7d", "mesh secret run payments-read -- /usr/local/bin/charges --twice"]} />
                <Said at="09:16">
                  <p>Found it. When the connection drops, the site sends the booking again and the API charges again.</p>
                </Said>
              </>
            }
          />
        </Beside>

        <Part className="bg-[#ffd84d]" title="Your other machines join in">
          <Notes
            of={[
              { title: "Agents anywhere", text: "Pair a server or a second PC, and a lead starts agents there too. They show up beside the others." },
              { title: "One store for all", text: "A machine you pair as your own shares your servers, notes and keys." },
              { title: "Follow it from anywhere", text: "Read along and answer from the desktop app, a browser or an Android phone." },
            ]}
          />
        </Part>

        <section id="install" className="bg-foreground text-white [--ring:#fff]">
          <div className={cn(WIDTH, "py-20 sm:py-28")}>
            <h2 className="text-4xl font-bold tracking-tight sm:text-6xl">Install <span className="whitespace-nowrap">agent-mesh</span></h2>
            {/* The prompt as a message you send, right-aligned like the story's: the same block as docs/install.md. */}
            <div className="mt-9 flex justify-end">
              <CopyCommand
                command={PROMPT}
                label="Copy the prompt"
                prose
                className="w-full max-w-2xl rounded-2xl rounded-br-[5px] bg-white/12 py-4 pr-4 pl-5 sm:pr-4 sm:pl-6"
              />
            </div>
            <p className="mt-4 ml-auto max-w-2xl text-right text-lg leading-relaxed text-white/85">It tells you what it will change and waits for your yes.</p>
            <h3 className="mt-16 border-t border-white/25 pt-10 text-2xl font-bold tracking-tight">Or by hand</h3>
            <CopyCommand command={INSTALL} className="mt-6 max-w-3xl bg-white/12" />
            <p className="mt-5 max-w-[60ch] text-lg leading-relaxed">
              {NEEDS} Without Go, take a signed build from the <Link href={RELEASES}>latest release</Link>.
            </p>
            <h3 id="know-first" className="mt-16 scroll-mt-6 border-t border-white/25 pt-10 text-2xl font-bold tracking-tight">Know this first</h3>
            <ul className="mt-6 grid gap-x-20 gap-y-6 text-lg leading-relaxed text-white/85 lg:grid-cols-2">
              {[PERMISSIONS, COST, RELAY, SYSTEMS].map((t) => (
                <li key={t}>{t}</li>
              ))}
            </ul>
            <p className="mt-14 flex flex-wrap gap-x-8 gap-y-3 text-lg">
              <span>Free under the Apache License 2.0</span>
              {COUNTED && <span>Visits to this page are counted without cookies.</span>}
              <Link href={doc("guide.md")}>User guide</Link>
              <Link href={doc("compare.md")}>How it compares</Link>
              <Link href="/privacy">Privacy</Link>
            </p>
          </div>
        </section>
      </main>
    </>
  )
}
