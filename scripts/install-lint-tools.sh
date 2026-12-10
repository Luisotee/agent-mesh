#!/usr/bin/env bash
# Installs the lint and scan tools the check scripts use (scripts/tools.sh): golangci-lint, govulncheck, shellcheck, actionlint
# and gitleaks, at the versions pinned below, into ~/.local/bin (BIN=<dir> to change). CI runs this script too, so a developer
# and the runner have the same tools. Linux x86-64 release archives, each checked against the SHA-256 below; govulncheck is
# built by `go install`. TOOLS="gitleaks shellcheck" installs only those. Safe to re-run: a tool at the pinned version is left alone. Other systems: install the same tools
# from their package manager (any recent version works; the pins only make CI repeatable).
set -euo pipefail
bin=${BIN:-$HOME/.local/bin}
GOLANGCI_LINT=2.16.0
GOLANGCI_LINT_SHA256=9bb2f6f4a1d527a30f4dbf185efcb6435e86578f3bef62eb0a476467ca15e758
GOVULNCHECK=v1.10.0
SHELLCHECK=0.12.0
SHELLCHECK_SHA256=28827970d4166f58329182a0593f506ea54b40e34f18414ff43392baff9dc754 # the release has no checksum file: pinned on first download
ACTIONLINT=1.7.12
ACTIONLINT_SHA256=8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8
GITLEAKS=8.30.1
GITLEAKS_SHA256=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb

if [ "$(uname -s)-$(uname -m)" != Linux-x86_64 ]; then
  echo "install-lint-tools.sh: only Linux x86-64 archives are pinned; install golangci-lint, govulncheck, shellcheck, actionlint and gitleaks with your package manager" >&2
  exit 1
fi
mkdir -p "$bin"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# fetch <name> <url> <sha256> <tar flag> <member in the archive> ...: download, verify, extract the member into $bin.
fetch() {
  local name=$1 url=$2 sha=$3 flag=$4
  shift 4
  curl -fsSL -o "$work/$name.archive" "$url"
  echo "$sha  $work/$name.archive" | sha256sum -c - >/dev/null || { echo "install-lint-tools.sh: $name does not match its pinned SHA-256" >&2; exit 1; }
  mkdir "$work/$name"
  tar "$flag" "$work/$name.archive" -C "$work/$name" "$@"
}
# want <tool>: TOOLS is empty (all) or names it.
want() { [ -z "${TOOLS:-}" ] || [[ " $TOOLS " == *" $1 "* ]]; }
# have <tool> <version flag...>: the tool in $bin reports the pinned $VERSION.
have() {
  [ -x "$bin/$1" ] || return 1
  local out
  out=$("$bin/$1" "${@:2}" 2>&1 || true)
  [[ $out == *"$VERSION"* ]]
}

VERSION=$GOLANGCI_LINT
if want golangci-lint && ! have golangci-lint --version; then
  fetch golangci-lint "https://github.com/golangci/golangci-lint/releases/download/v$GOLANGCI_LINT/golangci-lint-$GOLANGCI_LINT-linux-amd64.tar.gz" "$GOLANGCI_LINT_SHA256" -xzf --strip-components=1 "golangci-lint-$GOLANGCI_LINT-linux-amd64/golangci-lint"
  install -m 0755 "$work/golangci-lint/golangci-lint" "$bin/"
fi
VERSION=$SHELLCHECK
if want shellcheck && ! have shellcheck --version; then
  fetch shellcheck "https://github.com/koalaman/shellcheck/releases/download/v$SHELLCHECK/shellcheck-v$SHELLCHECK.linux.x86_64.tar.xz" "$SHELLCHECK_SHA256" -xJf --strip-components=1 "shellcheck-v$SHELLCHECK/shellcheck"
  install -m 0755 "$work/shellcheck/shellcheck" "$bin/"
fi
VERSION=$ACTIONLINT
if want actionlint && ! have actionlint -version; then
  fetch actionlint "https://github.com/rhysd/actionlint/releases/download/v$ACTIONLINT/actionlint_${ACTIONLINT}_linux_amd64.tar.gz" "$ACTIONLINT_SHA256" -xzf actionlint
  install -m 0755 "$work/actionlint/actionlint" "$bin/"
fi
VERSION=$GITLEAKS
if want gitleaks && ! have gitleaks version; then
  fetch gitleaks "https://github.com/gitleaks/gitleaks/releases/download/v$GITLEAKS/gitleaks_${GITLEAKS}_linux_x64.tar.gz" "$GITLEAKS_SHA256" -xzf gitleaks
  install -m 0755 "$work/gitleaks/gitleaks" "$bin/"
fi
VERSION=${GOVULNCHECK#v}
if want govulncheck && ! have govulncheck -version; then
  command -v go >/dev/null || { echo "install-lint-tools.sh: govulncheck needs Go on PATH" >&2; exit 1; }
  GOBIN=$bin go install "golang.org/x/vuln/cmd/govulncheck@$GOVULNCHECK"
fi
echo "install-lint-tools.sh: tools in $bin"
