<h1 align="center">agent-mesh</h1>

<h3 align="center">Run, watch and steer coding agents across your repos and machines.<br>From the desktop, your phone, a browser or the CLI.</h3>

<p align="center">
  <a href="LICENSE"><img alt="License: Apache 2.0" src="https://img.shields.io/badge/license-Apache%202.0-blue.svg"></a>
  <img alt="Daemon runs on Linux, macOS and Windows" src="https://img.shields.io/badge/daemon-Linux%20%7C%20macOS%20%7C%20Windows-555.svg">
  <img alt="Claude Code" src="https://img.shields.io/badge/Claude%20Code-supported-2ea44f.svg">
  <img alt="Antigravity" src="https://img.shields.io/badge/Antigravity-supported-2ea44f.svg">
  <img alt="OpenCode" src="https://img.shields.io/badge/OpenCode-supported-2ea44f.svg">
  <a href="https://github.com/Luisotee/agent-mesh/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/Luisotee/agent-mesh?include_prereleases&label=release&color=orange"></a>
</p>

<p align="center"><b><a href="https://agent-mesh.luisotee.com/">Website</a></b> · <b><a href="https://agent-mesh.luisotee.com/app/">Open in the browser</a></b></p>

<p align="center">Made by Luis Otavio Martins, who is looking for a role: <a href="https://www.luisotee.com">portfolio</a> · <a href="https://www.linkedin.com/in/luisotee">LinkedIn</a></p>

<p align="center"><a href="#what-you-get">Features</a> · <a href="#how-it-compares">Compare</a> · <a href="#install">Install</a> · <a href="#supported-agent-clis">Agent CLIs</a> · <a href="docs/README.md">Docs</a> · <a href="CONTRIBUTING.md">Contribute</a></p>

<p align="center">
  <picture>
    <source srcset="docs/media/hero.webp" type="image/webp">
    <img src="docs/media/hero.poster.jpg" alt="The desktop app: a worker's plan for shop-api waits, is opened and approved, and the worker goes on to build it" width="100%">
  </picture>
</p>

**The agents run on their own.** An agent in each repo writes a plan; the lead approves it (or you can, or have plans wait in a project's autonomy setting), then the same conversation builds it, runs the checks and opens a PR another agent reviews.

<img src="docs/media/feature-plan.jpg" alt="A plan with findings, steps and done-when, Approve and Request changes" width="100%">

**Every agent in one view.** A lead, named by what it is about, with its agents under it, each task's road to a merged PR beside the chat, and a yellow mark on what needs you.

<img src="docs/media/feature-watch.jpg" alt="A lead's chat with its agents in the sidebar and the overview of its tasks, one of them waiting for you" width="100%">

**When a plan runs out, the work goes on.** Each plan's limits sit in the title bar; near one nothing new starts there, and a worker that hits it moves to the next model. `mesh usage` adds pace and cost.

<p align="center"><img src="docs/media/feature-limits.jpg" alt="The Limits panel: three plans, one week almost used up" width="640"></p>

**Your servers, known to every agent.** Hosts, notes and secrets live in one knowledge store; agents use a secret and never read it.

<img src="docs/media/feature-knowledge.jpg" alt="Knowledge: a server with its address, its login and what runs on it" width="100%">

**Keep working from your phone.** Answer what needs you, read an agent and send it a message from the Android app: [get it](https://agent-mesh.luisotee.com/android). On an iPhone, use the [web app](https://agent-mesh.luisotee.com/app/).

**Help get it onto Google Play:** Google asks for 12 testers for 14 days in a row before the app can be public. [Join the group](https://groups.google.com/g/agent-mesh-testers), then [become a tester](https://play.google.com/apps/testing/dev.agentmesh.android) with the same Google account, [install it](https://play.google.com/store/apps/details?id=dev.agentmesh.android), and stay in for 14 days ([steps](docs/play.md#closed-testing)). Otherwise, take the APK from the link above.

<img src="docs/media/feature-android.jpg" alt="The Android app: every lead with the ones that need you first, and a plan to approve in a lead's chat" width="100%">

<sub>Pictures of a made-up run on a throwaway daemon with fake agents, never real data.</sub>

## What you get

**Run agents**
- **Agents inside your repos.** `/delegate` hands a repo's part of a change, or a question, to an agent running in that repo with its own rules, hooks and skills: [guide](docs/guide.md#ways-to-use-it).
- **Plan first, then build.** Nothing is edited until the plan is approved, by the lead or, if you choose, by you: [how a task runs](docs/guide.md#how-a-task-runs-in-detail).
- **Reviews across vendors.** One reviewer per PR, a relay across model families for a risky one: [reviews](docs/guide.md#reviews-from-several-vendors).
- **Chat apps' own quota.** Opt in, and a cheap courier drives the Gemini app in a Chrome profile of its own: Deep Research, a second opinion, an extra reviewer, on a pool your CLIs never touch: [web chat apps](docs/webapps.md).
- **A whole backlog at once.** `/delegate work through TODO.md`: themed groups, one PR each: [backlog](docs/guide.md#work-through-a-backlog).
- **Schedules.** Start a run on a cron spec or when a PR opens, CI fails or you deploy: [schedules](docs/guide.md#schedules).
- **Your own session as the lead.** `mesh adopt` turns your running Claude Code, Antigravity (`agy`) or OpenCode session into a run's lead: [adopt](docs/guide.md#who-decides-autonomy-modes-and-quota).
- **Super projects.** Group several repos under one name, with leads that work across all of them, loading each repo's rules, skills and subagents where the CLI can: [super projects](docs/guide.md#super-projects-one-agent-across-several-repos).

**Spend less**
- **The right model and effort per task.** Tiers from `light` to `strong` and profiles pick each worker's CLI, model and effort; an unset tier is ranked from the signed model catalog, a set one is your pin: [tiers](docs/guide.md#let-a-root-direct-cheaper-models-on-your-other-subscriptions).
- **Chains that stay current.** The maintainers' signed catalog and defaults reach hosts that never set their own within hours; your own pin stays yours: [configuration](docs/configuration.md#make-it-yours).
- **Economy, balanced or quality** per run, project or host: the lead keeps its own model (`leads.chain`): [modes](docs/guide.md#who-decides-autonomy-modes-and-quota).
- **Your own local models.** A model server on your machine (Basalt, llama-server, Ollama, LM Studio) is a free, private route on OpenCode, Claude Code and Codex, started when work needs it and stopped when idle; two that share one graphics card take turns on it: [local models](docs/configuration.md#make-it-yours).
- **One-shot calls for your own programs.** `mesh llm` routes one prompt like a worker pick and returns text or schema-checked JSON, no agent started; `mesh local-hold -- <job>` frees a local model's GPU for the job: [configuration](docs/configuration.md#make-it-yours).
- **Token optimisation.** Lean sessions (about 39k tokens per call saved), idle agents reopened in the same conversation, small tasks straight to a PR: [what it costs](docs/configuration.md#what-it-costs).

**Watch and steer**
- **Desktop, browser, Android and CLI** on the same daemon: pipeline per worker, chat or raw terminal, stop and resume, notifications: [the apps](docs/guide.md#the-apps).
- **A browser, nothing to install.** [agent-mesh.luisotee.com/app](https://agent-mesh.luisotee.com/app/), signed in with a code from the app or `mesh pair-browser`, through the hosted relay: [web client](docs/guide.md#in-a-browser).
- **Go back to an earlier message:** the conversation, the files or both, after seeing what would change: [going back](docs/guide.md#who-decides-autonomy-modes-and-quota).
- **24 languages.** English and 23 more, in the apps and on the website: [languages](docs/languages.md).
- **Meeting and voice recording.** Record a meeting or call, transcribed as it goes; an agent summarises it with decisions and tasks; dictate to any agent: [recordings](docs/guide.md#voice-and-recordings).
- **Preferences said once** reach every agent on every CLI, free models included: [guidance](docs/guide.md#say-it-once-your-preferences-reach-every-agent).

**Servers and machines**
- **Your mail, calendar, files and tasks.** Connect Google and Todoist once and agents on every CLI can use them; sending, sharing and deleting wait for your yes: [connected services](docs/configuration.md#connected-services).
- **Servers managed for you.** `mesh ssh` signs without agents seeing a key; `/server-audit` proposes fixes you approve by number: [servers](docs/guide.md#the-ones-that-work-on-their-own).
- **More than one machine.** Pair hosts and phones over a relay or Tailscale; a run starts workers on another host and lends them the knowledge store by lease: [machines](docs/guide.md#more-than-one-machine).
- **Works the moment you install.** A hosted relay carries phones, desktop and web with no server of yours: encrypted, nothing stored ([privacy](docs/relay-privacy.md); or [self-host](docs/self-hosting.md) it).
- **Disk housekeeping.** Idle worktrees, dependency and temp folders removed by age, with a disk alert: [daemon](daemon/README.md#retire-stop-caps).
- **A daemon that updates itself.** A signed release installs at a quiet hour, only when no agent is working, rolling back on failure; `mesh update` does it now: [updates](daemon/README.md#updates).
- **Learn from peers.** `/find-peers` finds projects like yours, `/harvest-peers` asks them all for ideas and bugs: [peers](docs/guide.md#learn-from-projects-like-yours).

## How it compares

| | **agent-mesh** | [Paseo](https://github.com/getpaseo/paseo) | [Orca](https://github.com/stablyai/orca) | [Emdash](https://github.com/generalaction/emdash) | [Paradev](https://github.com/ParadevAI/Paradev) | [Vibe Kanban](https://github.com/BloopAI/vibe-kanban) | [Gas Town](https://github.com/gastownhall/gastown) |
|---|:---:|:---:|:---:|:---:|:---:|:---:|:---:|
| Claude Code | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| OpenCode | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Antigravity or Gemini CLI | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Codex and Grok Build | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Desktop app | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ |
| Desktop app on macOS | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ |
| Phone app | Android | iOS, Android | iOS, Android | ❌ | iOS, Android | ❌ | ❌ |
| Agents on other machines | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ | ❌ |
| Plan approved before any edit (by the lead or you) | ✅ | opt-in | ✅ | ❌ | opt-in | opt-in | ❌ |
| PR reviewed by another vendor's agent | ✅ | by hand | ❌ | ❌ | by hand | ❌ | ❌ |
| Quota windows shown | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ | ❌ |
| A reserve kept, work moved on a limit | ✅ | ❌ | stops when spent | ❌ | ❌ | ❌ | ❌ |
| Model and effort picked per task | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ | ✅ |
| Economy, balanced or quality mode | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ | ✅ |
| Patient, normal or urgent pace | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| Cost per task | ✅ | ✅ | ✅ | ❌ | ✅ | ❌ | ✅ |
| Meeting recording, interpreted by an agent | ✅ | voice only | dictation | ❌ | dictation | ❌ | ❌ |
| Your servers, notes and secrets known to agents | ✅ | partly | ❌ | ❌ | partly | ❌ | ❌ |
| Your own session becomes the lead | ✅ | ✅ | ❌ | ❌ | ✅ | ❌ | ❌ |
| Agents message each other | ✅ | ✅ | ✅ | ❌ | ✅ | ❌ | ✅ |
| Schedules and event triggers | ✅ | ✅ | ✅ | cron | ✅ | ❌ | ❌ |
| Built-in browser, inline diff comments | ❌ | ✅ | ✅ | — | ✅ | ✅ | — |
| Tickets in (Linear, GitHub, Jira) | ❌ | — | ✅ | ✅ | ✅ | ✅ | — |

For the others, ✅ was found in the project's repo and ❌ was not (December 2026: read, not run); — not checked; agent-mesh's ❌ is a known gap. [Sources](docs/compare.md).

## Install

Paste this into any coding agent that runs commands:

```text
Install agent-mesh on this computer and set it up with me.
Fetch https://agent-mesh.luisotee.com/install.md with curl, read all of it (not a summary) and follow "For the agent installing this".
Before you change anything, tell me what you will install and change, and wait for my yes. If a step fails, stop and show me the error and the section of that page, not a workaround.
```

It tells you what it will change and waits for your yes. Or by hand: the [install guide](docs/install.md) has the commands and what an install changes. You need git, [`gh`](https://cli.github.com) for PRs ([why](docs/install.md#what-gh-is-for)) and one [agent CLI](#supported-agent-clis).

> [!WARNING]
> Workers run with `--dangerously-skip-permissions`: they can run any command on your machine without asking, held by their worktree and branch, a deny list for read-only agents, and a rule never to merge or deploy. Turn it off with `mesh set --key skip_permissions --value false`. [Details](docs/install.md#requirements).

The **daemon** runs the agents (Linux, macOS, Windows or WSL); the **apps** show and steer it. The desktop app and daemon both run on a Mac (tested on GitHub's hosted Macs, not a personal one: [the app's first open](docs/install.md#the-desktop-app-on-macos)). Downloads: [latest release](https://github.com/Luisotee/agent-mesh/releases/latest) ([every file](docs/releases.md)).

- **Check it:** `mesh hello` ([if not](docs/install.md#check-that-it-works)).
- **Open the desktop app or web client** (optional; the CLI works alone): a lead in [General](docs/install.md#first-run-general) adapts settings to your CLIs. Phone: `mesh pair`; without the app, `mesh set --key repos.dir --value '["~/projects"]'`.
- **Delegate once:** `/delegate how does shop-api compute restockedAt, and is it ever null?` from a Claude Code, Antigravity or OpenCode session; a read-only agent answers ([first delegate](docs/install.md#your-first-delegate)).

## Supported agent CLIs

agent-mesh runs the CLIs you already pay for, as real sessions: chat or raw terminal, your login, your plan. You need one, not all, and can mix them in one run; a missing one is skipped. The ❌ are gaps today, not preferences ([TODO](TODO.md)).

| | Claude Code (`claude`) | Antigravity (`agy`, Gemini) | OpenCode (`opencode`, free models and OpenCode Go) |
|---|:---:|:---:|:---:|
| Workers, askers and reviewers | ✅ | ✅ | ✅ |
| Quota read, a reserve kept, models moved on a limit | ✅ | ✅ | ✅ |
| Your preferences in every session | ✅ | ✅ | ✅ |
| Leads a run (the root) | ✅ | ✅ | ✅ |
| `/delegate` from your own session | ✅ | ✅ | ✅ |
| `mesh adopt`: your session becomes the lead in place | ✅ | ✅ | ✅ |

Copilot runs only when you name it. Codex is picked like any other once it is installed and logged in, but it is built from its published docs and not yet run live (no `mesh adopt`, attachments or quota read beyond ChatGPT auth yet). Grok Build (Cursor's successor) is verified live on grok 2.0.21, quota read included. Each worker's CLI is picked by the task, or by you (`/delegate with agy: …`): [how](docs/guide.md#let-a-root-direct-cheaper-models-on-your-other-subscriptions).

## Before you try it

- **Linux, WSL, macOS and native Windows, and early.** The Mac builds were tested on GitHub's hosted Macs, not on a personal one: please report problems. Every file's checksum is signed; the APK also carries the app's key ([verify](docs/releases.md)).
- **It spends your subscription:** every worker and reviewer is a full agent session ([how it is kept down](docs/configuration.md#what-it-costs)).
- **Remote access is on by default:** a fresh daemon joins the hosted relay (encrypted, nothing kept; it sees IPs, timing and volume — [privacy](docs/relay-privacy.md); off in Remote access settings).
- **Bug reports are opt-in:** if you turn them on, a bug in agent-mesh is filed here, redacted, under your `gh` login ([what is sent](docs/configuration.md#bug-reports)).

## Docs and contributing

- [`docs/README.md`](docs/README.md): the index. Start with the [user guide](docs/guide.md), [installing](docs/install.md) and [configuration](docs/configuration.md); [`docs/compare.md`](docs/compare.md) has the table's sources, [`docs/design.md`](docs/design.md) the reasons.
- [`CONTRIBUTING.md`](CONTRIBUTING.md): the toolchain, the checks (`scripts/check.sh`, about a minute), where a change goes. Bug? [Open an issue](https://github.com/Luisotee/agent-mesh/issues/new/choose); questions: [Discussions](https://github.com/Luisotee/agent-mesh/discussions). [`SECURITY.md`](SECURITY.md): vulnerabilities.

## Who made this

I'm Luis, an AI & Full-Stack Engineer in Essen, Germany, and I'm looking for my next role: remote, or on-site and hybrid anywhere in the EU. I designed agent-mesh and directed the agents that wrote most of it. If you'd like that on your team, [email me](mailto:luisotaviomgrcont@gmail.com) (luisotaviomgrcont@gmail.com).

Luis Otavio Martins: AI Engineer, Full-Stack Engineer, Forward Deployed Engineer. [Portfolio](https://www.luisotee.com) · [CV](https://www.luisotee.com/resume) · [LinkedIn](https://www.linkedin.com/in/luisotee)

## License

[Apache License 2.0](LICENSE): free to use, change and share, commercially too. Commits up to f73ee32 (2026-11-25) were MIT, and those up to 2026-12-04 under PolyForm Noncommercial 1.0.0; the author relicensed all under Apache 2.0.
