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

<p align="center"><a href="#what-you-get">Features</a> · <a href="#how-it-compares">Compare</a> · <a href="#install">Install</a> · <a href="#supported-agent-clis">Agent CLIs</a> · <a href="docs/README.md">Docs</a> · <a href="CONTRIBUTING.md">Contribute</a></p>

<p align="center">
  <picture>
    <source srcset="docs/media/hero.webp" type="image/webp">
    <img src="docs/media/hero.poster.jpg" alt="The desktop app: a worker's plan in shop-api, with Approve and Request changes" width="100%">
  </picture>
</p>

**The agents run on their own.** An agent in each repo writes a plan; the lead approves it (or you can, or have plans wait in a project's autonomy setting), then the same conversation builds it, runs the checks and opens a PR another agent reviews.

<img src="docs/media/feature-plan.jpg" alt="A plan with findings, steps and done-when, Approve and Request changes" width="100%">

**Every agent in one view.** A tile for each live agent with its last lines, what needs you at the top, one click into its terminal or chat.

<img src="docs/media/feature-watch.jpg" alt="Watch all: a tile for each live agent, with what needs you at the top" width="100%">

**Your servers, known to every agent.** Hosts, notes and secrets live in one knowledge store; agents use a secret and never read it.

<img src="docs/media/feature-knowledge.jpg" alt="Settings, Knowledge: guidance, hosts and notes" width="100%">

**Keep working from your phone.** Answer what needs you, read an agent and send it a message from the Android app.

<img src="docs/media/feature-android.jpg" alt="The Android app: the runs that need you, and a plan with Approve" width="100%">

<sub>Pictures of a made-up run on a throwaway daemon with a fake agent, never real data.</sub>

## What you get

Each line links to its doc.

**Run agents**
- **Agents inside your repos.** `/delegate` hands a repo's part of a change, or a question, to an agent running in that repo with its own rules, hooks and skills: [guide](docs/guide.md#ways-to-use-it).
- **Plan first, then build.** Nothing is edited until the plan is approved, by the lead or, if you choose, by you: [how a task runs](docs/guide.md#how-a-task-runs-in-detail).
- **Reviews by other vendors.** One reviewer per PR, a relay of three model families for a risky one: [reviews](docs/guide.md#reviews-from-several-vendors).
- **A whole backlog at once.** `/delegate work through TODO.md`: themed groups, one PR each, one go: [backlog](docs/guide.md#work-through-a-backlog).
- **Schedules.** Start a run on a cron spec or when a PR opens, CI fails or you deploy: [schedules](docs/guide.md#schedules).
- **Your own session as the lead.** `mesh adopt` turns your running Claude Code, Antigravity (`agy`) or OpenCode session into a run's lead: [adopt](docs/guide.md#who-decides-autonomy-modes-and-quota).
- **Super projects.** Group several repos into one tree with one agent across them, loading each repo's rules, skills and subagents where the CLI can: [super projects](docs/guide.md#super-projects-one-agent-across-several-repos).

**Spend less**
- **The right model and effort per task.** Tiers from `light` to `strong` and profiles pick each worker's CLI, model and effort: [tiers](docs/guide.md#let-a-root-direct-cheaper-models-on-your-other-subscriptions).
- **Chains that stay current.** The maintainers' signed chains file reaches hosts that never set their own within hours, no release needed; a chain you set stays yours until you reset it to follow again (`mesh defaults`), and telling it your Claude, agy or OpenCode Go plan adapts that CLI's chains to the plan while they keep following: [configuration](docs/configuration.md#make-it-yours).
- **Standard or budget** per run, project or host: budget never shapes the lead chain (`leads.chain`, your ordered CLI/model/effort list for a new run's lead: a lead runs at its chain entry's effort in every mode), and a chain lead whose pool runs out is moved to the next usable entry (`limits.auto` `switch`); `mesh switch <root> --chain` puts an already-running lead onto the chain: [modes](docs/guide.md#who-decides-autonomy-modes-and-quota).
- **Token optimisation.** Lean sessions (about 39k tokens per call), idle agents closed and reopened in the same conversation, small tasks straight to a PR: [what it costs](docs/configuration.md#what-it-costs).
- **Spend and usage trackers.** Quota windows with pace, a reserve per vendor, tokens and API-equivalent cost (`mesh usage`, `mesh cost`), and more than one account per CLI, each with its own windows and holds, shown and picked in the app: [what it costs](docs/configuration.md#what-it-costs).

**Watch and steer**
- **Desktop, browser, Android and CLI** on the same daemon: pipeline per worker, live dock, Watch all, chat or raw terminal, notifications: [the apps](docs/guide.md#the-apps).
- **A browser, nothing to install.** Open [agent-mesh.luisotee.com](https://agent-mesh.luisotee.com), sign in with a code from the app or `mesh pair-browser`, and get the same UI on any device through the encrypted hosted relay: [web client](docs/guide.md#in-a-browser).
- **Meeting and voice recording.** Record a meeting or call, transcribed as it goes; an agent summarises it with decisions and tasks; dictate to any agent: [recordings](docs/guide.md#voice-and-recordings).
- **Preferences said once** reach every agent on every CLI, free models included: [guidance](docs/guide.md#say-it-once-your-preferences-reach-every-agent).

**Servers and machines**
- **Servers managed for you.** A knowledge store of hosts, notes and sealed secrets; `mesh ssh` signs without agents seeing a key; `/server-audit` ranks and proposes fixes you approve by number: [servers](docs/guide.md#the-ones-that-work-on-their-own).
- **More than one machine.** Pair hosts and phones over a relay or Tailscale; a run on one host starts workers on another, messages across hosts, and lends them the knowledge store by lease: [machines](docs/guide.md#more-than-one-machine).
- **Works the moment you install.** A hosted relay carries your phones, desktop and the web client with no server of yours: encrypted, nothing stored, short logs ([privacy](docs/relay-privacy.md); turn it off or [self-host](docs/self-hosting.md) it).
- **Disk housekeeping.** Idle worktrees, dependency and temp folders are removed by age, with a disk alert: [daemon](daemon/README.md#retire-stop-caps).
- **A daemon that updates itself.** A released host checks for a signed release and installs it at a quiet hour, only when no agent is working, rolling back if it doesn't come back; `mesh update` does it now: [updates](daemon/README.md#updates).
- **Learn from peers.** `/find-peers` finds projects like yours, `/harvest-peers` asks them all for ideas and bugs: [peers](docs/guide.md#learn-from-projects-like-yours).

## How it compares

| | **agent-mesh** | [Paseo](https://github.com/getpaseo/paseo) | [Orca](https://github.com/stablyai/orca) | [Emdash](https://github.com/generalaction/emdash) | [Paradev](https://github.com/ParadevAI/Paradev) | [Vibe Kanban](https://github.com/BloopAI/vibe-kanban) | [Gas Town](https://github.com/gastownhall/gastown) |
|---|:---:|:---:|:---:|:---:|:---:|:---:|:---:|
| Claude Code | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| OpenCode | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Antigravity or Gemini CLI | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Codex and Cursor Agent | ❌ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Desktop app | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ |
| Desktop app on macOS | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ |
| Phone app | Android | iOS, Android | iOS, Android | ❌ | iOS, Android | ❌ | ❌ |
| Agents on other machines | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ | ❌ |
| Plan approved before any edit (by the lead or you) | ✅ | opt-in | ✅ | ❌ | opt-in | opt-in | ❌ |
| PR reviewed by another vendor's agent | ✅ | by hand | ❌ | ❌ | by hand | ❌ | ❌ |
| Quota windows shown | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ | ❌ |
| A reserve kept, work moved on a limit | ✅ | ❌ | stops when spent | ❌ | ❌ | ❌ | ❌ |
| Model and effort picked per task | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ | ✅ |
| Budget or quality mode | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ | ✅ |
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

The **daemon** runs the agents (Linux, macOS, Windows or WSL); the **apps** show and steer it. Download from the [latest release](https://github.com/Luisotee/agent-mesh/releases/latest):

| You want | Download |
|---|---|
| The daemon, the `mesh` CLI and the skills | `agent-mesh_v0.2.0_linux_amd64.tar.gz` (x86-64) or `_linux_arm64.tar.gz` (ARM); `_darwin_amd64.tar.gz` or `_darwin_arm64.tar.gz` for macOS; `_windows_amd64.zip` or `_windows_arm64.zip` (native: `bin\mesh.exe service install`) |
| The desktop app | Linux: `agent-mesh-desktop_0.2.0_amd64.deb` or `agent-mesh-0.2.0.AppImage`. macOS: `agent-mesh-0.2.0-mac-arm64.zip` (Apple Silicon) or `-mac-x64.zip` (ad-hoc signed: approve once, no self-update; [macOS](docs/install.md#macos)). Windows: `agent-mesh-Setup-0.2.0.exe` (not code-signed: SmartScreen warns once) |
| The Android app | `agent-mesh_v0.2.0_android.apk` (from the release, not Google Play) |

You need `git`, [`gh`](https://cli.github.com) logged in to GitHub (for PRs: [why](docs/install.md#what-gh-is-for)) and at least one [agent CLI](#supported-agent-clis), signed in.

> [!WARNING]
> Workers run with `--dangerously-skip-permissions`: they can run any command on your machine without asking, held by their worktree and branch, a deny list for read-only agents, and a rule never to merge or deploy. Turn it off with `mesh set --key skip_permissions --value false`. [Details](docs/install.md#requirements).

**1. Install the daemon** with the Windows installer, in a Linux or macOS terminal, or in WSL ([turn systemd on there first](docs/install.md#windows-wsl)). Windows: the installer sets up a native daemon itself, no WSL ([Windows](docs/install.md#windows)). It needs systemd user services (macOS: [launchd](docs/install.md#macos)) and [minisign](docs/install.md#minisign) (`sudo apt install minisign` on Debian/Ubuntu; others there):

```bash
V=v0.2.0; ARCH=$([ "$(uname -m)" = x86_64 ] && echo amd64 || echo arm64); OS=$([ "$(uname -s)" = Darwin ] && echo darwin || echo linux)
B=https://github.com/Luisotee/agent-mesh/releases/download/$V
curl -fsSLO https://raw.githubusercontent.com/Luisotee/agent-mesh/$V/release/minisign.pub
curl -fsSLO https://raw.githubusercontent.com/Luisotee/agent-mesh/$V/scripts/install-release.sh
curl -fsSLO $B/agent-mesh_${V}_${OS}_$ARCH.tar.gz -O $B/SHA256SUMS -O $B/SHA256SUMS.minisig
bash install-release.sh agent-mesh_${V}_${OS}_$ARCH.tar.gz --pubkey minisign.pub
```

It verifies the signature and checksum, installs into a versioned folder, starts the daemon and links `mesh` ([what is signed](docs/releases.md)). A release install updates itself from signed releases at a quiet hour (`mesh update` now). From a checkout: `git clone https://github.com/Luisotee/agent-mesh && agent-mesh/install.sh` ([Go](https://go.dev) needed). Check it: `mesh hello` prints the version, and `systemctl --user is-active agent-mesh` says `active` ([if not](docs/install.md#check-that-it-works)).

**2. Open the desktop app or the web client** (optional; the CLI works alone). The app finds the daemon; a [setup agent](docs/install.md#first-run-the-setup-agent) adapts settings to your CLIs, started on the first CLI installed and not known logged out (a picker lists them all, the ones that cannot run greyed with the reason). In a browser, open [agent-mesh.luisotee.com](https://agent-mesh.luisotee.com) and sign in with the code the app shows or `mesh pair-browser` prints. Phone: `mesh pair`, then scan the code. Without the app, set your repos: `mesh set --key repos.dir --value '["~/projects"]'`.

**3. Delegate once.** From a Claude Code, Antigravity or OpenCode session in one repo, ask another: `/delegate how does shop-api compute restockedAt, and is it ever null?` A read-only agent answers. [First delegate](docs/install.md#your-first-delegate).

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

A GitHub Copilot CLI adapter exists but stays out of automatic picks until verified. Codex (`codex`, ChatGPT/API login) and Cursor (`cursor-agent`) adapters also exist, unverified live on a host with either CLI installed: workers, askers and reviewers on named tiers, with no quota read, no `mesh adopt` and no attachments yet. Each worker's CLI is picked by the task and plan's quota, or by you (`/delegate with agy: …`): [how](docs/guide.md#let-a-root-direct-cheaper-models-on-your-other-subscriptions).

## Before you try it

- **Linux, WSL, macOS (not run on a Mac yet) and native Windows, and early.** Checksums are signed for every file; the APK also carries the app's key ([verify](docs/releases.md)).
- **It spends your subscription:** every worker and reviewer is a full agent session ([how it is kept down](docs/configuration.md#what-it-costs)).
- **Remote access is on by default:** a fresh daemon joins agent-mesh's hosted relay, so a phone or a browser pairs with no server of yours; it carries encrypted traffic it can't read, keeps nothing, and sees IPs, timing and volume ([privacy](docs/relay-privacy.md); turn it off in Remote access settings).
- **Bug reports are opt-in:** the setup agent asks; if you turn them on (`mesh set --key bugs.report --value true`), a bug in agent-mesh is filed here, redacted, under your `gh` login, at most 15 a day, and an agent that had to work around a missing feature can ask for it the same way ([what is sent](docs/configuration.md#bug-reports)).

## Docs and contributing

- [`docs/README.md`](docs/README.md): the index. Start with the [user guide](docs/guide.md), [installing](docs/install.md) and [configuration](docs/configuration.md); [`docs/compare.md`](docs/compare.md) has the table's sources, [`docs/design.md`](docs/design.md) the reasons.
- [`CONTRIBUTING.md`](CONTRIBUTING.md): the toolchain, the checks (`scripts/check.sh`, about a minute), where a change goes. Bug? [Open an issue](https://github.com/Luisotee/agent-mesh/issues/new/choose); questions: [Discussions](https://github.com/Luisotee/agent-mesh/discussions). [`SECURITY.md`](SECURITY.md): vulnerabilities.

## License

[Apache License 2.0](LICENSE): free to use, change and share, commercially too. Commits up to f73ee32 (2026-11-25) were MIT, and those up to 2026-12-04 under PolyForm Noncommercial 1.0.0; the author relicensed all under Apache 2.0.
