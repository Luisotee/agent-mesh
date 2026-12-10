#!/usr/bin/env bash
# gitleaks over the commits of this branch (origin/main..HEAD), or the whole history with --all (CI on main).
# .gitleaks.toml allowlists the test fixtures that are fake keys on purpose.
#
#   scripts/scan-secrets.sh          # the commits this branch adds
#   scripts/scan-secrets.sh --all    # every commit
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd)
# shellcheck source=tools.sh
source "$repo/scripts/tools.sh"
# shellcheck source=gate-record.sh
source "$repo/scripts/gate-record.sh"
need_tool gitleaks "secret scan" || exit 0
cd "$repo"
common=(--no-banner --redact --config .gitleaks.toml)
base=$(gate_base_ref "$repo")
if [ "${1:-}" = --all ] || [ -z "$base" ] || [ "$(git rev-parse HEAD)" = "$base" ]; then
  gitleaks git "${common[@]}" .
else
  gitleaks git "${common[@]}" --log-opts "$base..HEAD" .
fi
