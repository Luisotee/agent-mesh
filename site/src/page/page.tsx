import { Download } from "lucide-react"
import type { ReactNode } from "react"
import { COUNTED } from "@/analytics"
import { Card } from "@/app/card"
import { AgentRow, Limits, Ran, Said, Tree } from "@/app/parts"
import { CopyCommand } from "@/components/copy-command"
import { Link } from "@/components/link"
import { Logo } from "@/components/logo"
import { Mark } from "@/components/marks"
import { buttonVariants } from "@/components/ui/button"
import { AUTHOR, COST, INSTALL, LINUX_APPIMAGE, LINUX_DEB, MACOS_ARM64, MACOS_X64, NEEDS, PERMISSIONS, PROMPT, RELAY, RELEASES, SYSTEMS, WEB_APP, WINDOWS_SETUP, doc } from "@/content"
import { CLIS, TASKS, ember, sonnet } from "@/facts"
import { androidOf, currentLanguage, en, privacyOf, t, tr, tx } from "@/lang"
import { cn } from "@/lib/utils"
import { BackToInstall } from "./back-to-install"
import { Header } from "./header"
import { Translated } from "./languages"
import { Story } from "./story"
import { SuperProject } from "./super"

const WIDTH = "mx-auto max-w-[80rem] px-5 sm:px-10 xl:px-0"
/** What the app says for a window a plan doesn't have (daemon/internal/daemon/usagegaps.go). */
const NO_LIMIT = en("No limit")

const DOWNLOAD = cn(buttonVariants({ size: "lg", variant: "secondary" }), "h-12 gap-2 self-start rounded-full px-6 text-lg")
const WAY_NOTE = "text-base leading-relaxed text-white/85"

/** One way to install: what it is for, and what to press. */
function Way({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-4 border-t border-white/25 pt-6">
      <h3 className="text-2xl font-bold tracking-tight">{title}</h3>
      {children}
    </div>
  )
}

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
  // The two ways onto a phone, for the sentence that names them.
  const android = <Link href={androidOf()}>{t("get the Android app")}</Link>
  const browser = <Link href={WEB_APP}>{t("open the web app")}</Link>
  return (
    <>
      <a href="#content" className="sr-only z-30 rounded-full bg-foreground px-5 py-3 text-base text-white focus:not-sr-only focus:fixed focus:top-3 focus:left-3">
        {t("Skip to content")}
      </a>
      <Header logo={<Logo className="text-lg sm:text-2xl" />} className="absolute inset-x-0 top-0 z-10 mx-auto max-w-[84rem] px-5 sm:px-8" />
      <BackToInstall />
      <main id="content" tabIndex={-1} className="outline-none">
        <Story />

        <Part className="bg-[#f1f3f6]" title={t("One lead, every repo it takes")} text={t("Put your repos in a super project, a group you work on together, and one lead splits the work between them. Each agent works inside its own repo, by that repo's rules.")}>
          <SuperProject />
        </Part>

        <Part title={t("Bring the CLIs you have")} text={t("One is enough to start. With more, they work as one team, each on your own login.")}>
          <ul className="grid gap-x-20 lg:grid-cols-2">
            {CLIS.map((c) => (
              <li key={c.name} className="flex gap-5 border-t border-foreground/15 py-7">
                <Mark cli={c.mark} className="mt-0.5 size-8 shrink-0" />
                <div>
                  <h3 className="text-2xl font-bold tracking-tight">{c.name}</h3>
                  <p className="mt-1.5 text-lg">{tr(c.plan)}</p>
                </div>
              </li>
            ))}
          </ul>
          <p className="mt-10 max-w-[62ch] text-lg leading-relaxed">
            {tx("{link}. Some models learn from what you send them: {setting} keeps all of those out.", {
              link: <Link href={doc("install.md")}>{t("What each CLI can do")}</Link>, // lang:ok
              setting: <Link href={doc("configuration.md")}>{t("one setting")}</Link>,
            })}
          </p>
        </Part>

        <Beside
          className="bg-[#f1f3f6]"
          title={t("One plan runs out and the work goes on")}
          text={t("When a plan hits its limit, another agent takes the work over from its last commit. You decide how much of each plan stays free for you.")}
        >
          <Card
            side
            part={
              <>
                <Limits
                  plans={[
                    { cli: "claude", name: "Claude", windows: [[42, "13:10"], [31, t("29 Dec")], NO_LIMIT] }, // lang:ok
                    { cli: "antigravity", name: "Antigravity", windows: [[18, "12:30"], [64, t("28 Dec")], NO_LIMIT] }, // lang:ok
                    { cli: "opencode", name: "OpenCode Go", windows: [[100, "13:40"], [58, t("28 Dec")], [38, t("10 Jan")]] }, // lang:ok
                    { cli: "xai", name: "Grok Build", windows: [NO_LIMIT, [22, t("29 Dec")], NO_LIMIT] }, // lang:ok
                  ]}
                  held={{ model: ember, until: "13:40" }}
                />
                <div className="mt-4 rounded-xl bg-black/28 py-1 [&_.absolute.border-b]:hidden [&_li]:pl-1">
                  <Tree>
                    {/* lang:ok */}
                    <AgentRow name={tr(TASKS.retry.title)} doing="Building" model={sonnet} />
                  </Tree>
                </div>
              </>
            }
          />
        </Beside>

        <Part title={t("Every agent knows how you work")}>
          <Notes
            of={[
              { title: t("The repo's own rules"), text: t("An agent starts inside the repo, with its CLAUDE.md or AGENTS.md, its skills and its hooks.") },
              { title: t("Your preferences"), text: t("Say once how you like things done. Every agent on every CLI is told when it starts.") },
              { title: t("Notes on a project"), text: t("What isn't in the code stays in private notes. Only agents on models you trust with them get to read them.") },
            ]}
          />
        </Part>

        <Beside
          className="bg-[#f1f3f6]"
          title={t("It works on your servers")}
          text={t("Your agents know your servers, and use a key by its name without ever seeing it. Ask for a server audit and it ranks what to fix; you approve each fix by number.")}
        >
          <Card
            part={
              <>
                {/* lang:ok */}
                <Ran summary={t("Ran {n} commands", { n: 2 })} commands={["mesh ssh --host courtside -- journalctl -u api --since -7d", "mesh secret run payments-read -- /usr/local/bin/charges --twice"]} />
                <Said at="09:16">
                  <p>{t("Found it. When the connection drops, the site sends the booking again and the API charges again.")}</p>
                </Said>
              </>
            }
          />
        </Beside>

        <Part className="bg-[#ffd84d]" title={t("Your other machines join in")}>
          <Notes
            of={[
              { title: t("Agents anywhere"), text: t("Pair a server or a second PC, and a lead starts agents there too. They show up beside the others.") },
              { title: t("One store for all"), text: t("A machine you pair as your own shares your servers, notes and keys.") },
              { title: t("Follow it from anywhere"), text: t("Read along and answer from the desktop app, a browser or an Android phone.") },
            ]}
          />
        </Part>

        <section id="install" className="bg-foreground text-white [--ring:#fff]">
          <div className={cn(WIDTH, "py-20 sm:py-28")}>
            {/* lang:ok */}
            <h2 className="text-4xl font-bold tracking-tight sm:text-6xl">{tx("Install {name}", { name: <span className="whitespace-nowrap">agent-mesh</span> })}</h2>
            {/* The three ways side by side; the prompt is the widest, being a message rather than a button. */}
            <div className="mt-12 grid gap-x-10 gap-y-12 lg:grid-cols-2 xl:grid-cols-[1fr_1fr_1fr_1.7fr]">
              {/* lang:ok */}
              <Way title="Windows">
                <a href={WINDOWS_SETUP} data-count="download windows" className={DOWNLOAD}>
                  <Download aria-hidden />
                  {t("Download the installer")}
                </a>
                <p className={WAY_NOTE}>{t("The installer isn't code-signed yet: if Windows warns you, choose More info, then Run anyway.")}</p>
              </Way>
              {/* lang:ok */}
              <Way title="Linux">
                <div className="flex flex-wrap gap-2.5">
                  <a href={LINUX_DEB} data-count="download deb" className={DOWNLOAD}>
                    <Download aria-hidden />
                    {/* lang:ok */}
                    .deb
                  </a>
                  <a href={LINUX_APPIMAGE} data-count="download appimage" className={DOWNLOAD}>
                    <Download aria-hidden />
                    {/* lang:ok */}
                    AppImage
                  </a>
                </div>
                <p className={WAY_NOTE}>{tx("For x86-64. Arm builds and checksums are in the {link}.", { link: <Link href={RELEASES}>{t("latest release")}</Link> })}</p>
              </Way>
              {/* lang:ok */}
              <Way title="macOS">
                <div className="flex flex-wrap gap-2.5">
                  <a href={MACOS_ARM64} data-count="download macos arm" className={DOWNLOAD}>
                    <Download aria-hidden />
                    {/* lang:ok */}
                    Apple Silicon
                  </a>
                  <a href={MACOS_X64} data-count="download macos intel" className={DOWNLOAD}>
                    <Download aria-hidden />
                    {/* lang:ok */}
                    Intel
                  </a>
                </div>
                <p className={WAY_NOTE}>{t("Not notarized by Apple: on first open, choose Open Anyway in System Settings → Privacy & Security. Tested on GitHub's hosted Macs, not a personal one: please report problems.")}</p>
              </Way>
              <Way title={t("macOS, WSL or a server")}>
                {/* The prompt as a message you send: the same block as docs/install.md. */}
                <CopyCommand command={PROMPT} label={t("Copy the prompt")} prose className="rounded-2xl rounded-br-[5px] bg-white/12 py-4 pr-4 pl-5 sm:pr-4 sm:pl-6" />
                <p className={WAY_NOTE}>{t("Paste this into your coding agent. It tells you what it will change and waits for your yes.")}</p>
              </Way>
            </div>
            <p className="mt-12 text-lg leading-relaxed">
              {tx("Then use it from your phone: {android}, or on an iPhone {browser}.", { android, browser })}
            </p>
            <h3 className="mt-16 border-t border-white/25 pt-10 text-2xl font-bold tracking-tight">{t("Or by hand")}</h3>
            <CopyCommand command={INSTALL} className="mt-6 max-w-3xl bg-white/12" />
            <p className="mt-5 max-w-[60ch] text-lg leading-relaxed">
              {tr(NEEDS)} {tx("Without Go, take a signed build from the {link}.", { link: <Link href={RELEASES}>{t("latest release")}</Link> })}
            </p>
            <h3 id="know-first" className="mt-16 scroll-mt-6 border-t border-white/25 pt-10 text-2xl font-bold tracking-tight">{t("Know this first")}</h3>
            <ul className="mt-6 grid gap-x-20 gap-y-6 text-lg leading-relaxed text-white/85 lg:grid-cols-2">
              {[PERMISSIONS, COST, RELAY, SYSTEMS].map((note) => (
                <li key={note}>{tr(note)}</li>
              ))}
            </ul>
            <p className="mt-14 flex flex-wrap gap-x-8 gap-y-3 text-lg">
              <span>{t("Free under the Apache License 2.0")}</span>
              {COUNTED && <span>{t("Visits to this page are counted without cookies.")}</span>}
              <Link href={doc("guide.md")}>{t("User guide")}</Link>
              <Link href={doc("compare.md")}>{t("How it compares")}</Link>
              <Link href={privacyOf(currentLanguage())}>{t("Privacy")}</Link>
            </p>
            <Translated />
          </div>
        </section>
      </main>
      <footer>
        <div className={cn(WIDTH, "grid gap-x-20 gap-y-4 py-14 sm:py-16 lg:grid-cols-[1fr_2fr]")}>
          <div>
            <h2 className="text-2xl font-bold tracking-tight">{t("Who made this")}</h2>
            <p className="mt-3 text-lg leading-relaxed">Luis Otavio Martins</p> {/* lang:ok */}
            <p className="text-base leading-relaxed text-muted-foreground">AI Engineer, Full-Stack Engineer, Forward Deployed Engineer</p> {/* lang:ok */}
          </div>
          <div>
            <p className="max-w-[62ch] text-lg leading-relaxed">
              {t("I'm Luis, an AI & Full-Stack Engineer in Essen, Germany, and I'm looking for my next role: remote, or on-site and hybrid anywhere in the EU. I designed agent-mesh and directed the agents that wrote most of it. If you'd like that on your team, email me.")}
            </p>
            <p className="mt-5 flex flex-wrap gap-x-8 gap-y-3 text-lg">
              <Link href={AUTHOR.email}>{t("Email me")}</Link>
              <Link href={AUTHOR.portfolio}>{t("Portfolio")}</Link>
              <Link href={AUTHOR.linkedin}>LinkedIn</Link> {/* lang:ok */}
            </p>
          </div>
        </div>
      </footer>
    </>
  )
}
