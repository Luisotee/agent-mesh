# Plan: <short title>

Repo: <path> · Branch: mesh/<run>/<slug> · Agent: <your name> (<model>/<effort>)
Front-end: <yes or no: yes when most of the change is what a user sees (screens, layout, styling, design)>
Needs: <skills or MCP servers the build needs, by name, or none>

A group's plan covers all its tasks: Goal, Findings, Files and Steps get a subsection per task, and a "Maybe" task says do or decline, with the evidence. Write it briefly: lead with what matters, keep every fact, reason and caveat the reviewer needs, and don't restate the task or narrate your research.

## Goal
One or two sentences: the outcome, not the steps.

## Findings
What your research found, with file paths and function names: where the behaviour lives today, a bug's root cause and how you reproduced it, what the existing tests cover. The reviewer hasn't read the code, so they judge the plan by this.

**Docs checked:** each library, framework, SDK, CLI or service the change plans against, with the version and where you read its current docs (`context7: connectrpc 1.19`, a URL); "none" when it touches only the repo's own code, or what you couldn't check and why (PROTOCOL rule 12).

## Files
The files to create or change, one line each on what changes. Name the existing functions and utilities to reuse, with their paths.

## Invariants
Rules that must still hold afterwards: conventions from the repo's CLAUDE.md/AGENTS.md that this change touches, contracts with other services, security rules.

## Steps
1. …
2. …

**PRs:** one, unless a split pays for itself (an API change that regenerates the clients, a part another worker needs merged first, a part of another risk, a part of more than about 25 hand-written files, generated code, lockfiles, fixtures, golden files and pure moves not counted). For each PR past the first: what it holds and why it can't ship with the rest, in a line.

## Done when
The exact command(s) that must pass: the repo's own checks, e.g. `pnpm lint && pnpm build`. No trying out as a user would, no screenshots, unless the task asks for them.

## Self-check
What the `check-plan` skill found, in a few lines: its verdict (GO / FIX / RETHINK), the load-bearing claims marked FACT (with where you saw it) or GUESS, the strongest objection and what settled it, and the prior art. What's still open goes in the next section.

## Open questions / risks
- Decisions you'd like the reviewer to make, each with the options and your recommendation.
- What could go wrong, and how you'll notice.

## Out of scope
What you won't do, even if it looks related.
