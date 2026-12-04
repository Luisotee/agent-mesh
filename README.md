<h1 align="center">agent-mesh</h1>

<h3 align="center">Run, watch and steer coding agents across your repos and machines.<br>From the desktop, your phone or the CLI.</h3>

<p align="center">
  <a href="LICENSE"><img alt="License: PolyForm Noncommercial" src="https://img.shields.io/badge/license-PolyForm%20Noncommercial-blue.svg"></a>
  <img alt="Daemon runs on Linux and WSL" src="https://img.shields.io/badge/daemon-Linux%20%7C%20WSL-555.svg">
  <img alt="Claude Code" src="https://img.shields.io/badge/Claude%20Code-supported-2ea44f.svg">
  <img alt="Antigravity" src="https://img.shields.io/badge/Antigravity-supported-2ea44f.svg">
  <img alt="OpenCode" src="https://img.shields.io/badge/OpenCode-supported-2ea44f.svg">
  <a href="https://github.com/Luisotee/agent-mesh/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/Luisotee/agent-mesh?include_prereleases&label=release&color=orange"></a>
</p>

<p align="center"><a href="#what-you-get">Features</a> · <a href="#how-it-compares">Compare</a> · <a href="#install">Install</a> · <a href="#supported-agent-clis">Agent CLIs</a> · <a href="docs/README.md">Docs</a> · <a href="CONTRIBUTING.md">Contribute</a></p>

<p align="center">
  <picture>
    <source srcset="docs/media/hero.webp" type="image/webp">
    <img src="docs/media/hero.poster.jpg" alt="The desktop app: a worker's plan arrives in shop-api and waits for Approve; one click, and the worker starts building" width="100%">
  </picture>
</p>

**Plans wait for your Approve.** An agent in each repo researches, writes a plan and stops; one click and the same conversation builds it, runs the repo's checks and opens a pull request that another agent reviews.

<img src="docs/media/feature-plan.jpg" alt="A plan with its findings, steps and done-when, waiting for Approve or Request changes" width="100%">

**Every agent in one view.** A tile for each live agent with its last lines, what needs you at the top, one click into its terminal or chat.

<img src="docs/media/feature-watch.jpg" alt="Watch all: a tile for each live agent, one with a plan waiting for approval" width="100%">

**What you spend, and how fast.** Each CLI's five-hour and weekly windows with their pace, and a reserve that stops new work before a window runs out.

<img src="docs/media/feature-usage.jpg" alt="Usage and cost: quota windows with their pace and the reserve" width="100%">

**Your servers, known to every agent.** Hosts, notes and secrets live in one knowledge store; agents use a secret and never read it.

<img src="docs/media/feature-knowledge.jpg" alt="Settings, Knowledge: guidance for all projects, hosts and notes" width="100%">

**Keep working from your phone.** Answer a plan, read an agent and send it a message from the Android app.

<img src="docs/media/feature-android.jpg" alt="The Android app: the runs waiting on you, and a plan with Approve" width="100%">

<sub>Pictures of a made-up run on a throwaway daemon with a fake agent, never real data.</sub>

## What you get

Each line links to its doc.

**Run agents**
- **Agents inside your repos.** `/delegate` hands a repo's part of a change, or a question, to an agent running in that repo with its own rules, hooks and skills, on its own git branch: [guide](docs/guide.md#ways-to-use-it).
- **Plan first, then build.** Nothing is edited until the plan is approved, by you or the lead: [how a task runs](docs/guide.md#how-a-task-runs-in-detail).
- **Reviews by other vendors.** One reviewer per PR, a relay of three model families for a risky one: [reviews](docs/guide.md#reviews-from-several-vendors).
- **A whole backlog at once.** `/delegate work through TODO.md`: themed groups, one PR each, one go from you: [backlog](docs/guide.md#work-through-a-backlog).
- **Schedules.** Start a run on a cron spec or when a PR opens, CI fails or you deploy: [schedules](docs/guide.md#schedules).
- **Your own session as the lead.** `mesh adopt` turns your running Claude Code session into a run's lead; leads can message agents of other runs: [adopt](docs/guide.md#who-decides-autonomy-modes-and-quota).

**Spend less**
- **The right model and effort per task.** Tiers (`light`, `mid`, `strong`) and profiles pick each worker's CLI, model and effort, and move it on a limit: [tiers](docs/guide.md#let-a-root-direct-cheaper-models-on-your-other-subscriptions).
- **Budget, balanced or quality** per run, project or host: [modes](docs/guide.md#who-decides-autonomy-modes-and-quota).
- **Token optimisation.** Lean sessions without the tools nobody needs (about 39k tokens per call), idle agents closed and reopened in the same conversation, small tasks straight to a PR: [what it costs](docs/configuration.md#what-it-costs).
- **Spend and usage trackers.** Quota windows with pace, a reserve per vendor, tokens and API-equivalent cost per agent, phase and model (`mesh usage`, `mesh cost`): [what it costs](docs/configuration.md#what-it-costs).

**Watch and steer**
- **Desktop, Android and CLI** on the same daemon: pipeline per worker, live dock, Watch all, chat or raw terminal, notifications: [the apps](docs/guide.md#the-apps).
- **Meeting and voice recording.** Record a meeting or a call, it is transcribed as it goes, and an agent summarises it, lists decisions and tasks; dictate to any agent: [recordings](docs/guide.md#voice-and-recordings).
- **Preferences said once** reach every agent on every CLI, free models included: [guidance](docs/guide.md#say-it-once-your-preferences-reach-every-agent).

**Servers and machines**
- **Servers managed for you.** A knowledge store of hosts, notes and sealed secrets; `mesh ssh` signs without agents seeing a key; `/server-audit` scans, ranks and proposes fixes you approve by number: [servers](docs/guide.md#the-ones-that-work-on-their-own).
- **More than one machine.** Pair hosts and phones over a relay or Tailscale; a run on one host starts workers on another; a break-glass key against lockout: [machines](docs/guide.md#more-than-one-machine).
- **Disk housekeeping.** Idle worktrees, dependency folders and temp folders are removed by age, with a disk alert: [daemon](daemon/README.md#retire-stop-caps).
- **Learn from peers.** `/find-peers` finds projects like yours, `/harvest-peers` asks them all for ideas and bugs: [peers](docs/guide.md#learn-from-projects-like-yours).

## How it compares

| | **agent-mesh** | [Paseo](https://github.com/getpaseo/paseo) | [Orca](https://github.com/stablyai/orca) | [Emdash](https://github.com/generalaction/emdash) | [Paradev](https://github.com/ParadevAI/Paradev) | [Vibe Kanban](https://github.com/BloopAI/vibe-kanban) | [Gas Town](https://github.com/gastownhall/gastown) |
|---|:---:|:---:|:---:|:---:|:---:|:---:|:---:|
| Claude Code | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| OpenCode | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Antigravity or Gemini CLI | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Codex and Cursor Agent | ❌ | Codex | ✅ | ✅ | ✅ | ✅ | ✅ |
| Desktop app | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ |
| Desktop app on macOS | ❌ | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ |
| Phone app | Android | iOS, Android | iOS, Android | ❌ | iOS, Android | ❌ | ❌ |
| Agents on other machines | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ | ❌ |
| Plan approved before any edit | ✅ | opt-in | ✅ | ❌ | opt-in | opt-in | ❌ |
| PR reviewed by another vendor's agent | ✅ | by hand | ❌ | ❌ | by hand | ❌ | ❌ |
| Quota windows shown | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ | ❌ |
| A reserve kept, work moved on a limit | ✅ | — | stops when spent | ❌ | ❌ | ❌ | ❌ |
| Model and effort picked per task | ✅ | profiles | ❌ | ❌ | ❌ | ❌ | ✅ |
| Budget or quality mode | ✅ | — | ❌ | ❌ | ❌ | ❌ | ✅ |
| Cost per task | ✅ | — | ✅ | ❌ | ✅ | ❌ | ✅ |
| Meeting recording, interpreted by an agent | ✅ | voice only | dictation | ❌ | dictation | ❌ | ❌ |
| Your servers, notes and secrets known to agents | ✅ | — | ❌ | ❌ | partly | ❌ | ❌ |
| Your own session becomes the lead | ✅ | — | ❌ | ❌ | ✅ | ❌ | ❌ |
| Agents message each other | ✅ | ✅ | ✅ | ❌ | ✅ | ❌ | ✅ |
| Schedules and event triggers | ✅ | cron | ✅ | cron | ✅ | ❌ | ❌ |
| Built-in browser, inline diff comments | ❌ | ✅ | ✅ | — | ✅ | ✅ | — |
| Tickets in (Linear, GitHub, Jira) | ❌ | — | ✅ | ✅ | ✅ | ✅ | — |
| Free for commercial use | ❌ | mostly | ✅ | ✅ | ✅ | ✅ | ✅ |

For the others, ✅ was found in the project's repo and ❌ was not found there (December 2026: read and searched, not run); — was not checked. For agent-mesh, ❌ is a gap we know. Vibe Kanban is sunsetting; Gas Town's mac and Windows desktop story is a terminal and a web dashboard. [How the table was made, and what each project is](docs/compare.md).

## Install

The **daemon** runs the agents (Linux or WSL); the **apps** show and steer it. Download from the [v0.1.0 release](https://github.com/Luisotee/agent-mesh/releases/tag/v0.1.0) (a pre-release):

| You want | Download |
|---|---|
| The daemon, the `mesh` CLI and the skills | `agent-mesh_v0.1.0_linux_amd64.tar.gz` (x86-64) or `agent-mesh_v0.1.0_linux_arm64.tar.gz` (ARM) |
| The desktop app | Linux: `agent-mesh-desktop_0.1.0_amd64.deb` or `agent-mesh-0.1.0.AppImage`. Windows: `agent-mesh-Setup-0.1.0.exe` (not code-signed: SmartScreen warns once; it finds the daemon in your WSL distro) |
| The Android app | `agent-mesh_v0.1.0_android.apk` (from the release, not Google Play) |

You need `git`, [`gh`](https://cli.github.com) logged in to GitHub, and at least one [agent CLI](#supported-agent-clis). No macOS build.

> [!WARNING]
> Workers run with `--dangerously-skip-permissions`: they can run any command on your machine without asking, held only by their own git worktree and branch, a deny list for read-only agents, and a rule to push their own branch and never merge or deploy. Use it where that is acceptable, or turn it off (`mesh set --key skip_permissions --value false`). [Details](docs/install.md#requirements).

**1. Install the daemon** in a Linux terminal, or inside your WSL distro on Windows (needs systemd user services and [minisign](https://jedisct1.github.io/minisign/)):

```bash
B=https://github.com/Luisotee/agent-mesh/releases/download/v0.1.0
curl -fsSLO https://raw.githubusercontent.com/Luisotee/agent-mesh/v0.1.0/release/minisign.pub
curl -fsSLO https://raw.githubusercontent.com/Luisotee/agent-mesh/v0.1.0/scripts/install-release.sh
curl -fsSLO $B/agent-mesh_v0.1.0_linux_amd64.tar.gz -O $B/SHA256SUMS -O $B/SHA256SUMS.minisig
bash install-release.sh agent-mesh_v0.1.0_linux_amd64.tar.gz --pubkey minisign.pub
```

It verifies the signature and checksum, then installs and starts the daemon (a systemd user service), links `mesh` and adds the skills ([what is signed](docs/releases.md)). From a checkout: `git clone https://github.com/Luisotee/agent-mesh && agent-mesh/install.sh` ([Go](https://go.dev) needed).

**2. Open the desktop app.** It finds the daemon and a setup agent adapts the settings to what you have. For the phone, run `mesh pair` and scan the code.

**3. Use it.** In any repo, from Claude Code or Antigravity, `/delegate` hands work to another one (an OpenCode session can't lead a run yet; OpenCode agents work and review). More: [`docs/install.md`](docs/install.md).

## Supported agent CLIs

agent-mesh runs the CLIs you already pay for, as real sessions: chat or the raw terminal, your login, your plan. No CLI is the default and none is required: use any one, or mix them in one run, and a missing one is skipped. The ❌ are gaps today, not preferences.

| | Claude Code (`claude`) | Antigravity (`agy`, Gemini) | OpenCode (`opencode`, free models and OpenCode Go) |
|---|:---:|:---:|:---:|
| Workers, askers and reviewers | ✅ | ✅ | ✅ |
| Quota read, a reserve kept, models moved on a limit | ✅ | ✅ | ✅ |
| Your preferences in every session | ✅ | ✅ | ✅ |
| Leads a run (the root) | ✅ | ✅ | ❌ |
| `/delegate` from your own session | ✅ | ✅ | ❌ |
| `mesh adopt`: your session becomes the lead in place | ✅ | ❌ | ❌ |

A GitHub Copilot CLI adapter exists but stays out of the automatic picks until it is verified live. The CLI of each worker is picked by the task and your plans' quota, or by you (`/delegate with agy: …`): [how](docs/guide.md#let-a-root-direct-cheaper-models-on-your-other-subscriptions).

## Before you try it

- **Linux or WSL only, and a pre-release.** No macOS build and no native Windows daemon; v0.1.0 has rough edges. Checksums are signed for every file; the APK also carries the app's own key ([verify](docs/releases.md)).
- **It spends your subscription:** every worker and reviewer is a full agent session ([how it is kept down](docs/configuration.md#what-it-costs)).
- **Bug reports go out by default:** a bug in agent-mesh itself is filed here, redacted, under your `gh` login, at most 15 a day; turn it off with `mesh set --key bugs.report --value false` ([what is sent](docs/configuration.md#bug-reports)).

## Docs and contributing

- [`docs/README.md`](docs/README.md): the index. Start with the [user guide](docs/guide.md), [installing](docs/install.md) and [configuration](docs/configuration.md); [`docs/compare.md`](docs/compare.md) has the sources of the table above, [`docs/design.md`](docs/design.md) why it works this way.
- [`CONTRIBUTING.md`](CONTRIBUTING.md): the toolchain, the checks (`scripts/check.sh`, about a minute), where a change goes. Found a bug? [Open an issue](https://github.com/Luisotee/agent-mesh/issues/new/choose); a question? [Discussions](https://github.com/Luisotee/agent-mesh/discussions). [`SECURITY.md`](SECURITY.md): reporting a vulnerability.

## License

[PolyForm Noncommercial 1.0.0](LICENSE): free for personal use, hobby projects, research, charities, schools and public bodies. Any commercial use, including inside a company, needs a commercial licence: contact [@Luisotee](https://github.com/Luisotee). The LICENSE text governs; commits up to f73ee32 (2026-11-25) remain under the MIT License.
