# Contributing

agent-mesh is a Go daemon, a generated CLI, an Electron desktop app and an Android app in one repo. This file is the practical guide; each part's own rules file (`daemon/CLAUDE.md`, `proto/CLAUDE.md`, `desktop/CLAUDE.md`, `android/CLAUDE.md`) has the details for working there.

## Before you start

- **License:** contributions are under [PolyForm Noncommercial 1.0.0](LICENSE), like the repo. Commercial use needs a separate license (see the README).
- **No hosted CI:** GitHub Actions do not run for this repo. The `check.sh` scripts are the gate; run the ones for the parts you touch and paste their real output in the PR.
- **Find work:** open tasks are in [`TODO.md`](TODO.md), one short line each. Issues are not in use yet (see "Tracking work" at the end); a task's details are worked out by whoever takes it.
- **Ask before a big change:** open an issue-less proposal in the PR body first (or a draft PR) for a new mechanism, a schema break, or anything touching the daemon's supervision, delivery or review flow.

## Toolchain

| Part | Needs |
|---|---|
| daemon, `mesh` CLI, relay | Go (see `daemon/go.mod`), [buf](https://buf.build), and a C compiler for `go test -race` (on this machine the user-local ones are under `~/.local/go`, `~/.local/opt/buf`, `~/.local/opt/zigcc`) |
| desktop | Node and pnpm 11 |
| Android | JDK 17+ and the Android SDK (Gradle downloads the rest) |
| docs/install/tests | Python 3.12+ and `uv` (`uvx pytest`) |

`daemon/scripts/check.sh`, `desktop/scripts/check.sh` and `android/scripts/check.sh` find the user-local tools themselves. The three share a host-wide gate queue (`scripts/gate-slot.sh`) that limits memory, not the number of gates; a gate can wait minutes behind others and says who is running. Run a gate in the background and keep working.

## The checks

```bash
daemon/scripts/check.sh        # buf lint/breaking, generated code current, gofmt, vet, go test -race, Python suite
SKIP_PYTEST=1 daemon/scripts/check.sh   # the Go part only
desktop/scripts/check.sh       # typecheck, unit tests, build, e2e package checks
android/scripts/check.sh       # lint, unit tests, assembleRelease
uvx pytest -q tests            # install.sh, the plugin, the rules files, the release scripts (temp HOMEs, stubs)
```

Run every gate for every part your diff touches; a schema change runs all three. Do not run a real `claude`, `agy`, Copilot or OpenCode from a test: the suites use the fakes under `daemon/internal/testutil/`. Tests and dev runs never touch the live mesh: their own state dir, socket, port and fake CLIs.

## Branches and PRs

- Branch off `main`, one topic per branch. A PR that depends on another says so and is stacked on it.
- Keep a PR reviewable: hand-written files over lines, one plan step per PR, generated code, lockfiles and fixtures excluded from its size.
- Write the PR body for someone who has not read the code: the result first, why this shape, what you ran (the real gate output), and any decision you made. Never merge or deploy; the maintainer merges.
- **Generated code is never edited by hand.** Change the `.proto` (or the generator's input) and regenerate: `cd proto && buf generate`, `cd desktop && pnpm gen`, `android/scripts/gen.sh`; commit all three clients and run all three checks. The same for `packages` the scripts generate.
- Docs describe behaviour: a behaviour change updates `daemon/README.md`, the relevant part's rules file, and `README.md`/`docs/apps.md` when they describe it, in the same PR. Keep each rules file under 24,000 bytes (agy truncates past that).
- `TODO.md` is part of the change: tick or remove the line you land, reword it when its scope changes, and add a line for a follow-up you found but did not do.

## Where a change goes

- **A new CLI adapter:** `daemon/internal/adapter/<cli>` plus its fake under `daemon/internal/testutil/`. The adapter interface is `proto/agentmesh/adapter/v1`.
- **A new action:** `proto/agentmesh/v1/*.proto` with an `(action)` option (actors, write, cli, summary), the handler in `daemon/internal/daemon`, regenerate every client, and update the actor pins (`go test ./internal/registry -update`, `desktop`'s `src/registry.test.ts`, Android's `RegistryPinTest`). Giving an actor class a new right is a security decision: say so in the PR.
- **A new setting:** a leaf in `daemon/internal/settings/schema.go`; the settings screens are generated from it. A new host default is a leaf, not a constant.
- **A protocol rule or a skill:** `daemon/share/protocol/` and `daemon/share/skills/`. A skill added, removed or renamed updates `install.sh`'s `SKILLS` and the plugin descriptions (`tests/test_plugin.py` checks both). A skill is a plugin's content: the six mesh skills ship in the share folder's `agent-mesh` plugin; `make-concise` is its own bundled plugin under `daemon/share/plugins/`.
- **A declarative plugin** (no PR needed for users): a folder with `plugin.json` at its root, `content` naming its folders (`skills`, `profiles`), and `.claude-plugin/plugin.json` if it ships skills. Users install it with `mesh plugin install`; the format is in `daemon/README.md`, "Plugins".

## Reviews

Every change gets a review before it merges. In this repo the maintainer runs two model reviewers in sequence (a free OpenCode model first, then a second one) on a PR, and the PR's author judges each finding against the code: fix it, or decline it with the reason in a reply. Review findings are claims, not orders; a finding that names no concrete failure can be declined, but say why.

## Releases

`scripts/release.sh` builds the daemon archives locally, writes `SHA256SUMS` and signs it; `scripts/install-release.sh` verifies and installs one without Go. The full runbook, the pinned-key rule and the desktop/Android commands are in [`docs/releases.md`](docs/releases.md). Publishing (tags, GitHub Releases, issues) is the maintainer's, not a PR's.

## Tracking work

`TODO.md` is the current tracker: short lines, the details worked out by the task's owner. Moving it to GitHub issues is proposed, not done: one issue per **area** (daemon, desktop, Android, docs, peers), not per line; labels `area/*` and `kind/bug|task|research`; the body carries the line, the files it names and the report link. Until the maintainer creates them, keep work in `TODO.md` and say in your PR which line it changes.
