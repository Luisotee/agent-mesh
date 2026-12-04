# agent-mesh

**Your coding agent hands work to agents that live in your other repos, then reviews what they send back.**

[![License: PolyForm Noncommercial](https://img.shields.io/badge/license-PolyForm%20Noncommercial-blue.svg)](LICENSE)
![Go daemon](https://img.shields.io/badge/daemon-Go-00add8.svg)
![Desktop: Electron](https://img.shields.io/badge/desktop-Electron-47848f.svg)
![Android: Kotlin](https://img.shields.io/badge/android-Kotlin-7f52ff.svg)
![Linux or WSL](https://img.shields.io/badge/runs%20on-Linux%20%7C%20WSL-555.svg)
![Claude Code](https://img.shields.io/badge/Claude%20Code-supported-d97757.svg)
![Antigravity CLI](https://img.shields.io/badge/Antigravity%20CLI-supported-4285f4.svg)
![OpenCode](https://img.shields.io/badge/OpenCode-supported-111827.svg)

agent-mesh is a small Go daemon, a CLI and a few skills that let the Claude Code or [Antigravity](https://antigravity.google) session you already use start, brief and supervise other sessions, each one inside the repo it changes: with that repo's `CLAUDE.md`, hooks and skills loaded, in a git worktree, in a terminal you can open. Workers (Claude Code, Antigravity, OpenCode or Copilot) plan before they code, open a PR, and have it reviewed by another one. A desktop app and an Android app show the same runs and let you step in. It is not a framework or an agent harness. Requires GitHub and Linux or WSL.

## Why

You're building a feature in `shop-web` and find that `shop-api` doesn't return the field you need. Usually you either stop and brief a new session in `shop-api` from scratch, or let your current agent edit a repo whose rules it never loaded. With agent-mesh you stay where you are and type:

```
/delegate shop-api should return `restockedAt` on GET /products/:id; shop-web needs it for the "back in stock" badge
```

![The desktop app: a worker in shop-api has sent its plan, and the run's agents and the Approve button are on screen](docs/media/desktop-run.png)
<sub>The desktop app on a made-up run (a throwaway daemon with a fake agent, never real data): the worker's plan waits for your answer, with the run's agents below and in the agent tree. [A short animation of the same run](docs/media/desktop-run.webp).</sub>

1. **A root agent proposes the work** (which repo, task size, model) and waits for your go. A question or a review you asked for just runs.
2. **A worker starts inside `shop-api`,** in its own git worktree and its own terminal. It loads that repo's rules, skills and hooks.
3. **It researches and sends a plan.** The root reviews it (right files, right contract, real tests) and approves it or sends it back. Nothing is edited before approval.
4. **The same agent does the work,** in the same conversation, switched to its execution model, so no research is lost in a hand-off. It runs the repo's tests, lint and build, then opens a PR.
5. **A reviewer reads the PR:** one reviewer in one round, whatever the PR's size, and a relay of reviewers from different model families only on a risky one (money, data that matters, a deploy). A PR that touches secrets, permissions, network exposure or untrusted input in a repo you opted in also gets a security review. The worker that wrote the PR asks the round, checks each finding, fixes what holds up and reports what it declined ([`daemon/README.md`](daemon/README.md) has the rules).
6. **You get one report** with the PR link, what changed and the checks that passed. Meanwhile your session kept building the badge.

```
the root (a daemon agent, started by /delegate or the app)     keeps you in the loop
 └── shop-api-restocked-at   (claude)          research ─▶ plan ─▶ approved ─▶ code ─▶ test ─▶ PR
     │                                                   plans on a strong tier, executes on mid
     └── shop-api-review-88-agy  (agy, read-only)  asked by the worker: reviews the PR, reports findings
```

## Install

You need Linux or WSL with systemd user services, [Go](https://go.dev) (the installer builds the daemon), git, GitHub with [`gh`](https://cli.github.com) logged in, and [Claude Code](https://claude.com/claude-code) or the [Antigravity CLI](https://antigravity.google) (`agy`) or both.

> [!WARNING]
> Workers run with `--dangerously-skip-permissions`, so they can run any command on your machine without asking. What holds them: each works only in its own git worktree on a `mesh/<run>/<slug>` branch, read-only agents (askers, reviewers, and planners before approval) run under a deny list (no edits, no publishing), and workers are told to push only their own branch and open a PR, never to merge or deploy. Use it on repos and machines where that is acceptable, or turn the `skip_permissions` setting off (`mesh set --key skip_permissions --value false`) and answer the prompts in the agent's terminal yourself.

```bash
git clone https://github.com/Luisotee/agent-mesh
agent-mesh/install.sh          # builds and starts the daemon, links mesh and the skills; --uninstall reverses it
```

Then ask for something in another repo, from Claude Code or agy:

```
/delegate in ../shop-api, return restockedAt on GET /products/:id
```

`install.sh` builds `meshd`, `mesh-term` and `mesh` into `~/.local/lib/agent-mesh`, starts the daemon as a systemd user service (its state is in `~/.local/state/agent-mesh-daemon`), links `mesh` into `~/.local/bin`, and adds the skills and a short rules block to the global files of the CLIs it finds. Re-run it after a `git pull` to upgrade, or to refresh the `PATH` the daemon's units hold. If you had the earlier `bin/mesh` install it replaces its links, and leaves its run state alone. `~/.config/agent-mesh` and `~/.local/lib/agent-mesh/share` are the installer's: keep your own files (a relay token, a Tailscale key) in a folder of your own, such as `~/.config/agent-mesh-relay/`; an upgrade carries over anything it finds there that it didn't ship, and says so. Without the daemon running (`systemctl --user is-active agent-mesh`) the skills can't start a mesh.

Claude Code users can also take the skills from the plugin marketplace (`/plugin marketplace add Luisotee/agent-mesh`; the skills are then namespaced, `/agent-mesh:delegate`); `install.sh` is still needed for the daemon and CLI.

To install without Go, take the archive for your machine from the [Releases](https://github.com/Luisotee/agent-mesh/releases) page with `SHA256SUMS` and `SHA256SUMS.minisig`, and run `scripts/install-release.sh <archive> --pubkey release/minisign.pub` (the key pinned in this repo; you need [minisign](https://jedisct1.github.io/minisign/)): it verifies the signature and this archive's checksum first, then installs the prebuilt tree ([`docs/releases.md`](docs/releases.md)). Releases are pre-releases for now.

**What is signed:** `SHA256SUMS` is signed with the maintainer's minisign key (`release/minisign.pub`) and lists every file of a release, the apps included, so `minisign -Vm SHA256SUMS -p release/minisign.pub` and `sha256sum -c --ignore-missing SHA256SUMS` vouch for any of them. The Android APK is also signed with the app's own release key. The Windows installer and zip are **not code-signed** (SmartScreen warns on the first run), and there is no macOS build yet (that needs an Apple certificate and notarization).

### The apps

The **desktop app** (`desktop/`, Electron) and the **Android app** (`android/`) are clients of the same daemon: they list the runs and agents, show an agent's terminal, answer plans and questions, and change settings, on this machine or on another one you pair. On the host, `mesh pair --name "my phone"` prints the one-time link a device redeems; a self-hosted relay (`docs/relay.md`) reaches a host that has no open port.

- **The run as a pipeline:** the side panel shows each worker's road to a merged PR (Plan, Build, Review, Checks, Merged) and what it does now, with the run's mode and what it used of each subscription.
- **The live dock:** a card per working agent, tinted by its stage, the most urgent first; what waits on you (a plan, a question, a permission) carries a "Needs you" pill.
- **Knowledge:** Settings › Knowledge lists your hosts, notes and secrets (a secret's value is typed into a password field and never shown again).
- **Chat or CLI:** every agent has both, on the same process, and a project shell next to them.

![The desktop app's chat view: a worker's conversation, with the live dock and the run's pipeline beside it](docs/media/desktop-chat.png)

![Settings, Knowledge: the hosts, notes and secrets agents are told about, on made-up entries](docs/media/desktop-knowledge.png)

The Android app shows the same run: what waits on you, the plan to approve, the chat and the drawer with the quota footer.

<p align="center">
<img src="docs/media/android-live.png" width="230" alt="Android: the live runs, with a plan waiting on you">
<img src="docs/media/android-plan.png" width="230" alt="Android: a worker's plan with the Approve button">
<img src="docs/media/android-chat.png" width="230" alt="Android: a worker's chat, with the model picker and the mic at the composer">
<img src="docs/media/android-drawer.png" width="230" alt="Android: the drawer, with the projects, the agents and the quota bars of Claude and agy">
</p>

<sub>Taken on a phone against a throwaway daemon with a made-up run (`pnpm shots`, `android/README.md` "Pictures for the README"); framed versions for sharing are in [`docs/media/promo/`](docs/media/promo/).</sub>

Each release carries both apps: a deb, an AppImage, a Windows installer and zip (not code-signed, so SmartScreen warns on the first run), and an Android APK signed with the app's release key (install it from the release; it is not on Google Play). An installed AppImage or Windows installer updates itself from the newest published release that is not a pre-release. To build them yourself, see `desktop/README.md` and `android/README.md`; [`docs/releases.md`](docs/releases.md) has the runbook.

## Ways to use it

You don't have to type the commands: agents use these skills on their own when a request fits ("have the shop-api agent add `restockedAt`", "get Gemini's opinion on this PR").

### Change or ask about another repo, without leaving yours

| You say | What happens |
|---|---|
| `/delegate add rate limiting to the webhook route in notifications-service` | A worker in that repo plans, gets approved, codes, tests and opens a PR. |
| `/delegate how does shop-api compute restockedAt, and is it ever null?` | A read-only agent in that repo answers. Ask it again later and it still has what it read. |
| `/delegate send the review on shop-api#88 to the agent that made that PR` | That worker's conversation is reopened, with its research, and it updates the same PR. |

### Let Claude direct cheaper models on your other subscriptions

A root can hand the work to agy, so the planning and reviewing happen on Claude while the typing happens on Gemini, billed to your Google subscription:

```
/delegate with agy: add tests for the date parser in shop-web and admin-web
```

The root picks each worker's CLI, model and effort by the task: a tier (`light`, `mid`, `strong`) says how strong (or a named profile, a tier plus its own chain, efforts, MCP servers and a when-to-use note: `mesh profiles`), and the pools differ in size (Claude is big, agy's plan small and kept for a second family or for relieving Claude; OpenCode's `mid` and `strong` tiers start on DeepSeek V4.1 Flash when the host has OpenCode Go, then fall back to the free models). Go is optional: without it, the OpenCode chains start at the free models. An agy worker's `strong` tier plans on the strongest model that still has quota. The tiers are settings (`mesh settings --prefix tiers`): yours to change. The daemon reads Claude's and agy's quotas and OpenCode Go's meter, records an OpenCode limit the CLI reports, moves a worker that hits one to the next model, and by default starts nothing new on a vendor once its quota is 90% used. On OpenCode Go it runs DeepSeek V4.1 Flash or any Go model as cheap or cheaper (`opencode.go_models`): the dearer ones share one allowance and spend it far faster, so the daemon refuses them. A Claude worker's tier chain may also name a Go model: the daemon launches Claude Code against Go with the model's context window, prices the turns at Go's prices, and holds a Go model that fails a one-turn canary after a Claude Code update.

### Work through a backlog

Keep a running `TODO.md`, add to it as things come up, and when a batch has piled up hand over the whole list:

```
/delegate work through TODO.md
```

The root sorts it into a few themed groups, shows you a board (which worker takes what, in which repo, on which model) and waits for your one go. Then as many workers run in parallel as the host carries (`caps.working`, sized from its cores), one PR per group, each PR reviewed, and the findings go back to the worker that wrote it. You come back to a table of PRs with a suggested merge order. The root writes no code itself, so its context stays small however long the list is.

### Reviews from several vendors

```
/delegate-review 88           # PR #88 by the reviewers its size calls for
/delegate-review all 88       # by every installed CLI
```

Each reviewer works inside the repo at the PR's head and changes nothing. You get one merged list of findings, each checked against the code, with who found it. In a repo you opted in (`review.security.repos`), a PR that could let someone read, change or run something they shouldn't also gets a separate security review.

### Learn from projects like yours

`/find-peers` searches GitHub and the web for open-source projects that share your repo's core mechanisms, ranks them by overlap rather than stars, and on your yes clones and registers each one as a peer. `/harvest-peers` then asks them all at once (a fresh read-only asker each, on free models first) for ideas and bugs you may have, checks every finding in your code, and files the survivors in your tracker on your yes.

### Skills that work on their own

- **`/check-plan`** checks a plan you or your agent wrote against the code: verifies its claims, finds the strongest objection, gives a verdict and fixes the plan. Every mesh worker runs it before sending a plan.
- **`/make-concise`** rewrites a repo's `CLAUDE.md` / `AGENTS.md` in concise plain English without dropping a rule, with a validator that fails on anything lost.
- **`/server-audit`**: you say "audit <host>" and the agent does the rest. It scans the server from outside as an attacker would (nmap, ssh-audit, testssl.sh, nuclei), checks the cloud firewall, reads it from inside without installing anything (Lynis, Trivy, docker-bench-security), compares what runs with the `projects` your knowledge store lists for the host, has a model of another family review the findings, and gives you a ranked report with numbered fixes. It changes nothing without your yes per item (`approved: C1, C3`), and re-runs the tool that found a finding after each fix. It stores its own `audit-<host>` note (the history of finding IDs), and a schedule on the `deployed` event (`mesh deployed`) can start an audit after each deploy.

## Why agent-mesh

- **Agents work inside the repo, not from outside it.** Each worker follows the target repo's own instructions, hooks and skills.
- **You can watch and step in.** Every agent runs in a terminal the daemon hosts; the apps attach to it, and what you type there overrides the agent that started it.
- **Plan first, then the same agent executes.** Large tasks plan on the tier the root picks and get reviewed before any code changes; approval reopens the *same conversation* on the execution tier the root names. Small tasks skip the plan. A later "think about it" (research, options, a rewrite, an optimisation) sends a worker back into planning in the same conversation (`mesh send --type task --plan --tier <tier>`, or "Plan first" in the desktop's message dialog), on the tier the root names, with an optional higher effort; Claude workers plan in Claude Code's own plan mode.
- **Claude, Gemini, Copilot and OpenCode as reviewers and workers in one run** (each as far as its adapter goes), with a PR reviewed by several vendors at once.
- **Supervised, not fire-and-forget.** Every message is stored before a doorbell wakes the recipient, so a missed doorbell loses nothing. The daemon flags an agent that went silent, exited, sits at a dialog or hit a quota.

## What it costs

Every worker and reviewer is a full Claude Code or agy session drawing on your own subscription, so a task with its reviewer is two or more sessions. agent-mesh keeps that down:

- **Effort by size:** a translation or a one-line fix goes straight to a PR with no plan, on a light model; every PR is reviewed by its author first, then by one outside reviewer, whatever its size, in one round.
- **Lean sessions:** Claude agents start without the tools, skills, plugins and MCP servers a mesh agent rarely needs (about 39k tokens that every call would re-read), with session flags only, never your settings; an agent that needs one adds it back with `mesh tools add`, and the root passes a worker the servers its task needs (`--mcp playwright`, or a claude.ai connector such as Gmail by name). A lean agent's first prompt lists the MCP servers and connectors it runs without, so a task about your email starts with the agent knowing a Gmail connector exists and adding it itself. `claude-api` and `update-config` stay hidden (`claude.skills_hidden`) and an agent that needs one adds it the same way.
- **Idle workers are closed** 5 minutes after they report, and reopened in the same conversation when you need them again, compacted first if they grew large (sooner once their prompt cache has gone cold); a big planner is compacted at approval, and a big worker before a follow-up.
- **One machine's memory:** each worker gets a share of the cores (`worker_cpus`), so the test suites it runs start fewer workers; reviewers work from the change the task hands them, with a read budget, not a CI-and-tests sweep; and no agent starts while memory runs short or the machine thrashes.
- **A quota reserve:** it plans on the best model with quota left, the root moves an agy worker that hits a quota to the next model (a Claude worker is continued at the reset), and by default nothing new starts on a quota window once it is 90% used. The five-hour and weekly windows have a reserve each (`quota_stop`, `quota_stop_weekly`), and an optional reviews-only line per CLI (`quota_reviews_only.claude`, `.agy`, off by default) keeps a nearly spent CLI for PR reviews.
- **`mesh cost`** shows the tokens each agent of a run used, by phase, model and effort, for Claude, agy and OpenCode (cache reads apart), with Claude's API-equivalent dollars beside them; its review rows are per model and effort too.
- **`mesh usage`** shows each plan's windows with their pace (a warning when use runs ahead of the clock) and, once the daemon has measured them from its own readings, what is left of each in one unit ("≈ 3% of a Claude week").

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

## Make it yours

One **mode** (`budget`, `balanced`, `quality`: `mesh mode`, per run, per repo or as the host default) steers the default picks of askers, review tiers and reviewer slots toward saving or toward quality. Every default (what each tier runs per CLI, reviewers per PR size, review rounds, the quota reserve, the lean-session lists) is a setting in the daemon's table: `mesh settings` prints each value and where it came from, `mesh set --key <key> --value <value>` changes it, and the apps' settings screen is generated from the same table.

**Defaults and you.** What ships is generic: nothing in the repo names a person, a server or a favourite model. You personalise in three places, each outside the repo: the host's **settings** (the models and tiers that plan, review and execute, the reserve, the mode; `mesh set`), your **guidance** (how you like to work, in your words, and private notes per repo or super project: `mesh guidance set`, kept with the knowledge store and put into every session's context by the daemon; your preferences reach every agent, a project's notes only agents on paid models), and, for your servers and notes, the **knowledge store** (`mesh knowledge`: hosts, services and notes the daemon keeps on one *home host* you choose, `knowledge.home`; other hosts of yours use it over the host link once you mark that link as yours, `mesh host own`, and a host you merely link gets nothing). Your **secrets** (ssh keys, tokens, key files) go in the same store, sealed on the home: agents use them (`mesh secret run`, `mesh ssh`) and never read them, and no call returns a value; what that stops, and what it does not, is in `daemon/README.md`. Every session gets your guidance at its start (Claude, OpenCode and agy, mesh agents and your own sessions alike), so the knowledge isn't locked in one agent's memory; Claude, agy and paid OpenCode models are also pointed at the store, free or unknown-cost models never are, and an agent that was told is not moved onto a free model. Settings belong to one host: a paired phone or desktop sees that host's, another host has its own. The setup agent (the app's first run) finds your existing files, memories and plans itself, asks only what it can't find, and turns things on when you say yes in its chat.

## Bug reports

When an agent of yours hits a bug in agent-mesh itself (the daemon, `mesh`, the protocol, a skill, an app, the installer; never your own repo), it can report it on its own, and **this is on by default**. It first searches agent-mesh's public issues (`mesh bug search`), then adds a comment to the one that matches or files a new issue (`mesh bug report`), and carries on with its task.

- **Under your own GitHub login.** The daemon posts through your `gh` login, on `Luisotee/agent-mesh`. With no `gh` or no login, nothing is sent and nothing is queued.
- **What goes in:** a fixed template: the part, the command, the error, what happened against what was expected, the agent-mesh version and commit, your OS and architecture, and the agent's CLI and role. The daemon redacts it first: likely secrets, your home, user name, host name, repo and agent names, addresses, emails and every URL but agent-mesh's own. The scan is a heuristic, not a promise; agents are told to describe agent-mesh's behaviour, never your task, code or conversation. `mesh bug report --dry-run` shows the exact text without posting it.
- **Limits per host:** 15 new issues and 40 comments a day, and one post per bug a week. You are told in the run each time something is posted (with the link), and the first time how to turn it off.
- **Turn it off:** `mesh set --key bugs.report --value false` (or the host's settings screen), or set `DO_NOT_TRACK=1` in meshd's environment. Off means no call to GitHub at all, search included.

## Docs

- [`daemon/README.md`](daemon/README.md): the daemon's reference: layout, installing, behaviour, settings, the protocol.
- [`docs/releases.md`](docs/releases.md): building, signing and verifying a release, and installing from an archive.
- [`CONTRIBUTING.md`](CONTRIBUTING.md): the toolchain, the checks, where a change goes.
- [`docs/apps.md`](docs/apps.md): the plan and decisions for the daemon and the apps.
- [`docs/design.md`](docs/design.md): why the mesh works this way (it records the `bin/mesh` era, whose decisions still hold where `docs/apps.md` doesn't say otherwise).
- [Protocol](daemon/share/protocol/PROTOCOL.md): the rules every agent in a mesh follows. The root's and workers' procedure is [`ORCHESTRATE.md`](daemon/share/protocol/ORCHESTRATE.md).

## Development

```bash
scripts/check.sh              # lint, format, generated code current and compile of each part the branch touches (about a minute); no test suite
uvx pytest -q tests           # the old Python suite (deprecated, by hand only; no check runs it): install.sh, the plugin, the rules files, the release scripts
scripts/release.sh --version v0.0.0-test --no-sign --allow-dirty --out dist   # a local test build; see docs/releases.md
```

## License

[PolyForm Noncommercial 1.0.0](LICENSE): free for personal use, hobby projects and research, and for charitable organizations, educational institutions, public research, safety, health or environmental organizations and government institutions. Any commercial use, including use inside a company and selling or reselling it, needs a commercial license: contact [@Luisotee](https://github.com/Luisotee). This is a summary: the LICENSE text governs. Commits up to f73ee32 (2026-11-25) remain under the MIT License.
