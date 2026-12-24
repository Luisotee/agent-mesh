import type { CSSProperties, ReactNode } from "react"
import { CopyCommand } from "@/components/copy-command"
import { Logo } from "@/components/logo"
import { type Cli, Mark } from "@/components/marks"
import { Button } from "@/components/ui/button"
import { COST, INSTALL, NEEDS, PERMISSIONS, RELAY, RELEASES, REPO, SYSTEMS, WEB_APP, doc } from "@/content"
import { App } from "./app"

const STAGES = [
  ["Plan", "The worker reads the repo first and writes down what it will change. Nothing is edited until the plan is approved, by the lead or by you. Small tasks skip this step."],
  ["Build", "The same conversation goes on, in a worktree of its own. Your checkout is never touched."],
  ["Review", "An agent of another vendor reads the pull request. The worker checks each finding and fixes what holds up."],
  ["Checks", "The repo's own checks have to pass."],
  ["Merged", "By the lead or by you: you choose per project. You get one report."],
]

const CLIS: [Cli, string, string][] = [
  ["claude", "Claude Code", "claude"],
  ["antigravity", "Antigravity", "agy"],
  ["opencode", "OpenCode", "opencode"],
]

/** A section wears a project's colour, as the app's window does when that project is open. */
function Panel({ tone, tint, title, children }: { tone: string; tint: string; title: string; children: ReactNode }) {
  return (
    <section style={{ "--tone": tone, "--tint": tint } as CSSProperties} className="rounded-3xl bg-tint px-6 py-12 sm:px-12 sm:py-20 md:ml-28 md:rounded-r-none lg:px-20">
      <h2 className="max-w-[24ch] text-balance text-3xl leading-tight font-bold text-tone sm:text-5xl">{title}</h2>
      {children}
    </section>
  )
}

export function RailPage() {
  return (
    <>
      <div className="flex h-svh min-h-[42rem] flex-col">
        <header className="flex shrink-0 items-center justify-between px-5 py-3.5">
          <Logo className="text-lg" />
          <nav aria-label="Site" className="flex items-center gap-1">
            <Button asChild variant="ghost" className="max-sm:hidden">
              <a href={doc("README.md")}>Docs</a>
            </Button>
            <Button asChild variant="ghost">
              <a href={REPO}>GitHub</a>
            </Button>
          </nav>
        </header>
        <div className="flex shrink-0 flex-col gap-4 px-5 pt-2 pb-6 md:flex-row md:items-end md:justify-between md:pt-5 md:pr-8 md:pb-8 md:pl-32">
          <div>
            <h1 className="text-[1.75rem] leading-[1.12] font-extrabold tracking-tight sm:text-4xl lg:text-5xl">All your coding agents in one window</h1>
            <p className="mt-2.5 max-w-[62ch] text-muted-foreground max-sm:text-[0.9375rem] sm:text-lg">
              One in each repo, on the Claude Code, Antigravity and OpenCode you already pay for.
              <span className="max-sm:hidden"> This one works: approve the plan.</span>
            </p>
          </div>
          <div className="flex shrink-0 gap-2.5">
            <Button asChild size="lg" className="h-11 px-5 text-base font-semibold">
              <a href="#install">Install</a>
            </Button>
            <Button asChild size="lg" variant="secondary" className="h-11 px-5 text-base font-semibold">
              <a href={WEB_APP}>Open in the browser</a>
            </Button>
          </div>
        </div>
        <div role="group" aria-label="The app, with made-up projects" className="min-h-0 flex-1">
          <App />
        </div>
      </div>

      <main className="grid gap-3 py-3">
        <Panel tone="#b99bff" tint="#2e2650" title="Five steps from your sentence to a merged change">
          <ol className="mt-12 grid gap-8 lg:grid-cols-5 lg:gap-5">
            {STAGES.map(([name, text]) => (
              <li key={name} className="border-t-4 border-done pt-4">
                <h3 className="text-xl font-bold">{name}</h3>
                <p className="mt-2 max-w-[48ch] leading-relaxed text-foreground/85">{text}</p>
              </li>
            ))}
          </ol>
        </Panel>

        <Panel tone="#ff86c3" tint="#44203a" title="Leave the desk, keep the agents">
          <div className="mt-8 grid items-center gap-12 lg:grid-cols-[1fr_22rem] lg:gap-20">
            <div className="grid max-w-[54ch] gap-5 self-start text-lg leading-relaxed">
              <p>The Android app shows the same projects and the same agents. When one needs a yes, your phone tells you, and you answer there.</p>
              <p>On any other device, open agent-mesh in a browser and sign in with a code. There is nothing to install.</p>
              <p>Your machine needs no open port. A hosted relay carries the traffic end-to-end encrypted and keeps nothing, or you run your own.</p>
            </div>
            <div role="group" aria-label="The app on a phone, with made-up projects" className="mx-auto h-[41rem] w-full max-w-[22rem] overflow-hidden rounded-[2.5rem] border-8 border-black pt-3 [background:var(--background)]">
              <App phone />
            </div>
          </div>
        </Panel>

        <Panel tone="#6fd3ff" tint="#15394d" title="Bring the subscriptions you have">
          <p className="mt-6 max-w-[58ch] text-lg leading-relaxed">
            Each agent is a real session of its own command-line tool, on your login and your plan. You need one of the three, not all, and can mix them in one job.
            agent-mesh reads each plan's quota, starts nothing new on one that is 90% used, and moves a worker that hits a limit to the next model.
          </p>
          <ul className="mt-10 grid gap-x-14 gap-y-5 sm:flex sm:flex-wrap">
            {CLIS.map(([cli, name, command]) => (
              <li key={cli} className="flex items-center gap-4 text-2xl font-bold">
                <Mark cli={cli} className="size-8 text-tone" />
                {name}
                <code className="font-mono text-base font-normal text-muted-foreground">{command}</code>
              </li>
            ))}
          </ul>
        </Panel>

        <div id="install" className="scroll-mt-3">
          <Panel tone="#b9d96a" tint="#323d1a" title="Install it">
            <CopyCommand command={INSTALL} className="mt-8 max-w-3xl bg-background" />
            <p className="mt-5 max-w-[62ch] text-lg leading-relaxed">
              {NEEDS} Without Go, take a signed build from the{" "}
              <a className="rounded-xs underline underline-offset-4 outline-offset-4 hover:text-tone focus-visible:outline-2" href={RELEASES}>
                latest release
              </a>
              .
            </p>
            <h3 className="mt-14 text-xl font-bold">Know this first</h3>
            <ul className="mt-4 grid max-w-6xl gap-x-14 gap-y-5 leading-relaxed text-foreground/85 lg:grid-cols-2">
              {[PERMISSIONS, COST, RELAY, SYSTEMS].map((t) => (
                <li key={t}>{t}</li>
              ))}
            </ul>
          </Panel>
        </div>
      </main>
      <footer className="flex flex-wrap items-center justify-between gap-4 px-5 py-8 text-muted-foreground md:pr-8 md:pl-32">
        <span>Free under the Apache License 2.0</span>
        <a className="rounded-xs underline underline-offset-4 outline-offset-4 focus-visible:outline-2" href={doc("compare.md")}>
          How it compares
        </a>
      </footer>
    </>
  )
}
