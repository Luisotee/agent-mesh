#!/usr/bin/env bash
# Builds agent-mesh's release archives locally (the repo runs no hosted CI): the daemon, the `mesh` CLI, the
# terminal host and the relay for linux/amd64 and linux/arm64, with the share folder and the installer, checksums
# and (when asked) a detached minisign signature over SHA256SUMS. It publishes nothing: tags, GitHub Releases and
# the desktop/Android assets are the maintainer's.
#
#   scripts/release.sh --version v1.2.3 --out dist [--sign-key ~/.minisign/agent-mesh.key] [--no-sign] [--allow-dirty]
#   scripts/release.sh --verify dist [--pubkey release/minisign.pub]
#
# A release is built from a clean, tagged commit: a dirty tree is refused unless --allow-dirty, and a HEAD that
# is not the version's tag is warned about. --no-sign is for a local test build; a real release is signed, and
# the installer verifies the signature against a public key pinned in the repo or given by the user.
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
module="github.com/Luisotee/agent-mesh/daemon"
tags="ts_omit_logtail,ts_omit_peerapiserver"
version="" out="dist" sign_key="" no_sign=0 allow_dirty=0 verify_dir="" pubkey="${AGENT_MESH_MINISIGN_PUB:-}"

usage() {
  sed -n '2,14p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
  exit "${1:-2}"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --version) version="$2"; shift 2 ;;
    --out) out="$2"; shift 2 ;;
    --sign-key) sign_key="$2"; shift 2 ;;
    --no-sign) no_sign=1; shift ;;
    --allow-dirty) allow_dirty=1; shift ;;
    --pubkey) pubkey="$2"; shift 2 ;;
    --verify) verify_dir="$2"; shift 2 ;;
    -h|--help) usage 0 ;;
    *) echo "release.sh: unknown argument: $1" >&2; usage 2 ;;
  esac
done

sha256() { # sha256 <file...>: the checksum, the same format sha256sum -c reads
  if command -v sha256sum >/dev/null; then sha256sum "$@"; else shasum -a 256 "$@"; fi
}
check_sums() { # check_sums <dir>: verify SHA256SUMS there
  local dir="$1" tool
  if command -v sha256sum >/dev/null; then tool=sha256sum; else tool="shasum -a 256"; fi
  (cd "$dir" && $tool -c --ignore-missing SHA256SUMS)
}
find_go() {
  if command -v go >/dev/null; then command -v go
  elif [[ -x "$HOME/.local/go/bin/go" ]]; then echo "$HOME/.local/go/bin/go"
  else return 1; fi
}
host_arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo amd64 ;;
    aarch64|arm64) echo arm64 ;;
    *) echo "" ;;
  esac
}

verify() {
  local dir="$1" arch found=0
  [[ -f "$dir/SHA256SUMS" ]] || { echo "release.sh: $dir/SHA256SUMS is missing" >&2; exit 1; }
  check_sums "$dir" || { echo "release.sh: a checksum does not match (corrupted or tampered archive)" >&2; exit 1; }
  local n
  n=$(find "$dir" -maxdepth 1 -name 'agent-mesh_*_linux_*.tar.gz' | wc -l)
  [[ "$n" == 2 ]] || { echo "release.sh: expected two linux archives, found $n" >&2; exit 1; }
  if [[ -f "$dir/SHA256SUMS.minisig" ]]; then
    [[ -n "$pubkey" ]] || { echo "release.sh: SHA256SUMS.minisig is there but no pinned public key: pass --pubkey (a .pub beside the archive is not a pin)" >&2; exit 1; }
    command -v minisign >/dev/null || { echo "release.sh: minisign is needed to verify the signature (install it, or verify SHA256SUMS elsewhere)" >&2; exit 1; }
    minisign -Vm "$dir/SHA256SUMS" -p "$pubkey" || { echo "release.sh: the signature does not verify against $pubkey" >&2; exit 1; }
    echo "signature: ok against $pubkey"
  else
    echo "warning: SHA256SUMS has no .minisig: checksums only, not an authentic release" >&2
  fi
  arch="$(host_arch)"
  local tgz
  tgz=$(find "$dir" -maxdepth 1 -name "agent-mesh_*_linux_${arch}.tar.gz" | head -1)
  if [[ -n "$arch" && -n "$tgz" ]]; then
    local tmp; tmp=$(mktemp -d); trap 'rm -rf "$tmp"' RETURN
    tar -xzf "$tgz" -C "$tmp"
    local bin; bin=$(find "$tmp" -maxdepth 3 -path '*/bin/mesh' -type f | head -1)
    [[ -n "$bin" ]] || { echo "release.sh: $tgz has no bin/mesh" >&2; exit 1; }
    local got; got=$("$bin" version); got="${got%% (*}" # the commit and its time follow the version, in brackets
    local want; want=$(basename "$tgz"); want="${want#agent-mesh_}"; want="${want%%_linux_*}"
    [[ "$got" == "mesh $want" ]] || { echo "release.sh: the archive says '$got', its name says 'mesh $want'" >&2; exit 1; }
    echo "smoke: $got ($arch)"
  fi
  echo "verified $dir"
}

if [[ -n "$verify_dir" ]]; then
  verify "$verify_dir"
  exit 0
fi

[[ -n "$version" ]] || { echo "release.sh: --version vX.Y.Z is required (tags are the maintainer's)" >&2; exit 2; }
if ! [[ "$version" =~ ^v?[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$ ]]; then
  echo "release.sh: version $version: use a tag like v1.2.3 or 1.2.3-rc1" >&2; exit 2
fi
if [[ -n "$(git -C "$repo" status --porcelain)" && "$allow_dirty" == 0 ]]; then
  echo "release.sh: the tree is dirty: commit or set aside the changes, or pass --allow-dirty for a test build" >&2; exit 1
fi
if tag=$(git -C "$repo" describe --tags --exact-match HEAD 2>/dev/null) && [[ "$tag" != "$version" ]]; then
  echo "warning: HEAD is tagged $tag, not $version" >&2
elif [[ -z "${tag:-}" ]]; then
  echo "warning: HEAD has no tag: a real release is built from the version's tag" >&2
fi
go_bin="$(find_go)" || { echo "release.sh: needs Go (go on PATH, or ~/.local/go/bin/go)" >&2; exit 1; }
if [[ "$no_sign" == 1 ]]; then
  echo "warning: --no-sign: this is a test build, not a release" >&2
else
  [[ -n "$sign_key" ]] || { echo "release.sh: --sign-key <minisign key> is required for a release (or --no-sign for a test build)" >&2; exit 1; }
  command -v minisign >/dev/null || {
    echo "release.sh: signing needs minisign (install it, or pass --no-sign for a test build)" >&2; exit 1
  }
fi

mkdir -p "$out"
out="$(cd "$out" && pwd)"
commit="$(git -C "$repo" rev-parse --short=12 HEAD 2>/dev/null || true)"
ctime="$(git -C "$repo" log -1 --format=%cI HEAD 2>/dev/null || true)"
ldflags="-s -w -X ${module}/internal/version.Version=${version} -X ${module}/internal/version.Commit=${commit} -X ${module}/internal/version.CommitTime=${ctime}"
for arch in amd64 arm64; do
  name="agent-mesh_${version}_linux_${arch}"
  stage="$out/$name"
  rm -rf "$stage" "$out/$name.tar.gz"
  mkdir -p "$stage/bin"
  echo "building $name..."
  (cd "$repo/daemon" && env CGO_ENABLED=0 GOOS=linux GOARCH="$arch" "$go_bin" build -trimpath -tags "$tags" \
    -ldflags "$ldflags" -o "$stage/bin/" ./cmd/meshd ./cmd/mesh ./cmd/mesh-term ./cmd/mesh-relay)
  cp -R "$repo/daemon/share" "$stage/share"
  cp -R "$repo/daemon/packaging" "$stage/packaging"
  cp -R "$repo/rules" "$stage/rules"
  cp "$repo/install.sh" "$stage/install.sh"
  cp "$repo/scripts/install-release.sh" "$stage/install-release.sh"
  [[ ! -f "$repo/release/minisign.pub" ]] || cp "$repo/release/minisign.pub" "$stage/minisign.pub"
  cp "$repo/README.md" "$repo/LICENSE" "$stage/"
  tar -czf "$out/$name.tar.gz" -C "$out" "$name"
  rm -rf "$stage"
done
(cd "$out" && sha256 agent-mesh_*_linux_*.tar.gz > SHA256SUMS && rm -f SHA256SUMS.minisig SHA256SUMS.sig)
echo "wrote $out/SHA256SUMS"
if [[ "$no_sign" == 0 ]]; then
  minisign -S -s "$sign_key" -m "$out/SHA256SUMS"
  echo "signed $out/SHA256SUMS.minisig"
fi
cat >&2 <<EOF

Release $version is built in $out. It is not published.
  - Verify it:            scripts/release.sh --verify "$out" --pubkey <release/minisign.pub>
  - Desktop (Linux):      (cd desktop && pnpm run pack)        AppImage and deb in desktop/release/
  - Desktop (Windows):    desktop/scripts/build-windows.sh     zip and installer in the Windows Downloads
  - Android:              (cd android && ./gradlew assembleRelease)   app-release.apk
  - Publish (the user):   git tag $version && git push origin $version, then a GitHub Release with the two
                          archives, SHA256SUMS and its signature, and the app assets; then ./install.sh once.
EOF
