# shellcheck shell=bash
# Sourced by the check scripts: `need_tool <name> <what it checks>` is for a linter or scanner that is not part of the
# part's own toolchain. A tool a developer has not installed is skipped with a notice (never a lock-out: root CLAUDE.md,
# "Conventions"); in CI (the runner sets CI) a missing tool is an error, so CI cannot pass by skipping.
#
#   need_tool shellcheck "shell scripts" || return/skip
# Ahead of the system PATH: the pinned install wins over a different version a runner or distro ships.
export PATH="$HOME/.local/bin:$HOME/go/bin:$PATH"
need_tool() {
  command -v "$1" >/dev/null 2>&1 && return 0
  if [ -n "${CI:-}" ]; then
    echo "$1 is not installed, and CI must run it ($2)" >&2
    exit 1
  fi
  echo "skipped: $1 is not installed ($2); CI runs it"
  return 1
}
