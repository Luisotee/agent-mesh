#!/usr/bin/env bash
# Builds and packs the app for Linux and Windows. Runs on x86-64 and arm64 Linux, without sudo: every file can be made on
# either (what it needs: app/packaging/tools.sh, Node and Go for the daemon in the Windows files).
#
#   app/scripts/package.sh [--version 1.2.3] [--out DIR] [linux-x86_64] [linux-aarch64] [windows-x86_64] [windows-aarch64]
#
# Without a system it makes the first three. The version defaults to desktop/package.json's, the out dir to
# ~/.cache/agent-mesh-app-release/packages. Nothing is signed or published, and scripts/release.sh doesn't call it: the app is
# installed beside today's desktop app as "agent-mesh Next" (docs/releases.md). crates/client/src/updates.rs
# looks for these file names in a release.
set -euo pipefail
umask 022
app="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo="$(cd "$app/.." && pwd)"
packaging="$app/packaging"
cargo="${CARGO:-$(command -v cargo || echo "$HOME/.cargo/bin/cargo")}"
version="$(sed -n 's/^  "version": "\(.*\)",$/\1/p' "$repo/desktop/package.json")"
export CARGO_TARGET_DIR="${AGENT_MESH_APP_RELEASE_TARGET:-$HOME/.cache/agent-mesh-app-release}"
out="$CARGO_TARGET_DIR/packages"
systems=()
while [ $# -gt 0 ]; do
  case "$1" in
    --version) version="${2#v}"; shift 2 ;;
    --out) mkdir -p "$2"; out="$(cd "$2" && pwd)"; shift 2 ;;
    linux-x86_64 | linux-aarch64 | windows-x86_64 | windows-aarch64) systems+=("$1"); shift ;;
    *) echo "usage: package.sh [--version V] [--out DIR] [linux-x86_64|linux-aarch64|windows-x86_64|windows-aarch64]..." >&2; exit 2 ;;
  esac
done
[ ${#systems[@]} -gt 0 ] || systems=(linux-x86_64 linux-aarch64 windows-x86_64)
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || { echo "package.sh: not a version: $version" >&2; exit 2; }
export AGENT_MESH_APP_VERSION="$version"
SOURCE_DATE_EPOCH="$(git -C "$repo" log -1 --format=%ct)"
export SOURCE_DATE_EPOCH
mkdir -p "$out"
tools="$("$packaging/tools.sh")"
work="$(mktemp -d "$CARGO_TARGET_DIR/package.XXXXXX")"
trap 'rm -rf "$work"' EXIT

licences() { # licences TARGET FILE
  "$cargo" metadata --locked --format-version 1 --filter-platform "$1" --manifest-path "$app/Cargo.toml" | python3 -I "$packaging/notices.py" > "$2"
}

pack_linux() { # pack_linux ARCH PROGRAM: the deb and the AppImage
  local arch="$1" program="$2" deb root="$work/deb" image="$work/image" id=dev.agentmesh.app lib glibc
  case "$arch" in x86_64) deb=amd64 ;; aarch64) deb=arm64 ;; esac
  rm -rf "$root" "$image"
  install -Dm755 "$program" "$root/usr/bin/agent-mesh-app"
  install -Dm644 "$packaging/linux/$id.desktop" -t "$root/usr/share/applications"
  install -Dm644 "$packaging/linux/$id.svg" -t "$root/usr/share/icons/hicolor/scalable/apps"
  install -Dm644 "$repo/LICENSE" "$root/usr/share/doc/agent-mesh-app/copyright"
  licences "$arch-unknown-linux-gnu" "$root/usr/share/doc/agent-mesh-app/THIRD-PARTY.txt"
  cp -a "$root" "$image"

  install -Dm644 "$packaging/linux/links.desktop" -t "$root/usr/share/agent-mesh-app"
  install -Dm755 -t "$root/DEBIAN" "$packaging/linux/postinst" "$packaging/linux/postrm"
  install -m644 -t "$root/DEBIAN" "$packaging/linux/triggers"
  glibc="$("$tools/llvm/bin/llvm-readelf" -V "$program" | grep -o 'GLIBC_2[.0-9]*' | sort -V | tail -1)"
  cat > "$root/DEBIAN/control" <<CONTROL
Package: agent-mesh-app
Version: ${version/-/\~}
Architecture: $deb
Maintainer: agent-mesh developers <agent-mesh@users.noreply.github.com>
Installed-Size: $(du -sk "$root/usr" | cut -f1)
Depends: libc6 (>= ${glibc#GLIBC_}), libgcc-s1, fontconfig-config, libxcb1, libxkbcommon0, libxkbcommon-x11-0
Recommends: desktop-file-utils, libegl1, libvulkan1, libwayland-client0, libwayland-egl1, mesa-vulkan-drivers, pulseaudio-utils, xdg-utils
Section: devel
Priority: optional
Homepage: https://github.com/Luisotee/agent-mesh
Description: agent-mesh Next, the coming desktop app of agent-mesh
 Hand a change to the agent inside another repo. It is installed beside the
 current app (agent-mesh-desktop), with its own settings.
CONTROL
  dpkg-deb --root-owner-group -Zxz --build "$root" "$out/agent-mesh-app_${version}_$deb.deb" >&2

  # The libraries a desktop may lack: the program finds them in ../lib/agent-mesh-app (packaging/build.sh).
  mkdir -p "$image/usr/lib/agent-mesh-app"
  for lib in libxkbcommon.so.0 libxkbcommon-x11.so.0 libxcb-xkb.so.1; do
    cp -L "$tools/sysroot-$arch/usr/lib/$arch-linux-gnu/$lib" "$image/usr/lib/agent-mesh-app/"
  done
  ln -s usr/bin/agent-mesh-app "$image/AppRun"
  ln -s "usr/share/applications/$id.desktop" "usr/share/icons/hicolor/scalable/apps/$id.svg" "$image/"
  ln -s "$id.svg" "$image/.DirIcon"
  "$tools/bin/mksquashfs" "$image" "$work/image.squashfs" -root-owned -noappend -comp zstd -Xcompression-level 19 -quiet -no-progress >&2
  cat "$tools/appimage-runtime-$arch" "$work/image.squashfs" > "$work/image.AppImage"
  chmod 755 "$work/image.AppImage"
  mv "$work/image.AppImage" "$out/agent-mesh-app-$version-$arch.AppImage"
}

daemons="" # built once, for both Windows systems
pack_windows() { # pack_windows ARCH PROGRAM: the zip and the installer, with the daemon
  local arch="$1" program="$2" daemon name="agent-mesh-app-$version-windows-$1" commit
  case "$arch" in x86_64) daemon=x64 ;; aarch64) daemon=arm64 ;; esac
  if [ -z "$daemons" ]; then
    commit="$(git -C "$repo" rev-parse --short=12 HEAD)"
    daemons="$work/daemons"
    DAEMON_LDFLAGS="-X github.com/Luisotee/agent-mesh/daemon/internal/version.Version=v$version -X github.com/Luisotee/agent-mesh/daemon/internal/version.Commit=$commit" \
      "$repo/desktop/scripts/daemon-resources.sh" "$daemons" >&2
  fi
  mkdir -p "$work/$name"
  cp "$program" "$work/$name/"
  cp -R "$daemons/$daemon" "$work/$name/daemon"
  cp "$repo/LICENSE" "$work/$name/LICENSE.txt"
  licences "$([ "$arch" = x86_64 ] && echo x86_64-pc-windows-gnu || echo aarch64-pc-windows-gnullvm)" "$work/$name/THIRD-PARTY.txt"
  rm -f "$out/$name.zip"
  (cd "$work" && python3 -I -m zipfile -c "$out/$name.zip" "$name/")
  "$tools/bin/makensis" -V2 -NOCD -DVERSION="$version" -DNUMBERS="${version%%-*}.0" -DSOURCE="$work/$name" \
    -DOUT="$out/agent-mesh-app-Setup-$version-$arch.exe" "$packaging/windows/installer.nsi" >&2
}

cd "$packaging/windows" # installer.nsi names its icon relatively
for system in "${systems[@]}"; do
  os="${system%%-*}" arch="${system#*-}"
  program="$("$packaging/build.sh" "$os" "$arch")"
  "pack_$os" "$arch" "$program"
done
ls -l "$out" >&2
