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
scripts/check.sh                                 # the checks of this branch: each touched part's check.sh, in about a minute in total (`--all` every part)
daemon/scripts/check.sh                          # the daemon's check: buf lint and breaking, generated code current, migration numbers unique and gapless, gofmt, go build (linux and windows), go vet (no test files)
desktop/scripts/check.sh                         # the desktop's check: locked install, generated code current, typecheck (no test files), build
android/scripts/check.sh                         # the Android check: generated code current, compileDebugKotlin
uvx pytest -q tests                              # the Python suite (DEPRECATED, by hand: install.sh, the plugin, rules files, the make-concise validator, the guard hook)
./install.sh            # build and install the daemon, link mesh, the protocol and the skills (--uninstall reverses it); safe to re-run
```

**The bar (the user, 2026-12-02):** checks are lint, format, generated code current and compile of the product code, nothing else: no test suite is run by a check, and no new complicated test is written to be run by one. A PR's checks take at most about a minute in total, and a part the PR doesn't touch is skipped (`scripts/gate-scope.sh`: decided by the changed paths, never by the worker; `GATES_SCOPE=full` or `--all` widens). A check over its minute is a bug to fix by dropping or narrowing a step, not a wait to accept. Test files are not compiled by a check (`go vet -tests=false`, `desktop/tsconfig.check.json`, `compileDebugKotlin` only): the old tests are left as they are, not kept compiling.

The repo runs no hosted CI: run `scripts/check.sh` (or the touched part's `check.sh`) before you report a change. Each check leaves a done marker and a per-commit record (`scripts/gate-record.sh`); a check that did not reach its last step records a failure, never a pass. The installed `mesh`, meshd, the protocol and the skills are **copies** under `~/.local/lib/agent-mesh` (links point into it): a branch switch in this checkout changes no agent until `./install.sh` is re-run.

## Layout

- `daemon/`: the Go daemon, terminal host, CLI and relay. `daemon/share/` is what daemon agents read: `protocol/` (`ORCHESTRATE.md` the root's procedure, `PROTOCOL.md` the messaging rules every agent follows, `ROOT_CARD.md`, `SETUP.md` the first-run setup agent's instructions, `PLAN_TEMPLATE.md`) and `skills/` (the `/self-review`, `/check-plan` and `/server-audit` entry points; `/delegate`, `/delegate-review`, `/find-peers` and `/harvest-peers` are the root-only bundled plugin `agent-mesh-root` under `share/plugins/` (`root_only` in its `plugin.json`: meshd loads it for a root's launch alone, so a lean worker lists none of them); `/make-concise` is the bundled plugin under `share/plugins/make-concise/`), `opencode/` (the OpenCode 1 plugins: the mesh's, the guards and `guidance-plugin.js`; `opencode/v2/` their OpenCode 2 counterparts, one folder each, `daemon/README.md` "OpenCode 2") and `hooks/hooks.json` (the Claude plugin's SessionStart hook that puts the user's guidance into the user's own sessions). The folder is also the daemon's built-in declarative plugin (`plugin.json`) and a Claude Code plugin named `agent-mesh`: meshd loads it and every installed/bundled plugin per launch (`--plugin-dir`), and `.claude-plugin/marketplace.json` offers the three plugins (`./daemon/share`, `./daemon/share/plugins/agent-mesh-root` and `./daemon/share/plugins/make-concise`, no `version`: users track commits). `tests/test_plugin.py` checks the plugins ship exactly `SKILLS` of `install.sh`; `mesh plugin install|list|remove` is the API (`daemon/README.md`, "Plugins").
- `scripts/check.sh`: runs the checks of the parts a branch touches. `scripts/gate-scope.sh`: which parts those are, from the changed paths (tested in `tests/test_gate_scope.py`). `scripts/gate-record.sh`: the done marker and the per-commit record they leave (a pass only from a script that reached `gate_record_complete`, its last step: a gate stopped by SIGTERM or SIGHUP records a failure), and `check <part>`, the rule for reusing a result (tested in `tests/test_gate_record.py`; `daemon/share/protocol/ORCHESTRATE.md`, "Gates"). `scripts/promo.py` frames the README's pictures (`docs/media`) as promo images in `docs/media/promo/` and draws `docs/media/social-preview.png` (the user uploads it in the repo Settings); `scripts/clips.py` turns frame bursts (`pnpm shots`, plus `scripts/termclip.py` and a phone recording in a held session, `android/README.md`) into the small animated WebP clips `hero`, `cli`, `android` (1.5 MB each at most). `scripts/release.sh` builds, checksums and signs the local release archives (linux and darwin, amd64 and arm64), and with `--apps` the desktop (deb, AppImage, Windows, and the two ad-hoc-signed macOS zips of `desktop/scripts/build-mac.sh`) and signed Android builds (no hosted CI; the keys live off the repo, `docs/releases.md`); `scripts/install-release.sh` verifies and installs one without Go (`docs/releases.md`, `CONTRIBUTING.md`).
- `README.md` is the front page for a stranger and sells the product (the user, 2026-12-04): the hero clip and a few large crops of the app (one per row, full width, `docs/media/feature-*.jpg`), then the features with a link each, the check-mark comparison with the peers, then install, the supported CLIs (Claude Code, Antigravity and OpenCode on equal terms: no CLI is the default in the copy), limits and license, about 15 KB at most. Reference text lives in `docs/` (`docs/README.md` indexes it: `guide.md`, `install.md`, `configuration.md`, `compare.md` the peers); a change that adds long reference text to the README moves it there instead. `SECURITY.md` and `.github/` (issue and PR templates) are the repo's other front-door files.
- `proto/`: the API as protobuf, the source of the three generated clients.
- `desktop/`: the Electron app. `android/`: the Kotlin app. `shared/themes/`: the theme JSON files both apps read (no copy, no generator).
- `install.sh`: the daemon install: builds into `~/.local/lib/agent-mesh` (or stages a release archive's prebuilt tree, with no Go), installs and starts the systemd user units (macOS: the launchd LaunchAgents of `daemon/packaging/launchd`), links `mesh`, `~/.config/agent-mesh` (the protocol) and the skills from their plugin folders, writes the block of `rules/global-snippet.md` between markers into `~/.claude/CLAUDE.md` and `~/.gemini/AGENTS.md`, the user's guidance hook into `~/.claude/settings.json` (unless the `agent-mesh` plugin, which carries it, is installed) and the OpenCode guidance plugin into `~/.config/opencode/plugins/`, and cleans up an install of the old `bin/mesh`. It skips a `~/.claude/skills` link when that skill's own Claude plugin is installed, or all of them with `--plugin`. `tests/test_install.py` runs it in a temp HOME with `go`, `systemctl` and `herdr` stubbed.
- `daemon/share/plugins/make-concise/skills/make-concise`: rewrites a repo's rules files concisely without dropping a rule, run by that repo's own agent; `validate.py` (stdlib, tested in `tests/test_make_concise.py`) fails on a lost fence, marked block, code span, URL, path or `@` import, or a file over 24,000 bytes. It is the bundled plugin the share ships beside the core `agent-mesh` plugin.
- `.claude/settings.json`: a `PreToolUse` tripwire (`.claude/hooks/guard_generated.py`, tested in `tests/test_project_claude.py`) that stops every Claude agent here from editing generated code with its editing tools; a shell write passes it, and the check scripts are the backstop.
- Each part has a rules file (commands, layout, conventions); read it before working there:
  - `daemon/CLAUDE.md`: the Go daemon and relay.
  - `proto/CLAUDE.md`: the API, and the clients a schema change regenerates.
  - `desktop/CLAUDE.md`: the Electron app.
  - `android/CLAUDE.md`: the Kotlin app.

## Conventions the design depends on

- The mesh is process-agnostic: protocol files never name a tracker, branch convention or repo-specific process; workers follow their repo's own rules.
- **Never lock a user out** of agent-mesh or of their own work because of what they do or do not have installed or paid for (the user, 2026-12-03): no hard block on a CLI, plan, model or login that other users may not have. A gate holds only when the thing exists and is at a limit (a wait that ends), and never blocks a host that lacks it: a chain or slot entry for a missing CLI is skipped with a notice (a step left with no usable entry is reported, not hidden), and the chains and defaults are the user's to edit (the setup agent adapts them to the host, `daemon/share/protocol/SETUP.md`).
- Skills name model **families** (`argon`, `hydrogen`, `flash`, `opus`, `sonnet`), resolved to the newest id from `agy models`; don't hard-code model ids.
- Topology: a root supervises one worker per repo, its own included, each in a git worktree on branch `mesh/<run>/<slug>`. Workers never spawn agents, except read-only askers and reviewers (`mesh spawn --role asker|reviewer`).
- Re-run `./install.sh` once a change that needs it is merged and pulled: a change to `rules/global-snippet.md` (it is copied into `~/.claude/CLAUDE.md` and `~/.gemini/AGENTS.md`, not linked), to `daemon/` or `daemon/share/` (they are installed copies), a skill added, removed or renamed (update `SKILLS` / `RETIRED_SKILLS` in `install.sh` and the plugin's description in `.claude-plugin/marketplace.json`), or `install.sh` itself.
- Keep README, `daemon/README.md`, `ORCHESTRATE.md`, the skill descriptions and `docs/apps.md` in sync when defaults (models, efforts, exit codes) change.
- Keep each rules file (this one and the four parts') at most 24,000 bytes, because agy truncates a rule file past that, each with an `AGENTS.md` symlink to it beside it (`tests/test_docs.py` checks both). Put detail in the part's README or `docs/` and a gist here.
- A change that alters a part's commands, layout or conventions updates that part's rules file (this one for the repo) in the same PR.
- A change to the API regenerates all three clients in the same PR (`proto/CLAUDE.md`).

## Tests

**The old suites are deprecated** (the user, 2026-12-02): no check runs them, and no new test that a check would have to run is written; they stay in the tree and run by hand (`cd daemon && go test ./...`, `cd desktop && pnpm test` and `pnpm e2e`, `cd android && ./gradlew testDebugUnitTest`, `uvx pytest -q tests`; each part's rules file says more). They are not kept compiling or passing by a change; a periodic full run is the user's call. The Python tests of the scripts the checks use (`tests/test_gate_scope.py`, `tests/test_gate_record.py`) and of the docs rules (`tests/test_docs.py`) are small and stay in step with their scripts.

The Go suites run the fakes (`daemon/internal/testutil/fakeclaude`, `fakeagy`) in an isolated HOME, never a real CLI or the live state dirs (`daemon/CLAUDE.md`). The Python suite in `tests/` uses temp HOMEs and stubs for `go`, `systemctl` and `herdr`; nothing in it reaches the machine's own install.
