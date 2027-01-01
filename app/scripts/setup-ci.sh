#!/usr/bin/env bash
# What a fresh Ubuntu CI runner lacks to check the app: the headers GPUI's dependencies build against, and the
# toolchain. The same packages as the developers' image (the `agent-mesh-gpui` Dockerfile), without its test tools.
# The downloaded .deb files and Zig's archive stay in $SETUP_CI_CACHE, which CI keeps between runs: with them nothing is
# fetched from the Ubuntu mirror, and when they don't install the mirror is asked as without them.
set -euo pipefail

cache=${SETUP_CI_CACHE:-$(mktemp -d)}
debs=$cache/debs
mkdir -p "$cache"
packages=(build-essential clang mold cmake pkg-config
  libfontconfig-dev libwayland-dev libxkbcommon-x11-dev libxkbcommon-dev libx11-xcb-dev libxcb1-dev libssl-dev
  libzstd-dev libvulkan-dev libasound2-dev libxcb-shape0-dev libxcb-xfixes0-dev libxcb-render0-dev
  libxcb-randr0-dev libxcb-xkb-dev libxcb-cursor-dev)
apt=(apt-get -y --no-install-recommends -o Acquire::Retries=2 -o Acquire::http::Timeout=20 -o "Dir::Cache::archives=$debs/")

# download [limit]: the package lists and the .deb files, each step given up after its limit in seconds.
download() {
  sudo timeout "${1:-0}" "${apt[@]}" update && sudo timeout "${1:-0}" "${apt[@]}" install --download-only "${packages[@]}"
}

from_cache() {
  compgen -G "$debs/*.deb" >/dev/null || return 1
  sudo "${apt[@]}" install --no-download "$debs"/*.deb
}

if ! from_cache; then
  sudo dpkg --configure -a # whatever a failed install from the cache left half done
  sudo rm -rf "$debs"
  mkdir -p "$debs/partial"
  # A slow mirror is left after a minute for Ubuntu's main archive; the last try has no limit, so that slow is never red.
  if ! download 60; then
    echo "setup-ci.sh: the mirror failed or is slow: trying archive.ubuntu.com"
    for f in /etc/apt/apt-mirrors.txt /etc/apt/sources.list /etc/apt/sources.list.d/ubuntu.sources; do
      [ ! -f "$f" ] || sudo sed -i 's/azure\.archive\.ubuntu\.com/archive.ubuntu.com/g' "$f"
    done
    download 120 || download
  fi
  sudo "${apt[@]}" install --no-download "${packages[@]}"
  sudo rm -rf "$debs/partial" "$debs/lock" # apt's own, and not readable by the step that saves the cache
fi

rustup toolchain install stable --profile minimal --component rustfmt --component clippy
rustup default stable
# Zig, pinned and checked: it builds libghostty-vt, the terminal.
zig="zig-x86_64-linux-0.15.2"
sum="02aa270f183da276e5b5920b1dac44a63f1a49e55050ebde3aecc9eb82f93239  $cache/$zig.tar.xz"
if ! sha256sum -c <<<"$sum" >/dev/null 2>&1; then
  curl -sSfL --connect-timeout 20 --max-time 120 --retry 2 -o "$cache/$zig.tar.xz" "https://ziglang.org/download/0.15.2/$zig.tar.xz"
fi
sha256sum -c <<<"$sum"
sudo tar xJf "$cache/$zig.tar.xz" -C /opt
sudo ln -sf "/opt/$zig/zig" /usr/local/bin/zig
