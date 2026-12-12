# OpenCode 2: upgrading, and what to expect

agent-mesh runs OpenCode 1.x (`opencode-ai`, 1.19.6) and OpenCode 2.x (`@opencode/cli`, 2.4.4) side by side. It asks the `opencode` binary it will launch for `--version` and takes the V2 way for a 2.x one, the V1 way for anything else, so you can switch by pointing meshd at the other binary, and back. Nothing in agent-mesh upgrades OpenCode for you, and this port changed nothing on the machine it was written on (it was built and checked in a throwaway install with its own HOME, `XDG_*` dirs and a fake local model: `daemon/scripts/check-opencode-v2-live.sh` repeats that check).

## What 2.x is, and how it gets onto a machine

2.x is a **different program**, not a newer 1.x: another npm package (`@opencode/cli`; `npm view opencode-ai` still says 1.19.6), another plugin API, another config shape, another database schema and another TUI command line. Its documented installs: `npm i -g @opencode/cli`, `curl -fsSL https://opencode.ai/v2/install | bash`, Homebrew (`anomalyco/tap/opencode-v2`), bun, pnpm, yarn, AUR, or a standalone binary. What each does to a machine that already has 1.x:

- `npm i -g @opencode/cli` puts a second `opencode` command in the same global bin folder, so **the name meshd runs now means 2.x**.
- The curl installer puts `~/.opencode/bin/opencode` (plus an `opencode2` copy) in `$HOME` and **edits your shell's rc file to put that folder first on `PATH`**, so new shells run 2.x while a meshd started by systemd (its own, shorter `PATH`) may still run 1.x.
- A 2.x TUI normally starts a shared background service on the fixed port **49374** that every 2.x TUI of the user then uses. agent-mesh never uses it: it launches every agent with `--standalone` (a private server), so no agent shares a config or a port with another.

## What happens to your data

Checked on copies, in the throwaway install:

- OpenCode 2 opens a 1.x database **in place** and adds its own tables (`session_v2`, `session_message`, `session_part`, `credential`, …) beside 1.x's. 1.19.6 kept running on such a file in the test (a session, a run). Nothing was removed.
- A database that **2.x created** (no 1.x tables) is **refused by 1.x**: `Database is not empty and has no session table`. This is the order that bites: a machine whose first OpenCode run is 2.x, or a data dir that was moved or deleted, can't be read by 1.x afterwards.
- agent-mesh reads either line per session (a session's own row says which tables hold it), so one file with both is fine for the daemon.
- 2.x keeps keys in the database's `credential` table; 1.x's `auth.json` stays where it was. The Go meter reads `auth.json` first and then the table (the table's `integration_id` for Go is assumed to be `opencode-go`: not checked against a real key, `TODO.md`).

## The mesh's own database

A 2.x TUI you open yourself starts one shared background service (port 49374) that every 2.x of yours then uses, and at its start it **resumes every session the database marks suspended**. An agent waiting between turns is marked suspended, so that service would pick up a mesh agent's session and run its next turn in your config, not the mesh's: the turn then dies with `Agent not found: "mesh-…"` (three agents did on 2026-12-12). agent-mesh's `--standalone` keeps each agent's own server private, but not the database file.

So the mesh keeps its 2.x agents' sessions in `<state>/opencode/opencode.db` (the state dir is `~/.local/state/agent-mesh`), set through OpenCode's `OPENCODE_DB`, apart from `~/.local/share/opencode/opencode.db`:

- The file is seeded once from yours: the tables, the migration journal and your `credential` rows, never a session, a message or a part. Your credentials are copied into it again before every launch, only rows it lacks, so a key you add later still reaches the agents. A host with no database of yours, or one whose schema cannot seed the mesh's (a 1.x database has no 2.x `migration` journal), gets no seed: OpenCode bootstraps the mesh's file itself.
- A conversation that already exists stays where it is, in your database, until the agent gets a new one: retire and spawn it (or reset a root). New conversations go to the mesh's file.
- Nothing changes for 1.x, which reads no `OPENCODE_DB`, and an `--agent-env OPENCODE_DB=…` of your own wins.
- The file is counted by `mesh disk`; it is not pruned yet (`TODO.md`).

## Steps (in this order)

1. **Stop and let finish** the OpenCode agents of every run (retire or wait for them); the daemon's own askers and reviewers on OpenCode count.
2. **Back up** `~/.local/share/opencode` (the data dir: `opencode.db`, `auth.json`) and `~/.config/opencode`. Both lines may touch the same files; a copy is the only way back from a bad migration.
3. **Install 2.x where it can't take the name over**: `npm install --prefix ~/.local/opt/opencode2 @opencode/cli@2.4.4` (the binary is `~/.local/opt/opencode2/node_modules/.bin/opencode`). Skip the curl installer and a global npm install until you have decided to retire 1.x: they change your `PATH` and the name.
4. **Tell meshd which binary** runs: put the folder of the 2.x `opencode` first in the `PATH` of `~/.config/systemd/user/agent-mesh.service.d/path.conf` (the installer's drop-in), or add `--cli opencode=/path/to/that/opencode` to meshd's `ExecStart` in a drop-in of your own, then `systemctl --user restart agent-mesh`. The terminals live in `agent-mesh-term`, which a meshd restart leaves running; the new meshd adopts them again (a dev meshd restarted in the throwaway install did). Do it when no `mesh ssh` or relay connection of yours runs through this machine's meshd.
5. **Try one worker** on a free model (`mesh spawn --kind opencode --model opencode/…`), watch it go idle, take a doorbell and finish a turn, before anything depends on it.
6. Run `./install.sh` so your **own** OpenCode 2 sessions get the user's guidance too (it links `share/opencode/v2/guidance` into `~/.config/opencode/plugins/` beside the 1.x file; 1.x ignores a folder there, 2.x ignores a lone file).
7. Only then, if you want, retire 1.x. To go back, point `--cli opencode=` at the 1.x binary: agents of either line can live in one meshd.

## Risks, plainly

- **A 2.x-created database blocks 1.x** (above). Back up first, and don't let 2.x create a fresh data dir if you still run 1.x.
- **The name `opencode` changes meaning** with a global install or the curl installer, for your shells and for anything else that runs it. The steps above avoid both.
- **The 2.x TUI differs**: no `--agent` or `-m` (a new session takes the config's `default_agent` and `model`; a resumed one keeps what it stored, which the mesh plugin overrides at start), permission rules are an ordered list with the shell's action called `shell`, no `OPENCODE_PERMISSION`, plugins are folders, and a root's `question` can't be forwarded to the app (2.x's plugin API has no way to answer its form): it is answered at the root's terminal; a worker's `question` is refused as before.
- **The mesh's database holds a copy of your OpenCode credentials** (its `credential` rows; the file is `0600` in the state dir). A key you remove from your own database stays there until it is dropped by hand; removing the file makes the next launch seed a fresh one.
- **Not checked**: a real Go provider (the Go window was at 100%: the limit's shape comes from 2.x's own `provider.go-limit` type through the fake, the meter key from the table is assumed), `OPENCODE_DISABLE_PROJECT_CONFIG`/`OPENCODE_CONFIG_PROJECT_DISABLE`/`OPENCODE_DISABLE_CLAUDE_CODE_SKILLS` against a hostile repo (the names exist in the binary; the daemon still blanks the project's config files and quarantines `.opencode/` for read-only roles as for 1.x). `TODO.md`, "OpenCode 2, live Go check".
