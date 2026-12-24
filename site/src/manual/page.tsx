import { Check, X } from "lucide-react"
import type { ReactNode } from "react"
import { Logo } from "@/components/logo"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { ASK, CHANGE, COST, INSTALL, NEEDS, PERMISSIONS, RELAY, RELEASES, REPO, SYSTEMS, WEB_APP, doc } from "@/content"
import { compare } from "./compare"

const CONTENTS = [
  ["install", "Install"],
  ["first", "Your first hand-off"],
  ["task", "How a task runs"],
  ["compare", "How it compares"],
  ["before", "Before you try it"],
]

const link = "text-primary underline decoration-1 underline-offset-4 hover:decoration-2 rounded-xs focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-primary"

function A({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a href={href} className={link}>
      {children}
    </a>
  )
}

function Command({ children }: { children: string }) {
  return (
    <div className="flex items-start gap-4 rounded-sm bg-muted py-3 pr-3 pl-4">
      <code className="min-w-0 flex-1 py-1 font-mono text-sm leading-relaxed [overflow-wrap:anywhere]">{children}</code>
      <button data-copy={children} className={`${link} shrink-0 cursor-pointer px-1 py-1 text-base`} aria-live="polite">
        Copy
      </button>
    </div>
  )
}

function Section({ id, title, children }: { id: string; title: string; children: ReactNode }) {
  return (
    <section id={id} className="scroll-mt-8 pt-16">
      <h2 className="text-2xl font-bold">{title}</h2>
      <div className="mt-5 grid max-w-[66ch] gap-5">{children}</div>
    </section>
  )
}

function Value({ children }: { children: string }) {
  if (children === "✅") return <Check role="img" aria-label="yes" className="size-[1.125rem] text-primary" strokeWidth={2.5} />
  if (children === "❌") return <X role="img" aria-label="not found" className="size-[1.125rem] text-muted-foreground" strokeWidth={1.75} />
  if (children === "—") return <span className="text-muted-foreground">not checked</span>
  return children
}

const STEPS: [string, string][] = [
  ["The lead proposes the work.", "It names the repo, the size of the task and the model, and waits for your go."],
  ["A worker starts inside shop-api.", "It has its own git worktree and terminal, so your checkout is never touched. It loads that repo's rules, skills and hooks."],
  ["It researches and sends a plan.", "The lead approves it or sends it back; you can choose to approve plans yourself. Nothing is edited before approval. Small tasks skip the plan."],
  ["It does the work.", "The conversation goes on after the plan, so the research is kept. It runs the repo's checks and opens a pull request."],
  ["Another agent reviews the pull request.", "The worker checks each finding and fixes what holds up. A risky change goes through reviewers from different model families."],
  ["You get one report.", "It has the link, what changed and the checks that passed."],
]

export function ManualPage() {
  return (
    <div className="mx-auto max-w-[86rem] px-5 text-lg leading-relaxed sm:px-8">
      <header className="flex items-center justify-between py-6">
        <Logo />
        <nav aria-label="Site" className="flex gap-5 text-base">
          <A href={REPO}>GitHub</A>
          <A href={doc("README.md")}>Docs</A>
        </nav>
      </header>

      <div className="lg:grid lg:grid-cols-[11rem_minmax(0,1fr)] lg:gap-14">
        <nav aria-label="On this page" className="hidden lg:block">
          <ul className="sticky top-8 grid gap-2.5 pt-16 text-base">
            {CONTENTS.map(([id, title]) => (
              <li key={id}>
                <A href={`#${id}`}>{title}</A>
              </li>
            ))}
          </ul>
        </nav>

        <main className="min-w-0 pb-24">
          <h1 className="max-w-[23ch] pt-8 text-[2.125rem] leading-[1.15] font-bold tracking-tight text-balance sm:text-5xl lg:pt-14">
            Hand a change to an agent in another repo. Get back a reviewed pull request.
          </h1>
          <p className="mt-6 max-w-[62ch] text-xl leading-relaxed">
            agent-mesh runs the Claude Code, Antigravity and OpenCode you already pay for as one team. Each agent works inside its own repo, plans before it
            edits, and has its pull request reviewed by another vendor's agent.
          </p>

          <Section id="install" title="Install">
            <Command>{INSTALL}</Command>
            <p>
              {NEEDS} Without Go, take a signed build from the <A href={RELEASES}>latest release</A>. Check it with <code className="font-mono text-[0.9em]">mesh hello</code>.
            </p>
            <p>
              Then work from the command line, the desktop or Android app, or <A href={WEB_APP}>open it in the browser</A>.
            </p>
          </Section>

          <Section id="first" title="Your first hand-off">
            <p>In a Claude Code, Antigravity or OpenCode session in any repo, start with a question:</p>
            <Command>{ASK}</Command>
            <p>A read-only agent starts in shop-api, with that repo's own rules, and answers. Ask again later and it still has what it read. Then a change:</p>
            <Command>{CHANGE}</Command>
            <p>A worker in shop-api builds it, runs the checks and opens a pull request. Meanwhile you keep working where you are.</p>
          </Section>

          <Section id="task" title="How a task runs">
            <ol className="grid list-decimal gap-4 pl-6 marker:text-muted-foreground">
              {STEPS.map(([title, text]) => (
                <li key={title} className="pl-2">
                  <strong>{title}</strong> {text}
                </li>
              ))}
            </ol>
            <p>
              Every agent runs in a terminal you can open, and what you type there overrides whoever started it. <A href={doc("guide.md")}>The user guide</A> has the rest.
            </p>
          </Section>

          <Section id="compare" title="How it compares">
            <p>
              For the others, a check mark was found in the project's repo and a cross was not: read in December 2026, not run. A cross for agent-mesh is a known gap.{" "}
              <A href={doc("compare.md")}>Sources and where the others are ahead</A>.
            </p>
          </Section>
          <div role="region" aria-label="Comparison table" tabIndex={0} className="mt-6 focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-primary max-sm:-mx-5">
            <Table className="text-base">
              <TableHeader>
                <TableRow className="border-foreground hover:bg-transparent">
                  <TableHead className="sticky left-0 z-10 min-w-40 bg-background pl-5 sm:min-w-64 sm:pl-0">
                    <span className="sr-only">Feature</span>
                  </TableHead>
                  {compare.columns.map((c) => (
                    <TableHead key={c.name} className="px-2.5 font-bold">
                      {c.href ? <A href={c.href}>{c.name}</A> : c.name}
                    </TableHead>
                  ))}
                </TableRow>
              </TableHeader>
              <TableBody>
                {compare.rows.map(({ feature, values }) => (
                  <TableRow key={feature} className="hover:bg-transparent">
                    <th scope="row" className="sticky left-0 z-10 bg-background py-2.5 pr-3 pl-5 text-left leading-snug font-normal sm:pl-0">
                      {feature}
                    </th>
                    {values.map((v, i) => (
                      <TableCell key={compare.columns[i].name} className={`px-2.5 text-[0.9375rem] ${i === 0 ? "bg-muted" : ""}`}>
                        <Value>{v}</Value>
                      </TableCell>
                    ))}
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>

          <Section id="before" title="Before you try it">
            <ul className="grid list-disc gap-4 pl-6 marker:text-muted-foreground">
              {[PERMISSIONS, COST, RELAY, SYSTEMS].map((t) => (
                <li key={t} className="pl-2">
                  {t}
                </li>
              ))}
            </ul>
            <p>
              agent-mesh is early, and free under the Apache License 2.0. Something broken? <A href={`${REPO}/issues/new/choose`}>Open an issue</A>.
            </p>
          </Section>
        </main>
      </div>
    </div>
  )
}
