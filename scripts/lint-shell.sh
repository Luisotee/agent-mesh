#!/usr/bin/env bash
# Runs shellcheck (warnings and errors) over the tracked shell scripts of a part: the lint step of every part's check.sh.
#
#   scripts/lint-shell.sh daemon|web|android|app|site
#
# The split is the one of scripts/gate-record.sh (gate_touches): web/, android/, app/ and site/ own theirs, the daemon part owns every
# other path (the repo's scripts, install.sh and docs included), so a change is linted by the part whose check it triggers.
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd)
part=${1:?usage: lint-shell.sh daemon|web|android|app|site}
# shellcheck source=tools.sh
source "$repo/scripts/tools.sh"
need_tool shellcheck "shell scripts" || exit 0
cd "$repo"
case $part in
  web | android | app | site) files=$(git ls-files "$part/*.sh") ;;
  daemon) files=$(git ls-files '*.sh' | grep -Ev '^(web|android|shared|app|site)/' || true) ;;
  *) echo "lint-shell.sh: unknown part $part" >&2; exit 2 ;;
esac
[ -n "$files" ] || { echo "no shell scripts in $part"; exit 0; }
# shellcheck disable=SC2086 # one path a word: the repo has no path with a space in a script name
shellcheck -S warning $files
echo "shellcheck: $(echo "$files" | wc -l) scripts clean"
