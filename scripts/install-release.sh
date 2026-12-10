#!/usr/bin/env bash
# Installs agent-mesh from a release archive: verifies it, extracts it and runs the installer inside, which needs
# no Go (the binaries are prebuilt). The signature over SHA256SUMS is verified first, against a public key you
# pin (`--pubkey` or $AGENT_MESH_MINISIGN_PUB); a key shipped beside the archive proves nothing, so the absent
# pin is an error, not a check.
#
#   scripts/install-release.sh agent-mesh_v1.2.3_linux_amd64.tar.gz --pubkey release/minisign.pub
#   scripts/install-release.sh https://github.com/Luisotee/agent-mesh/releases/download/v1.2.3/agent-mesh_v1.2.3_linux_arm64.tar.gz \
#       --sha256sums SHA256SUMS --minisig SHA256SUMS.minisig --pubkey release/minisign.pub
#
# Flags: --sha256sums F and --minisig F (default: beside the archive), --yes to accept an archive with no
# SHA256SUMS (a local test build), --keep to leave the extracted tree, and after `--` the installer's own flags
# (--plugin, --uninstall). A current archive gets --versioned (releases/<name> with current switched to it, the
# layout the daemon's self-update rolls back); one from before it takes the installer as it is.
set -euo pipefail

usage() {
  sed -n '2,12p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
  exit "${1:-2}"
}

archive="" sums="" sig="" pubkey="${AGENT_MESH_MINISIGN_PUB:-}" yes=0 keep=0
install_args=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --sha256sums) sums="$2"; shift 2 ;;
    --minisig) sig="$2"; shift 2 ;;
    --pubkey) pubkey="$2"; shift 2 ;;
    --yes) yes=1; shift ;;
    --keep) keep=1; shift ;;
    --) shift; install_args+=("$@"); break ;;
    -h|--help) usage 0 ;;
    -*) echo "install-release.sh: unknown argument: $1" >&2; usage 2 ;;
    *) [[ -z "$archive" ]] || { echo "install-release.sh: one archive at a time" >&2; exit 2; }; archive="$1"; shift ;;
  esac
done
[[ -n "$archive" ]] || usage 2

tmp="$(mktemp -d)"
cleanup() { [[ "$keep" == 1 ]] || rm -rf "$tmp"; }
trap cleanup EXIT

case "$archive" in
  http://*|https://*|file://*)
    command -v curl >/dev/null || { echo "install-release.sh: curl is needed to download the archive" >&2; exit 1; }
    name="$(basename "${archive%%\?*}")"
    curl -fsSL "$archive" -o "$tmp/$name" || { echo "install-release.sh: downloading $archive failed" >&2; exit 1; }
    archive="$tmp/$name"
    ;;
esac
[[ -f "$archive" ]] || { echo "install-release.sh: $archive is not a file" >&2; exit 1; }
dir="$(cd "$(dirname "$archive")" && pwd)"
archive="$dir/$(basename "$archive")"

default_sums="$dir/SHA256SUMS"
default_sig="$dir/SHA256SUMS.minisig"
[[ -n "$sums" ]] || [[ ! -f "$default_sums" ]] || sums="$default_sums"
[[ -n "$sig" ]] || [[ ! -f "$default_sig" ]] || sig="$default_sig"
# Relative paths are the caller's, not the archive's (a downloaded archive lives in a temp dir).
for f in sums sig pubkey; do
  v="${!f}"
  if [[ -n "$v" && ! "$v" = /* && -e "$v" ]]; then
    printf -v "$f" '%s' "$(cd "$(dirname "$v")" && pwd)/$(basename "$v")"
  fi
done

if [[ -z "$sig" && -f "$dir/SHA256SUMS.sig" ]]; then
  echo "install-release.sh: SHA256SUMS.sig is a cosign signature, which this installer does not verify: releases are signed with minisign" >&2
  exit 1
fi
if [[ -z "$sig" && "$yes" == 0 ]]; then
  echo "install-release.sh: no signature beside the archive: refusing an unauthenticated install (pass --minisig, or --yes for a checksum-only archive you built yourself)" >&2
  exit 1
fi

if [[ -n "$sig" ]]; then
  [[ -n "$pubkey" ]] || {
    echo "install-release.sh: the archive is signed, but no pinned public key was given: pass --pubkey <file> or set AGENT_MESH_MINISIGN_PUB" >&2
    echo "  (a public key shipped beside the archive would prove nothing: pin the maintainer's key once, in the repo)" >&2
    exit 1
  }
  command -v minisign >/dev/null || { echo "install-release.sh: minisign is needed to verify the signature" >&2; exit 1; }
  if [[ ! -f "$pubkey" ]]; then
    echo "install-release.sh: $pubkey is not a file" >&2; exit 1
  fi
  minisign -Vm "$sums" -p "$pubkey" -x "$sig" || { echo "install-release.sh: the signature does not verify against $pubkey" >&2; exit 1; }
  echo "signature: ok against $pubkey"
elif [[ "$yes" == 1 ]]; then
  echo "warning: no signature: --yes accepts a checksum-only archive (a local test build)" >&2
fi

if [[ -n "$sums" ]]; then
  tool=sha256sum
  command -v sha256sum >/dev/null || tool="shasum -a 256"
  base="$(basename "$archive")"
  # Only the archive being installed: --ignore-missing would skip it when the sums name another arch instead.
  # The name field must equal this archive's name (a substring would also match `x.tar.gz` for `x.tar`), and the hash
  # is taken of the file that gets extracted, not of whichever file the line names.
  want="$(B="$base" awk '{ sub(/\r$/, ""); name = $0; if (sub(/^[^ ]+ [ *]/, "", name) && name == ENVIRON["B"]) { print tolower($1); exit } }' "$sums")"
  if [[ -z "$want" ]]; then
    echo "install-release.sh: $sums has no line for $base: it does not vouch for this archive" >&2
    exit 1
  fi
  got="$($tool < "$archive" | awk '{print $1}')"
  [[ "$got" == "$want" ]] || { echo "install-release.sh: the checksum does not match (corrupted or tampered archive)" >&2; exit 1; }
  echo "checksum: ok"
elif [[ "$yes" == 1 ]]; then
  echo "warning: no SHA256SUMS: --yes accepts an unverified archive (a local test build)" >&2
else
  echo "install-release.sh: no SHA256SUMS beside the archive, and no --sha256sums: refusing an unverified archive (pass --yes for one you built yourself)" >&2
  exit 1
fi

# A release archive is a single folder with bin/, share/, packaging/, rules/ and install.sh. Refuse entries that
# would leave the extraction folder before unpacking anything.
tar -tzf "$archive" | awk '/^\// || /(^|\/)\.\.(\/|$)/ { bad = 1 } END { exit bad }' \
  || { echo "install-release.sh: the archive holds an unsafe path (absolute or ..); refusing it" >&2; exit 1; }
tar -xzf "$archive" -C "$tmp"
top="$(find "$tmp" -mindepth 1 -maxdepth 1 -type d | head -1)"
if [[ -z "$top" || ! -f "$top/install.sh" ]]; then
  echo "install-release.sh: the archive has no install.sh in its top folder" >&2; exit 1
fi
echo "installing from $top"
# An archive from before versioned releases has no such flag: hand it the installer it shipped.
if grep -q -- '--versioned' "$top/install.sh"; then install_args=(--versioned ${install_args[@]+"${install_args[@]}"}); fi
bash "$top/install.sh" ${install_args[@]+"${install_args[@]}"}
