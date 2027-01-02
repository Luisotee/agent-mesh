# Contributing

agent-mesh is a Go daemon, a generated CLI, a desktop app in Rust, a browser client and an Android app in one repo. Each part's rules file (`daemon/CLAUDE.md`, `proto/CLAUDE.md`, `app/CLAUDE.md`, `web/CLAUDE.md`, `android/CLAUDE.md`) has the details for working there.

## Build and check

| Part | Needs |
|---|---|
| daemon, `mesh` CLI, relay | Go (see `daemon/go.mod`), [buf](https://buf.build), and a C compiler for `go test -race` (the check scripts also find user-local installs under `~/.local/go`, `~/.local/opt/buf`, `~/.local/opt/zigcc`) |
| desktop app | Rust and Zig 0.15.2; Docker on a machine without a C compiler (`app/CLAUDE.md`) |
| browser client | Node and pnpm 11 |
| Android | JDK 17+ and the Android SDK (Gradle downloads the rest) |
| docs, install, tests | Python 3.12+ and `uv` (`uvx pytest`) |

```bash
./install.sh                   # build and install the daemon from the checkout (--uninstall reverses it)
scripts/check.sh               # the checks of your branch: each touched part's check.sh, about a minute in total (--all: every part)
daemon/scripts/check.sh        # buf lint/breaking, generated code current, gofmt, go build, go vet (no test files)
app/scripts/check.sh           # rustfmt, generated code current, clippy
web/scripts/check.sh           # locked install, generated code current, typecheck, build
site/scripts/check.sh          # the landing page: locked install, typecheck, build
android/scripts/check.sh       # generated code current, Kotlin compile
uvx pytest -q tests            # install.sh, the plugin, the rules files, the release scripts (temp HOMEs, stubs)
```

**CI runs the `check.sh` scripts, and they hold no test suite:** `.github/workflows/ci.yml` runs the same scripts as below on every PR (lint, format, generated code current and compile, nothing else: the user's rule, 2026-12-02), `security.yml` scans for secrets and vulnerable dependencies, and Dependabot keeps the pinned actions current. The lint and scan tools (golangci-lint, govulncheck, shellcheck, actionlint, gitleaks) install with `scripts/install-lint-tools.sh`; without them your local check skips those steps with a notice, and CI runs them. Run `scripts/check.sh` (a part your diff cannot break is skipped; a schema change runs all three) and paste its real output in the PR. The old test suites are deprecated: they stay in the tree and run by hand (`cd daemon && go test ./...`, `cd web && pnpm test`, `cd android && ./gradlew testDebugUnitTest`, `uvx pytest -q tests`), and nothing keeps them passing.

A merge waits for the checks of `ci.yml` and `security.yml` and for CodeQL's analyses of the other languages, not for `Analyze (rust)`, which takes about ten minutes. Its findings still land in the Security tab, and the maintainer reads them before a release (`docs/releases.md`).

Do not run a real `claude`, `agy`, Copilot or OpenCode from a test: the suites use the fakes under `daemon/internal/testutil/`. Tests and dev runs never touch the live mesh: their own state dir, socket, port and fake CLIs.

## Changes and PRs

- **License:** contributions are under the [Apache License 2.0](LICENSE), like the repo.
- **Find work:** open tasks are in [`TODO.md`](TODO.md), one short line each; whoever takes one works out its details. Bugs go in issues (a template asks for what is needed). Tick or remove the `TODO.md` line you land, reword it when its scope changes, and add a line for a follow-up you found but did not do.
- **Ask before a big change:** put a proposal in the PR body first (or open a draft PR) for a new mechanism, a schema break, or anything touching the daemon's supervision, delivery or review flow.
- Branch off `main`, one topic per branch. A PR that depends on another says so and is stacked on it.
- Keep a PR reviewable: hand-written files over lines, one plan step per PR; generated code, lockfiles and fixtures are not counted in its size.
- Write the PR body for someone who has not read the code: the result first, why this shape, what you ran (the real gate output), and any decision you made. Never merge or deploy; the maintainer merges.
- **Generated code is never edited by hand.** Change the `.proto` (or the generator's input) and regenerate: `cd proto && buf generate`, `cd web && pnpm gen`, `android/scripts/gen.sh`, `app/scripts/gen.sh`; commit all four clients and run their checks. The same for the `packages` the scripts generate.
- Docs describe behaviour: a behaviour change updates `daemon/README.md`, the relevant part's rules file, and `README.md`/`docs/apps.md` when they describe it, in the same PR. Keep each rules file under 24,000 bytes (agy truncates past that).
- The README's desktop pictures and its first clip (`docs/media`) are made by `uv run --no-project --with pillow python app/scripts/pictures.py`, then `scripts/clips.py` and `scripts/promo.py` (a fake run on a throwaway daemon, never real data); re-take them when the UI they show changes, and look at each one before you commit it. Keep each clip under 1.5 MB. Long reference text goes in `docs/` (the README stays a short front page: `docs/README.md` indexes it).

## Where a change goes

- **A new CLI adapter:** `daemon/internal/adapter/<cli>` plus its fake under `daemon/internal/testutil/`. The adapter interface is `proto/agentmesh/adapter/v1`.
- **A new action:** `proto/agentmesh/v1/*.proto` with an `(action)` option (actors, write, cli, summary), the handler in `daemon/internal/daemon`, regenerate every client, and update the actor pins (`go test ./internal/registry -update`, `desktop`'s `src/registry.test.ts`, Android's `RegistryPinTest`). Giving an actor class a new right is a security decision: say so in the PR.
- **A new setting:** a leaf in `daemon/internal/settings/schema.go`; the settings screens are generated from it. A new host default is a leaf, not a constant.
- **A protocol rule or a skill:** `daemon/share/protocol/` and `daemon/share/skills/`. A skill added, removed or renamed updates `install.sh`'s `SKILLS` and the plugin descriptions (`tests/test_plugin.py` checks both). A skill is a plugin's content: the worker's mesh skills ship in the share folder's `agent-mesh` plugin, the four only a root uses (`delegate`, `delegate-review`, `find-peers`, `harvest-peers`) in the bundled `agent-mesh-root` plugin (`root_only` in its `plugin.json`: meshd loads it for a root's launch alone), and `make-concise` is its own bundled plugin under `daemon/share/plugins/`.
- **A declarative plugin** (no PR needed for users): a folder with `plugin.json` at its root, `content` naming its folders (`skills`, `profiles`), and `.claude-plugin/plugin.json` if it ships skills. Users install it with `mesh plugin install`; the format is in `daemon/README.md`, "Plugins".

## Reviews

Every change gets a review before it merges. In this repo the maintainer runs two model reviewers in sequence (a free OpenCode model first, then a second one) on a PR, and the PR's author judges each finding against the code: fix it, or decline it with the reason in a reply. Review findings are claims, not orders; a finding that names no concrete failure can be declined, but say why.

## Releases

`scripts/release.sh --github` has GitHub's hosted runners build every file of a release from the release commit (`.github/workflows/release-build.yml`), then fetches and checks them, writes `SHA256SUMS` and signs it here; a bare local build and `--remote <host>` (the build server) are the fallbacks. `scripts/install-release.sh` verifies and installs one without Go. The full runbook, the pinned-key rule and the desktop/Android commands are in [`docs/releases.md`](docs/releases.md). Publishing (tags, GitHub Releases) is the maintainer's, not a PR's.
