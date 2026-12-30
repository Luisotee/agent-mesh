#!/usr/bin/env bash
# Builds and packs the desktop app for Linux and Windows. Runs on x86-64 and arm64 Linux, without sudo: every file can be made
# on either (what it needs: app/packaging/tools.sh, and Node and Go for the daemon in the Windows files).
#
#   app/scripts/package.sh [--version 1.2.3] [--out DIR] [linux-x86_64] [linux-aarch64] [windows]
#
# Without a system it makes all. `windows` is x64 and arm64: a zip each and one installer for both. The version defaults to
# release/VERSION, the out dir to ~/.cache/agent-mesh-app-release/packages. Nothing is signed or published: scripts/release.sh
# --apps calls this and does that. The file names are what crates/client/src/updates.rs looks for in a release, and what the
# Electron app did: its updater installs this app by them and by the latest*.yml files (docs/releases.md, "From the Electron app").
set -euo pipefail
umask 022
app="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo="$(cd "$app/.." && pwd)"
packaging="$app/packaging"
cargo="${CARGO:-$(command -v cargo || echo "$HOME/.cargo/bin/cargo")}"
version="$(cat "$repo/release/VERSION")"
export CARGO_TARGET_DIR="${AGENT_MESH_APP_RELEASE_TARGET:-$HOME/.cache/agent-mesh-app-release}"
out="$CARGO_TARGET_DIR/packages"
systems=()
while [ $# -gt 0 ]; do
  case "$1" in
    --version) version="${2#v}"; shift 2 ;;
    --out) mkdir -p "$2"; out="$(cd "$2" && pwd)"; shift 2 ;;
    linux-x86_64 | linux-aarch64 | windows) systems+=("$1"); shift ;;
    *) echo "usage: package.sh [--version V] [--out DIR] [linux-x86_64|linux-aarch64|windows]..." >&2; exit 2 ;;
  esac
done
[ ${#systems[@]} -gt 0 ] || systems=(linux-x86_64 linux-aarch64 windows)
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || { echo "package.sh: not a version: $version" >&2; exit 2; }
export AGENT_MESH_APP_VERSION="$version"
SOURCE_DATE_EPOCH="$(git -C "$repo" log -1 --format=%ct)"
export SOURCE_DATE_EPOCH
mkdir -p "$out" "$CARGO_TARGET_DIR"
tools="$("$packaging/tools.sh")"
work="$(mktemp -d "$CARGO_TARGET_DIR/package.XXXXXX")"
trap 'rm -rf "${work:?}"' EXIT

licences() { # licences TARGET FILE
  "$cargo" metadata --locked --format-version 1 --filter-platform "$1" --manifest-path "$app/Cargo.toml" | python3 -I "$packaging/notices.py" > "$2"
}

update_file() { # update_file YML FILE: what the Electron app's updater reads to find FILE (it checks the release's signature too)
  local sum size
  sum="$(sha512sum "$out/$2" | python3 -I -c 'import base64, sys; print(base64.b64encode(bytes.fromhex(sys.stdin.read().split()[0])).decode())')"
  size="$(stat -c %s "$out/$2")"
  cat > "$out/$1" <<YML
version: $version
files:
  - url: $2
    sha512: $sum
    size: $size
path: $2
sha512: $sum
releaseDate: '$(date -u -d "@$SOURCE_DATE_EPOCH" +%Y-%m-%dT%H:%M:%S.000Z)'
YML
}

pack_linux() { # pack_linux ARCH: the deb and the AppImage
  local arch="$1" program deb suffix root="$work/$1/deb" image="$work/$1/image" id=agent-mesh-desktop lib glibc
  case "$arch" in x86_64) deb=amd64 suffix="" ;; aarch64) deb=arm64 suffix=-arm64 ;; esac
  program="$("$packaging/build.sh" linux "$arch")"
  install -Dm755 "$program" "$root/usr/lib/$id/$id"
  install -Dm644 "$packaging/linux/$id.desktop" -t "$root/usr/share/applications"
  install -Dm644 "$packaging/linux/$id.svg" -t "$root/usr/share/icons/hicolor/scalable/apps"
  install -Dm644 "$repo/LICENSE" "$root/usr/share/doc/$id/copyright"
  licences "$arch-unknown-linux-gnu" "$root/usr/share/doc/$id/THIRD-PARTY.txt"
  cp -a "$root" "$image"

  install -Dm755 -t "$root/DEBIAN" "$packaging/linux/postinst" "$packaging/linux/postrm"
  glibc="$("$tools/llvm/bin/llvm-readelf" -V "$program" | grep -o 'GLIBC_2[.0-9]*' | sort -V | tail -1)"
  cat > "$root/DEBIAN/control" <<CONTROL
Package: $id
Version: ${version/-/\~}
Architecture: $deb
Maintainer: agent-mesh developers <agent-mesh@users.noreply.github.com>
Installed-Size: $(du -sk "$root/usr" | cut -f1)
Depends: libc6 (>= ${glibc#GLIBC_}), libgcc-s1, fontconfig-config, libxcb1, libxkbcommon0, libxkbcommon-x11-0
Recommends: desktop-file-utils, libegl-mesa0, libegl1, libgl1-mesa-dri, libvulkan1, libwayland-client0, libwayland-egl1, mesa-vulkan-drivers, pulseaudio-utils, xdg-utils
Conflicts: agent-mesh-app
Replaces: agent-mesh-app
Section: devel
Priority: optional
Homepage: https://github.com/Luisotee/agent-mesh
Description: agent-mesh desktop app
 Hand a change to the agent inside another repo.
CONTROL
  dpkg-deb --root-owner-group -Zxz --build "$root" "$out/${id}_${version}_$deb.deb" >&2

  # The libraries a desktop may lack: the program finds them in lib/ beside it (packaging/build.sh).
  mkdir -p "$image/usr/lib/$id/lib"
  for lib in libxkbcommon.so.0 libxkbcommon-x11.so.0 libxcb-xkb.so.1; do
    cp -L "$tools/sysroot-$arch/usr/lib/$arch-linux-gnu/$lib" "$image/usr/lib/$id/lib/"
  done
  ln -s "usr/lib/$id/$id" "$image/AppRun"
  ln -s "usr/share/applications/$id.desktop" "usr/share/icons/hicolor/scalable/apps/$id.svg" "$image/"
  ln -s "$id.svg" "$image/.DirIcon"
  "$tools/bin/mksquashfs" "$image" "$work/$arch/squashfs" -root-owned -noappend -comp zstd -Xcompression-level 19 -quiet -no-progress >&2
  cat "$tools/appimage-runtime-$arch" "$work/$arch/squashfs" > "$work/$arch/AppImage"
  chmod 755 "$work/$arch/AppImage"
  mv "$work/$arch/AppImage" "$out/agent-mesh-$version$suffix.AppImage"
  update_file "latest-linux$suffix.yml" "agent-mesh-$version$suffix.AppImage"
}

pack_windows() { # the two zips and the installer, with the daemon
  local arch daemon suffix target name program setup="agent-mesh-Setup-$version.exe" stamp=github.com/Luisotee/agent-mesh/daemon/internal/version
  DAEMON_LDFLAGS="-X $stamp.Version=v$version -X $stamp.Commit=$(git -C "$repo" rev-parse --short=12 HEAD) -X $stamp.CommitTime=$(git -C "$repo" log -1 --format=%cI)" \
    "$repo/app/packaging/daemon-resources.sh" "$work/daemons" >&2
  for arch in x86_64 aarch64; do
    case "$arch" in
      x86_64) daemon=x64 suffix="" target=x86_64-pc-windows-gnu ;;
      aarch64) daemon=arm64 suffix=-arm64 target=aarch64-pc-windows-gnullvm ;;
    esac
    program="$("$packaging/build.sh" windows "$arch")"
    name="agent-mesh-$version$suffix-win"
    mkdir -p "$work/$name"
    cp "$program" "$work/$name/agent-mesh.exe"
    cp -R "$work/daemons/$daemon" "$work/$name/daemon"
    cp "$repo/LICENSE" "$work/$name/LICENSE.txt"
    licences "$target" "$work/$name/THIRD-PARTY.txt"
    # Written anew: zipfile would leave an older one's place as it was if it failed half way.
    (cd "$work" && python3 -I -m zipfile -c "$name.zip" "$name/")
    mv "$work/$name.zip" "$out/$name.zip"
  done
  # installer.nsi names its icon relatively.
  (cd "$packaging/windows" && "$tools/bin/makensis" -V2 -NOCD -DVERSION="$version" -DNUMBERS="${version%%-*}.0" \
    -DX64="$work/agent-mesh-$version-win" -DARM64="$work/agent-mesh-$version-arm64-win" \
    -DOUT="$out/$setup" installer.nsi) >&2
  update_file latest.yml "$setup"
}

for system in "${systems[@]}"; do
  case "$system" in
    windows) pack_windows ;;
    linux-*) pack_linux "${system#linux-}" ;;
  esac
done
ls -l "$out" >&2
