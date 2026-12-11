#!/usr/bin/env bash
# Bump and sign the maintainers' chains feed (daemon/internal/settings/defaults/chains.json): edit the file,
# say why in its "note", then run this. It raises "serial" by one (or to the number given) and re-signs with
# the release key at ~/.config/agent-mesh-release/minisign.key, then verifies against release/minisign.pub.
# A higher serial is also how a bad feed is reverted: publish a corrected file with a higher serial.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
file="$repo/daemon/internal/settings/defaults/chains.json"
key="${MINISIGN_KEY:-$HOME/.config/agent-mesh-release/minisign.key}"
minisign="${MINISIGN:-$HOME/.local/bin/minisign}"
command -v "$minisign" >/dev/null 2>&1 || minisign=$(command -v minisign || true)
[ -n "${minisign:-}" ] || { echo "sign-defaults: minisign not found (looked in ~/.local/bin and PATH)" >&2; exit 1; }
[ -f "$key" ] || { echo "sign-defaults: release key not found at $key (set MINISIGN_KEY)" >&2; exit 1; }

want="${1:-}"
# Find go before touching chains.json, so a missing go cannot leave it serial-bumped and unsigned.
go_bin=$(command -v go || true)
if [ -z "$go_bin" ] && [ -x "$HOME/.local/go/bin/go" ]; then
  go_bin="$HOME/.local/go/bin/go"
fi
[ -n "$go_bin" ] || { echo "sign-defaults: go not found (looked in PATH and ~/.local/go/bin); cannot validate chains.json before signing" >&2; exit 1; }

tmp=$(mktemp)
backup=$(mktemp)
trap 'rm -f "$tmp" "$backup"' EXIT
cp "$file" "$backup"
python3 - "$file" "$want" >"$tmp" <<'PY'
import json, sys
path, want = sys.argv[1], sys.argv[2]
doc = json.load(open(path))
if want:
    doc["serial"] = int(want)
else:
    doc["serial"] = int(doc.get("serial", 0)) + 1
if not str(doc.get("note", "")).strip():
    sys.exit("sign-defaults: edit chains.json first and say why this serial in its \"note\"")
json.dump(doc, sys.stdout, indent=2, sort_keys=True, ensure_ascii=False)
sys.stdout.write("\n")
PY
mv "$tmp" "$file"

# Hold the same gate check.sh holds before anything is signed: the edited file must validate whole
# (every feed leaf present included), or it is not signed. `go run` embeds the file just written. On
# failure the original file is restored, so the tree never holds a serial-bumped unsigned chains.json
# (whose next run would skip a serial number).
if ! (cd "$repo/daemon" && "$go_bin" run ./cmd/meshd --check-defaults); then
  cp "$backup" "$file"
  echo "sign-defaults: chains.json did not validate; the original file is restored (nothing signed)" >&2
  exit 1
fi

"$minisign" -S -s "$key" -m "$file" -x "$file.minisig"
"$minisign" -Vm "$file" -p "$repo/release/minisign.pub" -x "$file.minisig"
echo "signed chains.json serial $(python3 -c "import json;print(json.load(open('$file'))['serial'])")"
