<h1 align="center">agent-mesh</h1>

<h3 align="center">Delegate work to coding agents that live in your other repos.<br>Review what they send back.</h3>

<p align="center">
  <a href="LICENSE"><img alt="License: PolyForm Noncommercial" src="https://img.shields.io/badge/license-PolyForm%20Noncommercial-blue.svg"></a>
  <img alt="Runs on Linux and WSL" src="https://img.shields.io/badge/runs%20on-Linux%20%7C%20WSL-555.svg">
  <img alt="Works with Claude Code, Antigravity and OpenCode" src="https://img.shields.io/badge/works%20with-Claude%20Code%20%7C%20Antigravity%20%7C%20OpenCode-d97757.svg">
  <a href="https://github.com/Luisotee/agent-mesh/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/Luisotee/agent-mesh?include_prereleases&label=release&color=orange"></a>
</p>

<p align="center"><a href="#install">Install</a> · <a href="#supported-agent-clis">Agent CLIs</a> · <a href="#how-it-works">How it works</a> · <a href="docs/README.md">Docs</a> · <a href="#before-you-try-it">Limits</a> · <a href="CONTRIBUTING.md">Contribute</a></p>

<p align="center">
  <picture>
    <source srcset="docs/media/hero.webp" type="image/webp">
    <img src="docs/media/hero.poster.jpg" alt="The desktop app: a worker's plan arrives in shop-api and waits for Approve; one click, and the worker starts building" width="900">
  </picture>
  <br><sub>The desktop app on a made-up run (a throwaway daemon with a fake agent, never real data).</sub>
</p>

You are working in one repo and the change needs another. Today you either stop and brief a fresh agent from scratch, or let your current one edit a repo whose rules it never read.

**agent-mesh lets the Claude Code, Antigravity or OpenCode session you already use hand each repo's part to an agent running *inside* that repo:** with that repo's own rules loaded (its `CLAUDE.md`, hooks and skills), on a separate git branch so your checkout is never touched, in a terminal you can open. The agent plans first and nothing is edited until the plan is approved; then it opens a pull request and a second agent reviews it. A desktop app and an Android app show every run and let you step in.

It is for developers who already use one of those agent CLIs and work across more than one repo.

## Install

agent-mesh has two parts: the **daemon** (it runs the agents; Linux or WSL) and the **apps** (desktop and Android, they show and steer it). Download from the [v0.1.0 release](https://github.com/Luisotee/agent-mesh/releases/tag/v0.1.0) (a pre-release):

| You want | Download |
|---|---|
| The daemon, the `mesh` CLI and the skills, on Linux or WSL | `agent-mesh_v0.1.0_linux_amd64.tar.gz` (x86-64) or `agent-mesh_v0.1.0_linux_arm64.tar.gz` (ARM) |
| The desktop app on Linux | `agent-mesh-desktop_0.1.0_amd64.deb` or `agent-mesh-0.1.0.AppImage` |
| The desktop app on Windows | `agent-mesh-Setup-0.1.0.exe` (or `agent-mesh-0.1.0-win.zip`): not code-signed, so SmartScreen warns on the first run; it finds the daemon in your WSL distro |
| The Android app | `agent-mesh_v0.1.0_android.apk`: install it from the release (not on Google Play) |

There is no macOS build. You need `git`, [`gh`](https://cli.github.com) logged in to GitHub, and at least one [agent CLI](#supported-agent-clis).

> [!WARNING]
> Workers run with `--dangerously-skip-permissions`: they can run any command on your machine without asking, held only by their own git worktree and branch, a deny list for read-only agents, and a rule to push their own branch and never merge or deploy. Use it where that is acceptable, or turn it off (`mesh set --key skip_permissions --value false`). [Details](docs/install.md#requirements).

**1. Install the daemon**, in a terminal of the Linux machine, or **inside your WSL distro on Windows** (it needs systemd user services and [minisign](https://jedisct1.github.io/minisign/) to check the download):

```bash
B=https://github.com/Luisotee/agent-mesh/releases/download/v0.1.0
curl -fsSLO https://raw.githubusercontent.com/Luisotee/agent-mesh/v0.1.0/release/minisign.pub
curl -fsSLO https://raw.githubusercontent.com/Luisotee/agent-mesh/v0.1.0/scripts/install-release.sh
curl -fsSLO $B/agent-mesh_v0.1.0_linux_amd64.tar.gz -O $B/SHA256SUMS -O $B/SHA256SUMS.minisig
bash install-release.sh agent-mesh_v0.1.0_linux_amd64.tar.gz --pubkey minisign.pub
```

It checks the signature against the pinned key and the archive's checksum, then installs and starts the daemon (a systemd user service), links `mesh` and adds the skills ([what is signed](docs/releases.md)). To build from a checkout instead: `git clone https://github.com/Luisotee/agent-mesh && agent-mesh/install.sh` ([Go](https://go.dev) needed).

**2. Open the desktop app.** It finds the daemon on this machine (in a WSL distro, on Windows) and a setup agent helps you adapt the settings to what you have. For the phone, run `mesh pair` and scan the code.

**3. Use it.** From Claude Code or `agy`, in any repo, `/delegate` hands work to another one (below). [`docs/install.md`](docs/install.md) has what the installer writes, how to upgrade, and `systemctl --user is-active agent-mesh` to check the daemon.

## Supported agent CLIs

agent-mesh runs the CLIs you already pay for, as real sessions: chat or the raw terminal, your login, your plan. Each is optional, but you need one.

| CLI | What agent-mesh uses it for |
|---|---|
| **Claude Code** (`claude`) | The default for roots and workers: planning, building and reviews. Your own session can `/delegate` from it |
| **Antigravity** (`agy`, Gemini) | A second model family: workers that type on your Google plan while Claude plans, and reviews by another vendor. `/delegate` works from it too |
| **OpenCode** (`opencode`) | The free models and OpenCode Go (DeepSeek V4.1 Flash): questions about a repo, cheap tasks, an extra reviewer |
| **GitHub Copilot CLI** (`copilot`) | An adapter exists, but it stays out of the automatic picks until it is verified live |

The CLI of a worker is picked by the task and your plans' quota, or by you (`/delegate with agy: …`). Missing CLIs are skipped, never required. Details: [guide](docs/guide.md#let-claude-direct-cheaper-models-on-your-other-subscriptions).

## How it works

You are building a feature in `shop-web` and find that `shop-api` doesn't return the field you need. You stay where you are and type one command (`/delegate` is a skill agent-mesh adds to your Claude Code or Antigravity session):

```
/delegate shop-api should return `restockedAt` on GET /products/:id; shop-web needs it for the "back in stock" badge
```

<p align="center"><img src="docs/media/flow.svg" alt="You talk to a root agent; it starts one worker inside each repo; each worker researches, plans, waits for approval, codes, tests and opens a PR; a reviewer reads the PR" width="900"></p>

1. **A root agent proposes the work** (which repo, how big, which model) and waits for your go.
2. **A worker starts inside `shop-api`,** in its own git worktree and terminal, with that repo's rules, skills and hooks.
3. **It researches and sends a plan.** The root (or you) approves it or sends it back. Nothing is edited before approval.
4. **The same agent does the work,** in the same conversation, so no research is lost. It runs the repo's tests, lint and build, then opens a PR.
5. **A reviewer reads the PR,** and the worker that wrote it fixes what holds up. Risky changes (money, data that matters, a deploy) get a relay of three reviewers in a row, each from a different model family than the one before.
6. **You get one report** with the PR link and the checks that passed. Your own session never stopped.

More to ask for: a question about another repo, a whole `TODO.md`, a review of PR #88, a server audit: [the guide](docs/guide.md#ways-to-use-it).

## See it

<table>
<tr>
<td width="29%"><img src="docs/media/tour/permission.jpg" alt="The desktop app: a permission request with Allow and Deny, next to a plan waiting for Approve"></td>
<td width="29%"><img src="docs/media/tour/watch.jpg" alt="Watch all: a tile for each live agent"></td>
<td width="29%"><img src="docs/media/tour/usage.jpg" alt="Usage and cost: each CLI's quota windows with their pace"></td>
<td width="13%" align="center"><picture><source srcset="docs/media/android.webp" type="image/webp"><img src="docs/media/android.poster.jpg" alt="Screen recording of the Android app: a plan waits, is opened and answered" width="100%"></picture></td>
</tr>
</table>

<sub>What waits on you, every live agent, quota and pace, and the Android app: the apps are optional clients of the same daemon, and a CLI works without them ([the apps](docs/guide.md#the-apps)). All a made-up run on a throwaway daemon.</sub>

## And more

[Autonomy, modes and a quota reserve](docs/guide.md#who-decides-autonomy-modes-and-quota) · [what you see while it works, and preferences that reach every agent](docs/guide.md#what-you-see-while-it-works) · [schedules](docs/guide.md#schedules) · [more than one machine, relay or Tailscale, and a break-glass key against lockout](docs/guide.md#more-than-one-machine) · [voice, notifications, the desktop and phone apps](docs/guide.md#the-desktop-app) · [plugins and `mesh adopt`](docs/guide.md#plugins).

## How it compares

| | What it is | Agent CLIs | Phone |
|---|---|---|---|
| **agent-mesh** | Hand each repo's part of a change from your own session to an agent inside that repo; plan first, then PR and review | Claude Code, Antigravity, OpenCode | Android |
| [Paseo](https://github.com/getpaseo/paseo) | A daemon with desktop, mobile, web and CLI clients; agents start agents | Claude Code, Codex, Copilot, OpenCode, Antigravity and more | iOS, Android |
| [Orca](https://github.com/stablyai/orca) (stablyai) | An agent IDE with worktrees, chat or terminal, bots from Slack and Linear | Claude Code, Codex | iOS, Android |
| [Orca](https://github.com/fmfsaisai/orca) (fmfsaisai) | A tmux lead pane dispatching to worker panes | Any CLI as lead or worker | none |
| [Emdash](https://github.com/generalaction/emdash) | A desktop app for agents in parallel worktrees, tickets in, PRs out | Claude Code, Codex, Cursor, OpenCode, Copilot and more | not listed |
| [Paradev](https://github.com/ParadevAI/Paradev) | A desktop workspace for parallel agents, driven by a CLI and MCP too | Claude Code, Codex, OpenCode, Gemini, Cursor | iOS, Android |
| [Vibe Kanban](https://github.com/BloopAI/vibe-kanban) (sunsetting) | Kanban issues become agent workspaces | 10+, Claude Code, Codex, Gemini, Copilot, OpenCode | not listed |
| [Gas Town](https://github.com/gastownhall/gastown) | A "Mayor" coordinating agents, with work kept in git-backed hooks | Claude Code, Copilot, Codex, Gemini | not listed |

The others' columns are from their own READMEs (December 2026), not from running them: "not listed" means the README does not say. They run more CLIs (Codex, Cursor) and more platforms (macOS) than agent-mesh, and the daemon here is Linux and WSL only. What agent-mesh does differently, where each is ahead, and the sources: [`docs/compare.md`](docs/compare.md); why it works the way it does: [`docs/design.md`](docs/design.md).

## Before you try it

- **Linux or WSL only, and a pre-release.** No macOS build and no native Windows daemon (the Windows app talks to one in WSL); v0.1.0 has rough edges. The checksums are signed for every file; the APK also carries the app's own key ([verify](docs/releases.md)).
- **It spends your subscription.** Every worker and reviewer is a full agent session, so a task with its reviewer is two or more; the mesh keeps that down ([how](docs/configuration.md)).
- **Noncommercial licence.** [PolyForm Noncommercial 1.0.0](LICENSE): free for personal use, hobby projects, research, charities, schools and public bodies. Any commercial use, including inside a company, needs a commercial licence: contact [@Luisotee](https://github.com/Luisotee). The LICENSE text governs; commits up to f73ee32 (2026-11-25) remain under the MIT License.
- **Bug reports go out by default.** When an agent of yours hits a bug in agent-mesh itself, it files an issue here under your own `gh` login, redacted, at most 15 new issues a day. Turn it off with `mesh set --key bugs.report --value false` ([what is sent](docs/configuration.md#bug-reports)).

## Docs and contributing

- [`docs/README.md`](docs/README.md): the index. Start with the [user guide](docs/guide.md), [installing](docs/install.md) and [configuration](docs/configuration.md).
- [`docs/design.md`](docs/design.md): why it works this way, and the alternatives that lost.
- [`CONTRIBUTING.md`](CONTRIBUTING.md): the toolchain, the checks (`scripts/check.sh`, about a minute), where a change goes. Found a bug? [Open an issue](https://github.com/Luisotee/agent-mesh/issues/new/choose); a question? [Discussions](https://github.com/Luisotee/agent-mesh/discussions).
- [`SECURITY.md`](SECURITY.md): reporting a vulnerability.

## License

[PolyForm Noncommercial 1.0.0](LICENSE) (summary above; the text governs).
