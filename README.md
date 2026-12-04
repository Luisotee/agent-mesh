<h1 align="center">agent-mesh</h1>

<h3 align="center">Delegate work to coding agents that live in your other repos.<br>Review what they send back.</h3>

<p align="center">
  <a href="LICENSE"><img alt="License: PolyForm Noncommercial" src="https://img.shields.io/badge/license-PolyForm%20Noncommercial-blue.svg"></a>
  <img alt="Runs on Linux and WSL" src="https://img.shields.io/badge/runs%20on-Linux%20%7C%20WSL-555.svg">
  <img alt="Works with Claude Code, Antigravity and OpenCode" src="https://img.shields.io/badge/works%20with-Claude%20Code%20%7C%20Antigravity%20%7C%20OpenCode-d97757.svg">
  <img alt="Status: pre-release" src="https://img.shields.io/badge/status-pre--release-orange.svg">
</p>

<p align="center"><a href="#install">Install</a> · <a href="#how-it-works">How it works</a> · <a href="docs/README.md">Docs</a> · <a href="#before-you-try-it">Limits</a> · <a href="CONTRIBUTING.md">Contribute</a></p>

<p align="center">
  <picture>
    <source srcset="docs/media/hero.webp" type="image/webp">
    <img src="docs/media/hero.poster.jpg" alt="The desktop app: a worker's plan arrives in shop-api and waits for Approve; one click, and the worker starts building" width="900">
  </picture>
  <br><sub>The desktop app on a made-up run (a throwaway daemon with a fake agent, never real data).</sub>
</p>

You are working in one repo and the change needs another. Today you either stop and brief a fresh agent from scratch, or let your current one edit a repo whose rules it never read.

**agent-mesh lets the Claude Code, Antigravity or OpenCode session you already use hand each repo's part to an agent running *inside* that repo:** with that repo's own rules loaded (its `CLAUDE.md`, hooks and skills), on a separate git branch so your checkout is never touched, in a terminal you can open. The agent plans first and nothing is edited until the plan is approved; then it opens a pull request and a second agent reviews it. A desktop app and an Android app show every run and let you step in.

It is for developers who already use one of those agent CLIs and work across more than one repo. It is a small Go daemon, a CLI and a few skills, not a framework.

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
5. **A reviewer reads the PR,** and the worker that wrote it fixes what holds up. Risky changes (money, data that matters, a deploy) get a relay of reviewers from different model families.
6. **You get one report** with the PR link and the checks that passed. Your own session never stopped.

## See it

<table>
<tr>
<td width="42%" valign="middle">

### The CLI sees the same run

`mesh overview` says what waits on you and what every agent is doing; `mesh log` is the timeline. The apps are clients of the same daemon, so anything you do in one shows in the other.

</td>
<td width="58%">
  <picture><source srcset="docs/media/cli.webp" type="image/webp"><img src="docs/media/cli.poster.jpg" alt="A terminal running mesh overview and mesh log against the made-up run: a plan waits on you, three agents are listed" width="100%"></picture>
</td>
</tr>
<tr>
<td width="42%" valign="middle">

### In your pocket

A real screen recording of the Android app: a plan waits on you, you open it, ask for a change, and the agent's chat picks it up. Pair a phone with `mesh pair`.

</td>
<td width="58%" align="center">
  <picture><source srcset="docs/media/android.webp" type="image/webp"><img src="docs/media/android.poster.jpg" alt="Screen recording of the Android app: a plan waits on you, the plan opens, a change is typed and sent, the agent's chat follows" width="260"></picture>
</td>
</tr>
<tr>
<td width="42%" valign="middle">

### Every agent at a glance

The side panel shows each worker's road to a merged PR (Plan, Build, Review, Checks, Merged), and the dock lists what needs you first.

</td>
<td width="58%"><img src="docs/media/promo/promo-chat.jpg" alt="The desktop app: a worker's chat with the run's pipeline and the live dock beside it" width="100%"></td>
</tr>
<tr>
<td width="42%" valign="middle">

### Your servers and notes, kept private

Hosts, notes and secrets live in one store on a machine you choose. Agents use a secret without ever reading it.

</td>
<td width="58%"><img src="docs/media/promo/promo-knowledge.jpg" alt="Settings, Knowledge: made-up hosts, notes and secrets" width="100%"></td>
</tr>
</table>

## And more

Each line links to its section of the [guide](docs/guide.md).

- **You decide how much it decides:** [autonomy per project, modes and a quota reserve](docs/guide.md#who-decides-autonomy-modes-and-quota).
- **See it, say it once:** [each agent's stage, real model and todo progress; your preferences reach every agent by themselves; idle agents are closed to save RAM](docs/guide.md#what-you-see-while-it-works).
- **Voice:** [dictate to an agent, or hit Record on a meeting and get decisions and tasks](docs/guide.md#voice-and-recordings).
- **Schedules:** [start a run on a cron, or when a PR opens, CI fails or you deploy](docs/guide.md#schedules).
- **More than one machine:** [workers on other hosts, QR pairing, a relay or Tailscale, and a break-glass key so an agent can't lock you out](docs/guide.md#more-than-one-machine).
- **Pings that matter:** [a desktop or phone notification only when an agent is stuck on you or answered you](docs/guide.md#notifications).
- **The apps:** [a command palette, Watch all, tabs and splits, rewind, six themes; on the phone prompt cards, quota bars and a usage screen with pace](docs/guide.md#the-desktop-app).
- **Extend it:** [plugins that ship skills and agent profiles, and your own Claude Code session as the root (`mesh adopt`)](docs/guide.md#plugins).

## Install

> [!WARNING]
> Workers run with `--dangerously-skip-permissions`, so they can run any command on your machine without asking. What holds them: each works only in its own git worktree on a `mesh/<run>/<slug>` branch, read-only agents run under a deny list, and workers push only their own branch and open a PR, never merge or deploy. Use it where that is acceptable, or turn it off (`mesh set --key skip_permissions --value false`) and answer the prompts yourself.

You need Linux or WSL with systemd user services, [Go](https://go.dev), git, [`gh`](https://cli.github.com) logged in to GitHub, and [Claude Code](https://claude.com/claude-code) or the [Antigravity CLI](https://antigravity.google) (`agy`) or both.

```bash
git clone https://github.com/Luisotee/agent-mesh
agent-mesh/install.sh          # builds and starts the daemon, links mesh and the skills; --uninstall reverses it
```

Then, from Claude Code or agy, ask for something in another repo:

```
/delegate in ../shop-api, return restockedAt on GET /products/:id
```

A worker appears in that repo, sends a plan, and waits for your go. The skills need the daemon (`systemctl --user is-active agent-mesh`). Re-run `install.sh` after a `git pull` to upgrade; [`docs/install.md`](docs/install.md) says what it writes and how to take the skills as a Claude Code plugin.

To install without Go, take the archive for your machine from the [Releases](https://github.com/Luisotee/agent-mesh/releases) page with `SHA256SUMS` and `SHA256SUMS.minisig`, and run `scripts/install-release.sh <archive> --pubkey release/minisign.pub` (the key pinned in this repo; you need [minisign](https://jedisct1.github.io/minisign/)): it verifies the signature and this archive's checksum first, then installs the prebuilt tree ([`docs/releases.md`](docs/releases.md)). Releases are pre-releases for now.

**What is signed:** `SHA256SUMS` is signed with the maintainer's minisign key (`release/minisign.pub`) and lists every file of a release, the apps included, so `minisign -Vm SHA256SUMS -p release/minisign.pub` and `sha256sum -c --ignore-missing SHA256SUMS` vouch for any of them. The Android APK is also signed with the app's own release key. The Windows installer and zip are **not code-signed** (SmartScreen warns on the first run), and there is no macOS build yet (that needs an Apple certificate and notarization).

## What you can ask for

You don't have to type the commands: agents use these skills on their own when a request fits. Details and more examples are in the [user guide](docs/guide.md).

| You say | What happens |
|---|---|
| `/delegate add rate limiting to the webhook route in notifications-service` | A worker in that repo plans, gets approved, codes, tests and opens a PR. |
| `/delegate how does shop-api compute restockedAt, and is it ever null?` | A read-only agent in that repo answers, and still has what it read when you ask again. |
| `/delegate with agy: add tests for the date parser in shop-web` | Claude plans and reviews while a cheaper model on another subscription does the typing. |
| `/delegate work through TODO.md` | The root groups your backlog, shows a board, and runs workers in parallel, one PR per group. |
| `/delegate-review 88` | PR #88 is reviewed by the reviewers its size calls for, and you get one merged list of checked findings. |
| `/find-peers` | Finds open-source projects like yours and asks each what it learned (`/harvest-peers` files the findings). |
| `/server-audit` ("audit web-1") | Scans one of your servers like an attacker would, then proposes numbered fixes it only applies on your yes. |

## How it compares

| | agent-mesh | [Claude Code agent teams](https://code.claude.com/docs/en/agent-teams)\* | Headless runs (`claude -p`, MCP bridges) | Raw tmux scripts (`send-keys`) |
|---|---|---|---|---|
| Each worker runs inside the repo it changes | yes | in the lead's project | yes | yes |
| You can watch and type into workers | yes | yes | no | yes |
| Claude and Gemini in one run | yes | Claude only | depends on the bridge | depends |
| Plans reviewed before code | by the root, or by you | approved by the lead | no | no |
| A message is stored before the agent is woken | yes | yes | n/a | no |
| Reopen the worker that wrote a PR, in a later run | yes | no | no | no |

\* As of October 2026.

[`docs/design.md`](docs/design.md) explains each decision and the alternatives that lost, including what similar projects ran into.

## Before you try it

- **Linux or WSL only,** with GitHub and `gh`. The daemon has no macOS or native Windows build; the desktop app on Windows talks to a daemon in WSL.
- **Pre-release.** Releases are pre-releases for now ([Releases](https://github.com/Luisotee/agent-mesh/releases)); the Windows installer and zip are not code-signed (SmartScreen warns on the first run), and there is no macOS build.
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
