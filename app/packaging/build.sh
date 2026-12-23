#!/usr/bin/env bash
# Builds the app's release program for one system and prints its path. app/scripts/package.sh packs it.
#
#   app/packaging/build.sh linux|windows x86_64|aarch64
#
# The tools come from tools.sh; cargo runs through app/scripts/cargo.sh (one build at a time per machine; in the docker
# image on a machine without a C compiler). The target dir is separate from the developers' one. AGENT_MESH_APP_VERSION
# stamps the version.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
os="$1" arch="$2"
case "$os-$arch" in
  linux-*) target="$arch-unknown-linux-gnu" program=agent-mesh-app ;;
  windows-x86_64) target=x86_64-pc-windows-gnu program=agent-mesh-app.exe ;;
  windows-aarch64) target=aarch64-pc-windows-gnullvm program=agent-mesh-app.exe ;;
  *) echo "build.sh: no such system: $os $arch" >&2; exit 1 ;;
esac
tools="$("$here/tools.sh")"
export AGENT_MESH_APP_TOOLS="$tools" PATH="$tools/zig:$PATH"
export CARGO_TARGET_DIR="${AGENT_MESH_APP_RELEASE_TARGET:-$HOME/.cache/agent-mesh-app-release}"
export CARGO_BUILD_JOBS="${CARGO_BUILD_JOBS:-3}"
mkdir -p "$CARGO_TARGET_DIR"
rustup="$(command -v rustup || echo "$HOME/.cargo/bin/rustup")"
grep -qx "$target" <<< "$("$rustup" target list --installed)" || "$rustup" target add "$target" >&2

# Cargo's own config carries the settings, so they reach the build scripts in the docker image too.
config="$CARGO_TARGET_DIR/$target.toml"
if [ "$os" = linux ]; then
  sysroot="$tools/sysroot-$arch"
  # The AppImage has its libraries in ../lib/agent-mesh-app, which the deb doesn't: --disable-new-dtags makes theirs found there too.
  cat > "$config" <<TOML
[target.$target]
linker = "$tools/bin/$arch-linux-clang"
rustflags = ["-Clink-arg=-Wl,-rpath,\$ORIGIN/../lib/agent-mesh-app", "-Clink-arg=-Wl,--disable-new-dtags"]
[env]
CC_${target//-/_} = "$tools/bin/$arch-linux-clang"
CXX_${target//-/_} = "$tools/bin/$arch-linux-clang++"
AR_${target//-/_} = "$tools/llvm/bin/llvm-ar"
PKG_CONFIG_ALLOW_CROSS = "1"
PKG_CONFIG_SYSROOT_DIR_${target//-/_} = "$sysroot"
PKG_CONFIG_LIBDIR_${target//-/_} = "$sysroot/usr/lib/$arch-linux-gnu/pkgconfig:$sysroot/usr/share/pkgconfig"
TOML
else
  source "$here/gpui-shaders.sh"
  hlsl="$(gpui_shaders "$here/..")"
  if [ "$(sha256sum < "$hlsl" | cut -d' ' -f1)" != "$(cat "$here/windows/shaders/source.sha256")" ]; then
    echo "build.sh: GPUI's shaders changed: run app/packaging/windows/shaders.sh in WSL and commit the result" >&2
    exit 1
  fi
  mingw="$tools/llvm/bin/$arch-w64-mingw32"
  cat > "$config" <<TOML
[target.$target]
linker = "$mingw-clang"
rustflags = ["-Lnative=$tools/gcc-names-$arch", "-Ctarget-feature=+crt-static", "-Cdlltool=$mingw-dlltool"]
[env]
CC_${target//-/_} = "$mingw-clang"
CXX_${target//-/_} = "$mingw-clang++"
AR_${target//-/_} = "$mingw-ar"
RC_${target//-/_} = "$mingw-windres"
GPUI_SHADERS_DIR = "$here/windows/shaders"
TOML
fi
[ -z "${AGENT_MESH_APP_VERSION:-}" ] || echo "AGENT_MESH_APP_VERSION = \"$AGENT_MESH_APP_VERSION\"" >> "$config" # its last table is [env]
"$here/../scripts/cargo.sh" build --config "$config" --release --locked --target "$target" -p agent-mesh-app >&2
echo "$CARGO_TARGET_DIR/$target/release/$program"
