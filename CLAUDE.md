# CLAUDE.md / AGENTS.md

Guidance for Claude Code and Antigravity (agy) agents working in this repository.

agent-mesh lets an agent working in repo A hand repo B's part of a change to an agent running *inside* B (with B's `CLAUDE.md`/`AGENTS.md`, skills and hooks loaded), in a terminal the user can open, with two-way messaging, from the desktop and Android apps or the CLI. A Go daemon (`meshd`) owns the runs, agents, messages and terminals; agents and users act on it through one API (`mesh`, the generated CLI). `README.md` is the user-facing pitch. `docs/apps.md` is the plan and decision record for the daemon and apps; `docs/design.md` records the `bin/mesh` era that came before (its Python script and herdr are gone) and why each decision was made: read its section before changing behaviour it describes, and where `docs/apps.md` disagrees, the apps doc wins.

## Task tracking

Open work is tracked in `TODO.md` as short summaries: the agent doing a task works out the details. Check it before starting something possibly tracked, and keep it current in the same change: remove (or tick) a task when the work lands, reword it when scope changes, and add a line for any follow-up you find but don't do.

## Peer projects

If `mesh peers` lists them, the `orchestrators` group is this repo's peers: agent orchestration tools like agent-mesh, cloned under `~/research/orchestrators`. They are registered projects (`mesh peers` shows each one's `about`); each ask starts a fresh read-only asker on the free models first, and `--continue` goes back to a peer's last conversation (only when the earlier answer's context is what the question needs). Ask them before designing a mechanism they may have solved, and for any `Research:` task in `TODO.md`: all at once with `mesh ask --peers orchestrators --body @q.md` (one `reports/peers-<stamp>.md`), or one with `mesh ask --peers <name> --body "…"`.

- `agents-can-communicate`: cross-vendor messages between sessions the user opened, no lead agent. Claude's inbox socket, agy native delivery.
- `aionui`: Electron desktop for 20+ agent CLIs (agent code in a separate Rust repo), remote control by web UI and chat bots, a dormant Expo app. Many-CLI support, permissions.
- `ccswarm`: headless one-shot agents driven by a YAML flow state machine, persona quorum votes as gates. Flow/stage design, quorum review, loop caps.
- `cyclops`: a daemon watching agents in tmux, fused state signals, durable mailboxes with one doorbell per message. Delivery into a human's draft.
- `emdash`: Electron desktop running CLIs in parallel worktrees, a workspace server with typed RPC. The app/daemon split.
- `firstmate`: a bash supervisor over herdr panes (watcher, turn-end hooks, leases, caps). Its failure modes: hung agents, stale herdr registrations, trust dialogs.
- `gastown`: patrol agents that respawn workers, a merge queue, convoys. Stop-hook guards, nudge queues, auto-restart, mostly as lessons in what broke.
- `happy`: native Kotlin Android and Swift iOS apps (moved off React Native, reason undocumented), relay and pairing history, hooks. Mobile and the RN lesson.
- `mcp-agent-mail`: an MCP server with mailboxes, identities and file leases. Inbox hooks, leases, two-store drift.
- `omnara`: a Go daemon for self-hosted managed agents (sandboxes, permissions, cron), plus its deleted CLI-wrapper history. Go supervision, stream resume, API evolution.
- `orca` (fmfsaisai/orca): tmux plus raw typing, roles from env vars. Guarding a user's draft, spawning panes on demand.
- `orca-ide` (stablyai/orca): an Electron agent IDE with mobile and remote servers; experimental runs, tasks and dispatches with a mailbox, coordinator wake, gates and permission escalation.
- `paradev` (ex-Superset): Electron desktop, React Native mobile, a hosted relay with per-stream dial-back, a separate PTY daemon. Terminal streaming and replay, PTY daemon lifecycle.
- `paseo`: a daemon per host with desktop, mobile, web and CLI clients; agents orchestrate over MCP or its CLI (`update_agent`, finish notifications); daemon plugins with lifecycle hooks. Dropped as a replacement (design, "Alternatives considered"); ask it about app, daemon and remote-host design.
- `repowire`: a Go daemon meshing live sessions: asks with acks and reminders, Claude's inbox socket, identity across reconnects.
- `rove`: a daemon and PTY host owning every engine, flat dispatch with lineage. Delivery, matching reports to tasks.
- `tmux-orchestrator`: an archived orchestrator → manager → engineer tree over `send-keys`. Mostly a contrast.
- `vibe-kanban` (sunsetting): Rust server, Tauri desktop, headless agents, kanban tasks across CLIs, SSH over the paired link. Event-stream resume, per-turn git state.

## Commands

```bash
daemon/scripts/quick.sh                          # the daemon's quick check: gofmt, vet, test (cached, no -race) of the packages this branch changed and their dependents; about a minute
android/scripts/quick.sh                         # the Android quick check: compile and the unit tests the branch's changes call for; `android/scripts/check.sh` scopes its gate the same way (`scope.py`), `--full` widens
desktop/scripts/quick.sh                         # the desktop's quick check: typecheck and the unit tests of what the branch changed; `desktop/scripts/check.sh` scopes its gate the same way (`scope.mjs`), `--full` widens
daemon/scripts/check.sh                          # the daemon's gate: buf lint and breaking, generated code current, gofmt, vet, test -race, pytest
uvx pytest -q tests                              # the Python suite (install.sh, the plugin, rules files, the make-concise validator, the guard hook)
uvx pytest -q tests -k install                   # tests matching a name
./install.sh            # build and install the daemon, link mesh, the protocol and the skills (--uninstall reverses it); safe to re-run
```

**The bar (the user's, 2026-12-01):** a worker's quick check takes at most about a minute (scoped to the changed packages and their dependents, Go's test cache on, no `-race`: `daemon/scripts/quick.sh`); the full gate (`check.sh`, `-race`) at most 5 minutes wall-clock with about four gates running at once on this host, once per PR head before the merge; queue waits count, so make a gate cheaper rather than add slots. A gate or quick check over its bar is a bug to fix by optimising or narrowing the tests, not a wait to accept: say so in `TODO.md` when a part misses it (the daemon meets it; desktop and Android meet it by scoping their tests to what the PR touches, each part's `CLAUDE.md`).

The repo runs no hosted CI: run the part's check script before you report a change (`daemon/scripts/check.sh`, `desktop/scripts/check.sh`, `android/scripts/check.sh`), **once per PR, on its final head after the reviews are settled** (`gates.when` `once`, the default, `AGENT_MESH_GATES_WHEN`; while building run only `daemon/scripts/quick.sh` and the tests of what you changed), and only for what the PR can break: the scripts read `scripts/gate-scope.sh` (`GATES_SCOPE=relevant`, the default, from the `gates.scope` setting) and skip a part the diff against the merge-base cannot break (exit 0, "not needed", no pass recorded; `scripts/` or `proto/` mean all three parts), and the daemon gate runs `-race` only on the changed Go packages and their importers (all of it for `go.mod`, `go.sum`, `gen/`) and pytest only when a non-Go path changed. `GATES_SCOPE=full` or `--full` widens to everything; a worker never narrows. After main moves, `scripts/gate-record.sh check <part>` says `reuse`, `run` or `not needed`. A failed gate is fixed and only that part re-run. **The three share a host-wide queue** (`scripts/gate-slot.sh`, taken after the cheap steps and held until the script ends, however it ends: a `flock` the kernel releases): with every worker and the root running gates at once, the host reached load 25 and memory pressure that failed vitest and gradle and made the daemon refuse agents. The queue limits memory, not the number of gates, because the suites wait more than they compute: a gate starts at once when the host has room for its need (daemon 4 GB, desktop and Android 3.8 GB, the measured peak of its process tree; `GATE_NEED_MB_<PART>`) beyond what the running gates still have to grow by, `/proc/pressure/memory` `full avg10` is under `GATE_PSI_MAX` (5) and swap traffic is under `GATE_SWAP_MAX` (40 MB/s: this host swapped 30 to 80 MB/s at a memory pressure under 3% and lost gates to it), `/tmp` (a tmpfs here, so RAM: go-build dirs filled it to 99% and an install failed) has `GATE_TMP_MIN_MB` (1500) free, at most `GATE_SLOTS_MAX` (6) at a time, oldest waiter first; the first gate never waits. A waiting gate declares the wait to its worker's parent by itself (`mesh send parent --type wait --until 60m`), and prints who runs. `scripts/gate-slot.sh status` shows the running and waiting gates and the numbers; `GATE_SLOTS_MAX=0` turns the queue off, `GATE_WAIT_MAX=<s>` makes a wait give up with exit 75. Run a gate in the background (`run_in_background`) so its wait doesn't hit the tool's timeout. Claude Code stops a background command with SIGTERM when the host is low on memory: the daemon launches Claude agents with that off (`claude.bg_shell_reaper`, default false), so an admitted gate is not reaped, and a gate stopped anyway records a failure, never a pass (`gate_record_complete`). A direct `go test`, `pnpm test` or `./gradlew` is outside the queue: use the check script for a full run. The installed `mesh`, meshd, the protocol and the skills are **copies** under `~/.local/lib/agent-mesh` (links point into it): a branch switch in this checkout changes no agent until `./install.sh` is re-run.

## Layout

- `daemon/`: the Go daemon, terminal host, CLI and relay. `daemon/share/` is what daemon agents read: `protocol/` (`ORCHESTRATE.md` the root's procedure, `PROTOCOL.md` the messaging rules every agent follows, `ROOT_CARD.md`, `SETUP.md` the first-run setup agent's instructions, `PLAN_TEMPLATE.md`) and `skills/` (the `/delegate`, `/delegate-review`, `/find-peers`, `/harvest-peers`, `/self-review`, `/check-plan` and `/server-audit` entry points; `/make-concise` is the bundled plugin under `share/plugins/make-concise/`). The folder is also the daemon's built-in declarative plugin (`plugin.json`) and a Claude Code plugin named `agent-mesh`: meshd loads it and every installed/bundled plugin per launch (`--plugin-dir`), and `.claude-plugin/marketplace.json` offers the two plugins (`./daemon/share` and `./daemon/share/plugins/make-concise`, no `version`: users track commits). `tests/test_plugin.py` checks the plugins ship exactly `SKILLS` of `install.sh`; `mesh plugin install|list|remove` is the API (`daemon/README.md`, "Plugins").
- `scripts/gate-slot.sh`: the host-wide gate queue the three check scripts source (tested in `tests/test_gate_slot.py`). `scripts/gate-record.sh`: the done marker and the per-commit record they leave (a pass only from a script that reached `gate_record_complete`, its last step: a gate stopped by SIGTERM or SIGHUP records a failure), and `check <part>`, the rule for reusing a gate's result (tested in `tests/test_gate_record.py`; `daemon/share/protocol/ORCHESTRATE.md`, "Gates"). `scripts/release.sh` builds, checksums and signs the local release archives (no hosted CI); `scripts/install-release.sh` verifies and installs one without Go (`docs/releases.md`, `CONTRIBUTING.md`).
- `proto/`: the API as protobuf, the source of the three generated clients.
- `desktop/`: the Electron app. `android/`: the Kotlin app. `shared/themes/`: the theme JSON files both apps read (no copy, no generator).
- `install.sh`: the daemon install: builds into `~/.local/lib/agent-mesh` (or stages a release archive's prebuilt tree, with no Go), installs and starts the systemd user units, links `mesh`, `~/.config/agent-mesh` (the protocol) and the skills from their plugin folders, writes the block of `rules/global-snippet.md` between markers into `~/.claude/CLAUDE.md` and `~/.gemini/AGENTS.md`, and cleans up an install of the old `bin/mesh`. It skips a `~/.claude/skills` link when that skill's own Claude plugin is installed, or all of them with `--plugin`. `tests/test_install.py` runs it in a temp HOME with `go`, `systemctl` and `herdr` stubbed.
- `daemon/share/plugins/make-concise/skills/make-concise`: rewrites a repo's rules files concisely without dropping a rule, run by that repo's own agent; `validate.py` (stdlib, tested in `tests/test_make_concise.py`) fails on a lost fence, marked block, code span, URL, path or `@` import, or a file over 24,000 bytes. It is the bundled plugin the share ships beside the core `agent-mesh` plugin.
- `.claude/settings.json`: a `PreToolUse` tripwire (`.claude/hooks/guard_generated.py`, tested in `tests/test_project_claude.py`) that stops every Claude agent here from editing generated code with its editing tools; a shell write passes it, and the check scripts are the backstop.
- Each part has a rules file (commands, layout, conventions); read it before working there:
  - `daemon/CLAUDE.md`: the Go daemon and relay.
  - `proto/CLAUDE.md`: the API, and the clients a schema change regenerates.
  - `desktop/CLAUDE.md`: the Electron app.
  - `android/CLAUDE.md`: the Kotlin app.

## Conventions the design depends on

- The mesh is process-agnostic: protocol files never name a tracker, branch convention or repo-specific process; workers follow their repo's own rules.
- Skills name model **families** (`argon`, `hydrogen`, `flash`, `opus`, `sonnet`), resolved to the newest id from `agy models`; don't hard-code model ids.
- Topology: a root supervises one worker per repo, its own included, each in a git worktree on branch `mesh/<run>/<slug>`. Workers never spawn agents, except read-only askers and reviewers (`mesh spawn --role asker|reviewer`).
- Re-run `./install.sh` once a change that needs it is merged and pulled: a change to `rules/global-snippet.md` (it is copied into `~/.claude/CLAUDE.md` and `~/.gemini/AGENTS.md`, not linked), to `daemon/` or `daemon/share/` (they are installed copies), a skill added, removed or renamed (update `SKILLS` / `RETIRED_SKILLS` in `install.sh` and the plugin's description in `.claude-plugin/marketplace.json`), or `install.sh` itself.
- Keep README, `daemon/README.md`, `ORCHESTRATE.md`, the skill descriptions and `docs/apps.md` in sync when defaults (models, efforts, exit codes) change.
- Keep each rules file (this one and the four parts') at most 24,000 bytes, because agy truncates a rule file past that, each with an `AGENTS.md` symlink to it beside it (`tests/test_docs.py` checks both). Put detail in the part's README or `docs/` and a gist here.
- A change that alters a part's commands, layout or conventions updates that part's rules file (this one for the repo) in the same PR.
- A change to the API regenerates all three clients in the same PR (`proto/CLAUDE.md`).

## Tests

The Go suites run the fakes (`daemon/internal/testutil/fakeclaude`, `fakeagy`) in an isolated HOME, never a real CLI or the live state dirs (`daemon/CLAUDE.md`). The Python suite in `tests/` uses temp HOMEs and stubs for `go`, `systemctl` and `herdr`; nothing in it reaches the machine's own install.
