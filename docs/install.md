# Installing agent-mesh

The short version is in the [README](../README.md#install). This page has what it needs and what the installer does.

## Requirements

You need Linux or WSL with systemd user services, [Go](https://go.dev) (the installer builds the daemon), git, GitHub with [`gh`](https://cli.github.com) logged in, and [Claude Code](https://claude.com/claude-code) or the [Antigravity CLI](https://antigravity.google) (`agy`) or both.

> [!WARNING]
> Workers run with `--dangerously-skip-permissions`, so they can run any command on your machine without asking. What holds them: each works only in its own git worktree on a `mesh/<run>/<slug>` branch, read-only agents (askers, reviewers, and planners before approval) run under a deny list (no edits, no publishing), and workers are told to push only their own branch and open a PR, never to merge or deploy. Use it on repos and machines where that is acceptable, or turn the `skip_permissions` setting off (`mesh set --key skip_permissions --value false`) and answer the prompts in the agent's terminal yourself.

## Install

```bash
git clone https://github.com/Luisotee/agent-mesh
agent-mesh/install.sh          # builds and starts the daemon, links mesh and the skills; --uninstall reverses it
```

`install.sh` builds `meshd`, `mesh-term` and `mesh` into `~/.local/lib/agent-mesh`, starts the daemon as a systemd user service (its state is in `~/.local/state/agent-mesh-daemon`), links `mesh` into `~/.local/bin`, and adds the skills and a short rules block to the global files of the CLIs it finds. Re-run it after a `git pull` to upgrade, or to refresh the `PATH` the daemon's units hold. If you had the earlier `bin/mesh` install it replaces its links, and leaves its run state alone. `~/.config/agent-mesh` and `~/.local/lib/agent-mesh/share` are the installer's: keep your own files (a relay token, a Tailscale key) in a folder of your own, such as `~/.config/agent-mesh-relay/`; an upgrade carries over anything it finds there that it didn't ship, and says so. Without the daemon running (`systemctl --user is-active agent-mesh`) the skills can't start a mesh.

Claude Code users can also take the skills from the plugin marketplace (`/plugin marketplace add Luisotee/agent-mesh`; the skills are then namespaced, `/agent-mesh:delegate`); `install.sh` is still needed for the daemon and CLI.

To install without Go or a checkout, take a release archive and run `scripts/install-release.sh <archive> --pubkey <pinned key>`: it verifies the signature against the pinned key and this archive's checksum first, then installs the prebuilt tree; the script also ships inside the archive ([`docs/releases.md`](releases.md)). Release archives are built locally and signed by the maintainer; none is published yet, so install from the clone.

