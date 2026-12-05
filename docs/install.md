# Installing agent-mesh

The short version is in the [README](../README.md#install). This page has what it needs and what the installer does.

## Requirements

You need Linux or WSL with systemd user services, [Go](https://go.dev) (the installer builds the daemon), git, GitHub with [`gh`](https://cli.github.com) logged in, and at least one agent CLI: [Claude Code](https://claude.com/claude-code), the [Antigravity CLI](https://antigravity.google) (`agy`) or [OpenCode](https://opencode.ai), in any mix. `/delegate` works from Claude Code, Antigravity or OpenCode; to lead a run you need Claude Code or Antigravity (an OpenCode agent works, asks and reviews, but does not lead yet).

> [!WARNING]
> Workers run with `--dangerously-skip-permissions`, so they can run any command on your machine without asking. What holds them: each works only in its own git worktree on a `mesh/<run>/<slug>` branch, read-only agents (askers, reviewers, and planners before approval) run under a deny list (no edits, no publishing), and workers are told to push only their own branch and open a PR, never to merge or deploy. Use it on repos and machines where that is acceptable, or turn the `skip_permissions` setting off (`mesh set --key skip_permissions --value false`) and answer the prompts in the agent's terminal yourself.

## Install

```bash
git clone https://github.com/Luisotee/agent-mesh
agent-mesh/install.sh          # builds and starts the daemon, links mesh and the skills; --uninstall reverses it
```

`install.sh` builds `meshd`, `mesh-term` and `mesh` into `~/.local/lib/agent-mesh`, starts the daemon as a systemd user service (its state is in `~/.local/state/agent-mesh-daemon`), links `mesh` into `~/.local/bin`, and adds the skills and a short rules block to the global files of the CLIs it finds. Re-run it after a `git pull` to upgrade, or to refresh the `PATH` the daemon's units hold. If you had the earlier `bin/mesh` install it replaces its links, and leaves its run state alone. `~/.config/agent-mesh` and `~/.local/lib/agent-mesh/share` are the installer's: keep your own files (a relay token, a Tailscale key) in a folder of your own, such as `~/.config/agent-mesh-relay/`; an upgrade carries over anything it finds there that it didn't ship, and says so. Without the daemon running (`systemctl --user is-active agent-mesh`) the skills can't start a mesh.

Claude Code users can also take the skills from the plugin marketplace (`/plugin marketplace add Luisotee/agent-mesh`; the skills are then namespaced, `/agent-mesh:delegate`); `install.sh` is still needed for the daemon and CLI.

To install without Go, take the archive for your machine from the [Releases](https://github.com/Luisotee/agent-mesh/releases) page with `SHA256SUMS` and `SHA256SUMS.minisig`, and run `scripts/install-release.sh <archive> --pubkey release/minisign.pub` (the key pinned in this repo; you need [minisign](https://jedisct1.github.io/minisign/)): it verifies the signature and this archive's checksum first, then installs the prebuilt tree ([`docs/releases.md`](releases.md)). Releases are pre-releases for now.

**What is signed:** `SHA256SUMS` is signed with the maintainer's minisign key (`release/minisign.pub`) and lists every file of a release, the apps included, so `minisign -Vm SHA256SUMS -p release/minisign.pub` and `sha256sum -c --ignore-missing SHA256SUMS` vouch for any of them. The Android APK is also signed with the app's own release key. The Windows installer and zip are **not code-signed** (SmartScreen warns on the first run), and there is no macOS build yet (that needs an Apple certificate and notarization).
