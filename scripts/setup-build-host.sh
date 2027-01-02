#!/usr/bin/env bash
# One-time (and re-runnable) setup of a Linux build host, as the unprivileged user that builds there: the toolchain of
# `scripts/release.sh --remote` and of `mesh offload` checks, all under ~/.local, nothing global, no sudo. Run it from a
# checkout of this repo on that host. arm64 and x86-64 are both handled; the root-only parts (the user itself, box64 for
# the Android resource compiler on arm64) are in docs/releases.md, "Build host".
#
#   scripts/setup-build-host.sh [daemon|linux-x86_64|linux-aarch64|windows|android]...
# With part names it installs only what those release jobs need (the GitHub release workflow);
# with none it installs everything, as before.
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
need_go=0 need_node=0 need_buf=0 need_rust=0 need_android=0
requested=("$@")
for p in ${requested[@]+"${requested[@]}"}; do
  case "$p" in
    daemon) need_go=1 need_node=1 ;;
    linux-x86_64|linux-aarch64) need_go=1 need_node=1 need_rust=1 ;;
    windows) need_go=1 need_node=1 need_rust=1 ;;
    android) need_go=1 need_buf=1 need_android=1 ;;
    *) echo "setup-build-host.sh: unknown part: $p (daemon, linux-x86_64, linux-aarch64, windows or android)" >&2; exit 2 ;;
  esac
done
if [[ ${#requested[@]} == 0 ]]; then need_go=1; need_node=1; need_buf=1; need_rust=1; need_android=1; fi
opt="$HOME/.local/opt"
mkdir -p "$opt/dl" "$HOME/.local/bin"
case "$(uname -m)" in
  x86_64|amd64) goarch=amd64 nodearch=x64 bufarch=x86_64 rustarch=x86_64 ;;
  aarch64|arm64) goarch=arm64 nodearch=arm64 bufarch=aarch64 rustarch=aarch64 ;;
  *) echo "setup-build-host.sh: unsupported machine $(uname -m)" >&2; exit 1 ;;
esac

fetch() { # fetch <url> <sha256> <file>: download into dl/ unless there, verify
  local f="$opt/dl/$3"
  [[ -f "$f" ]] || curl -fsSL -o "$f" "$1"
  echo "$2  $f" | sha256sum -c - >/dev/null || { echo "setup-build-host.sh: checksum of $3 does not match" >&2; rm -f "$f"; exit 1; }
}

# Go, the version daemon/go.mod asks for, checksum from go.dev's own listing.
if [[ "$need_go" == 1 ]]; then
gov="$(sed -n 's/^go \(.*\)$/\1/p' "$repo/daemon/go.mod" | head -1)"
if [[ "$("$HOME/.local/go/bin/go" env GOVERSION 2>/dev/null || true)" != "go$gov" ]]; then
  sum="$(curl -fsSL 'https://go.dev/dl/?mode=json&include=all' | GOV="go$gov" GOARCH_="$goarch" python3 -I -c '
import json, os, sys
for r in json.load(sys.stdin):
    if r["version"] == os.environ["GOV"]:
        for f in r["files"]:
            if f["os"] == "linux" and f["arch"] == os.environ["GOARCH_"] and f["kind"] == "archive":
                print(f["sha256"])')"
  [[ -n "$sum" ]] || { echo "setup-build-host.sh: go.dev lists no go$gov for linux/$goarch" >&2; exit 1; }
  fetch "https://go.dev/dl/go$gov.linux-$goarch.tar.gz" "$sum" "go$gov.linux-$goarch.tar.gz"
  rm -rf "$HOME/.local/go" && tar -xzf "$opt/dl/go$gov.linux-$goarch.tar.gz" -C "$HOME/.local"
  rm -f "$opt/dl/go$gov.linux-$goarch.tar.gz"
fi
fi

# Node 22 LTS (pinned) and pnpm through corepack, pinned too.
pnpmv=11.24.0
if [[ "$need_node" == 1 ]]; then
  nodev=22.24.0
  if [[ "$("$opt/node/bin/node" -v 2>/dev/null || true)" != "v$nodev" ]]; then
    case "$nodearch" in
      arm64) nodesum=2c80687029b236cb3db838be270e061391b6cee0bf32ac9aa303a3f15c405152 ;;
      *) nodesum=d97f6cf3dcda8aac8401ffc168b0e6b6debb387a10816752e40e4bc88de33fa2 ;;
    esac
    tarball="node-v$nodev-linux-$nodearch.tar.xz"
    fetch "https://nodejs.org/dist/v$nodev/$tarball" "$nodesum" "$tarball"
    rm -rf "$opt/node" && mkdir -p "$opt/node" && tar -xJf "$opt/dl/$tarball" -C "$opt/node" --strip-components=1
    rm -f "$opt/dl/$tarball"
  fi
  export PATH="$opt/node/bin:$HOME/.local/go/bin:$PATH"
  corepack enable --install-directory "$opt/node/bin" pnpm
  corepack prepare "pnpm@$pnpmv" --activate
fi

# buf (the proto check).
buf=1.75.0
if [[ "$need_buf" == 1 && ! -x "$opt/buf/bin/buf" ]]; then
  case "$bufarch" in
    aarch64) bufsum=0fe2cf43cff973e27a09219e611d98101cb22b0fee398f10f2be2256dd7f892e ;;
    *) bufsum=7168a06e29bd5eb8d1530848f242264f7a86b9b8af3b2e811570fbea0c929a30 ;;
  esac
  fetch "https://github.com/bufbuild/buf/releases/download/v$buf/buf-Linux-$bufarch.tar.gz" "$bufsum" "buf-$buf-$bufarch.tar.gz"
  rm -rf "$opt/buf" && mkdir -p "$opt/buf" && tar -xzf "$opt/dl/buf-$buf-$bufarch.tar.gz" -C "$opt/buf" --strip-components=1
  rm -f "$opt/dl/buf-$buf-$bufarch.tar.gz"
fi

# Rust for the desktop app (app/), through a pinned rustup, and the other tools its packages are built with (a clang for
# every target, Zig, the Debian libraries, makensis: app/packaging/tools.sh, about 1.2 GB in ~/.cache). The C compiler, cmake and
# pkg-config are the system's (docs/releases.md, "Build host"). The Rust version is pinned once, in release/rust-version,
# shared with the macOS job (app/packaging/macos/build.sh).
rust="$(cat "$repo/release/rust-version")" rustup=1.29.4
if [[ "$need_rust" == 1 && "$("$HOME/.cargo/bin/rustc" -V 2>/dev/null | cut -d' ' -f2)" != "$rust" ]]; then
  if [[ ! -x "$HOME/.cargo/bin/rustup" ]]; then
    case "$rustarch" in
      aarch64) rustsum=62688ed6e38d7331725d3d7d6029811188350be85d74f07f6edf22929a8a9125 ;;
      *) rustsum=dd881cd289f588cae10e098b675fe77e2dc66cba7246a2ef2381f33a0f363c13 ;;
    esac
    fetch "https://static.rust-lang.org/rustup/archive/$rustup/$rustarch-unknown-linux-gnu/rustup-init" "$rustsum" "rustup-init-$rustup-$rustarch"
    chmod +x "$opt/dl/rustup-init-$rustup-$rustarch"
    "$opt/dl/rustup-init-$rustup-$rustarch" -y --no-modify-path --profile minimal --default-toolchain none
    rm -f "$opt/dl/rustup-init-$rustup-$rustarch"
  fi
  "$HOME/.cargo/bin/rustup" toolchain install "$rust" --profile minimal --component clippy --component rustfmt
  "$HOME/.cargo/bin/rustup" default "$rust"
fi
if [[ "$need_rust" == 1 ]]; then
  for tool in cargo cargo-clippy cargo-fmt clippy-driver rustc rustfmt rustup; do ln -sf "$HOME/.cargo/bin/$tool" "$HOME/.local/bin/$tool"; done
  for tool in cc cmake pkg-config; do
    command -v "$tool" >/dev/null || echo "warning: $tool is not installed: the desktop app can't be built here (docs/releases.md, \"Build host\")" >&2
  done
  "$repo/app/packaging/tools.sh" >/dev/null
fi

# The Android toolchain: its own setup script (a JDK of this machine's arch, the SDK, Gradle).
if [[ "$need_android" == 1 ]]; then "$repo/android/scripts/setup.sh"; fi

# An idle Gradle daemon keeps gigabytes for 3 hours, and builds with other settings start their own beside it: close them
# after 10 minutes, in both Gradle homes the builds here use.
if [[ "$need_android" == 1 ]]; then
  for home in "$opt/gradle-home" "$HOME/.gradle"; do
    mkdir -p "$home"
    grep -qs '^org.gradle.daemon.idletimeout=' "$home/gradle.properties" || echo "org.gradle.daemon.idletimeout=600000" >> "$home/gradle.properties"
  done
fi

# On arm64 AGP's resource compiler (aapt2) is an x86-64 program: run it through box64 (installed by root, docs/releases.md).
# The jar is the one android/gradle/verification-metadata.xml pins, fetched from Google's Maven; the wrapper is named in the
# Gradle home's gradle.properties, which the Android scripts use (android/scripts/env.sh), so the check and the release both run it.
if [[ "$need_android" == 1 && "$(uname -m)" == aarch64 ]]; then
  if command -v box64 >/dev/null; then
    ver="$(sed -n 's/.*<component group="com.android.tools.build" name="aapt2" version="\([^"]*\)".*/\1/p' "$repo/android/gradle/verification-metadata.xml" | head -1)"
    sum="$(grep -A2 "<artifact name=\"aapt2-$ver-linux.jar\"" "$repo/android/gradle/verification-metadata.xml" | sed -n 's/.*<sha256 value="\([0-9a-f]*\)".*/\1/p')"
    [[ -n "$ver" && -n "$sum" ]] || { echo "setup-build-host.sh: no pinned aapt2 in android/gradle/verification-metadata.xml" >&2; exit 1; }
    fetch "https://dl.google.com/dl/android/maven2/com/android/tools/build/aapt2/$ver/aapt2-$ver-linux.jar" "$sum" "aapt2-$ver-linux.jar"
    rm -rf "$opt/aapt2" && mkdir -p "$opt/aapt2" && unzip -q "$opt/dl/aapt2-$ver-linux.jar" aapt2 -d "$opt/aapt2" && chmod +x "$opt/aapt2/aapt2"
    rm -f "$opt/dl/aapt2-$ver-linux.jar"
    # AGP wants a file named aapt2
    rm -rf "$opt/aapt2-box64" && mkdir -p "$opt/aapt2-box64"
    printf '#!/usr/bin/env bash\nexec box64 %s/aapt2/aapt2 "$@"\n' "$opt" > "$opt/aapt2-box64/aapt2"
    chmod +x "$opt/aapt2-box64/aapt2"
    mkdir -p "$opt/gradle-home"
    grep -v '^android.aapt2FromMavenOverride=' "$opt/gradle-home/gradle.properties" 2>/dev/null > "$opt/gradle-home/gradle.properties.new" || true
    echo "android.aapt2FromMavenOverride=$opt/aapt2-box64/aapt2" >> "$opt/gradle-home/gradle.properties.new"
    mv "$opt/gradle-home/gradle.properties.new" "$opt/gradle-home/gradle.properties"
    "$opt/aapt2-box64/aapt2" version
  else
    echo "warning: box64 is not installed: the Android build cannot run its x86-64 resource compiler here (docs/releases.md, \"Build host\")" >&2
  fi
fi

# PATH for the build user's login shell: what `release.sh --stage` and the check scripts look for.
mark="# agent-mesh build host"
# A login bash reads the first of .bash_profile, .bash_login and .profile that exists, so write to each that does (and .profile).
for f in "$HOME/.profile" "$HOME/.bash_profile" "$HOME/.bash_login"; do
  [[ "$f" == "$HOME/.profile" || -f "$f" ]] || continue
  if ! grep -qF "$mark" "$f" 2>/dev/null; then
    {
      echo "$mark"
      echo "export PATH=\"\$HOME/.local/opt/node/bin:\$HOME/.local/go/bin:\$HOME/.local/opt/buf/bin:\$HOME/.local/bin:\$PATH\""
    } >> "$f"
  fi
done
# On a GitHub runner the login-shell PATH above does not carry into later steps: hand the same folders to the job.
if [[ -n "${GITHUB_PATH:-}" ]]; then
  for d in "$opt/node/bin" "$HOME/.local/go/bin" "$opt/buf/bin" "$HOME/.cargo/bin" "$HOME/.local/bin" "$opt/jdk-21/bin"; do
    [[ -d "$d" ]] && echo "$d" >> "$GITHUB_PATH"
  done
fi
rmdir "$opt/dl" 2>/dev/null || true
done_line="setup-build-host.sh: done"
[[ "$need_go" == 1 ]] && done_line="$done_line (go $($HOME/.local/go/bin/go version | cut -d' ' -f3)"
[[ "$need_node" == 1 ]] && done_line="$done_line, node $($opt/node/bin/node -v), pnpm $($opt/node/bin/pnpm -v 2>/dev/null || echo '?')"
[[ "$need_rust" == 1 ]] && done_line="$done_line, rust $rust"
[[ "$need_go" == 1 || "$need_node" == 1 || "$need_rust" == 1 ]] && done_line="$done_line)"
echo "$done_line"
