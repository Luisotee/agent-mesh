#!/usr/bin/env bash
# Builds and packs the macOS desktop app on a Mac (the release workflow's Mac jobs run this; the shell
# steps used to live in .github/workflows/macos-release.yml): the pinned Rust (release/rust-version) and
# Zig build the program, packaging/macos/package.sh packs and ad-hoc signs the .dmg, the .dmg is mounted
# and rehearsed (codesign, the updater's ditto swap), then the packed app is launched against a daemon
# on this Mac and photographed. Needs Go on PATH for that launch (./install.sh builds the daemon) and
# no cache is restored: cargo compiles this commit's sources from nothing, so what is signed afterwards
# is this commit's program.
#
#   app/packaging/macos/build.sh <dmg out dir> <picture and log dir>
set -euo pipefail
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
out="${1:?usage: build.sh <dmg out dir> <picture and log dir>}"
picture="${2:?usage: build.sh <dmg out dir> <picture and log dir>}"
mkdir -p "$out" "$picture"
out="$(cd "$out" && pwd)"; picture="$(cd "$picture" && pwd)"
cd "$repo"
case "$(uname -m)" in
  arm64) zig_arch=aarch64; zig_sha=3cc2bab367e185cdfb27501c4b30b1b0653c28d9f73df8dc91488e66ece5fa6b ;;
  x86_64) zig_arch=x86_64; zig_sha=375b6909fc1495d16fc2c7db9538f707456bfc3373b14ee83fdd3e22b3d43f7f ;;
  *) echo "build.sh: not a Mac (uname -m: $(uname -m))" >&2; exit 1 ;;
esac
command -v go >/dev/null || { echo "build.sh: Go is needed for the launch rehearsal (./install.sh): put it on PATH" >&2; exit 1; }

rustv="$(cat release/rust-version)"
command -v rustup >/dev/null || curl -fsSL https://sh.rustup.rs | sh -s -- -y --profile minimal --default-toolchain "$rustv"
export PATH="$HOME/.cargo/bin:$PATH"
rustup toolchain install "$rustv" --profile minimal --component rustfmt
rustup default "$rustv"
rustc --version; cargo --version

tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
curl -fsSL -o "$tmp/zig.tar.xz" "https://ziglang.org/download/0.15.2/zig-$zig_arch-macos-0.15.2.tar.xz"
echo "$zig_sha  $tmp/zig.tar.xz" | shasum -a 256 -c
tar -xf "$tmp/zig.tar.xz" -C "$tmp"
export PATH="$tmp/zig-$zig_arch-macos-0.15.2:$PATH"
zig version

version="$(cat release/VERSION)"
echo "version: $version"
AGENT_MESH_APP_VERSION="$version" cargo build --release --locked --manifest-path app/Cargo.toml -p agent-mesh-app
ls -la app/target/release/agent-mesh-app

# No icon tooling step: the .icns is committed (package.sh copies it), so nothing is fetched or
# installed between the compiler and codesign on either architecture.
bash app/packaging/macos/package.sh app/target/release/agent-mesh-app "$version" "$out"
ls -la "$out"

case "$(uname -m)" in arm64) arch=arm64 ;; *) arch=x64 ;; esac
dmg="$out/agent-mesh-$version-mac-$arch.dmg"
mount="$tmp/mnt"; mkdir -p "$mount"
hdiutil attach -nobrowse -readonly -noverify -mountpoint "$mount" "$dmg"
ls -la "$mount"
codesign --verify --deep --strict "$mount/agent-mesh.app"
codesign -dvv "$mount/agent-mesh.app" 2>&1 | head -n 20
plutil -p "$mount/agent-mesh.app/Contents/Info.plist" | head -n 40
ditto "$mount/agent-mesh.app" "$tmp/swapped.app"
test -x "$tmp/swapped.app/Contents/MacOS/agent-mesh-app" && echo "ditto swap copy: ok"
hdiutil detach "$mount"

# See the app: launch it against a daemon on this Mac and photograph the window.
export PATH="$HOME/.local/bin:$PATH"
/bin/bash ./install.sh
# launchd starts meshd at bootstrap, but its socket appears a moment later: mesh's default state
# dir is only offered when the socket is there, so wait for it instead of racing it.
for _ in $(seq 1 30); do
  [[ -S "$HOME/.local/state/agent-mesh-daemon/meshd.sock" ]] && break
  sleep 1
done
mesh hello | head -n 5
mkdir -p "$tmp/appdata"
# Through LaunchServices (open -n), so the app becomes the frontmost app: our menu bar shows and
# the traffic lights are coloured, as for a person opening it. Direct exec draws the window but
# leaves Finder frontmost (seen in an earlier run's screenshot).
if open -n --env AGENT_MESH_APP_DATA="$tmp/appdata" --env AGENT_MESH_APP_STATE="$HOME/.local/state/agent-mesh-daemon" "$tmp/swapped.app" 2>"$picture/open.log"; then
  echo "opened via LaunchServices"
else
  cat "$picture/open.log" || true
  AGENT_MESH_APP_DATA="$tmp/appdata" AGENT_MESH_APP_STATE="$HOME/.local/state/agent-mesh-daemon" \
    nohup "$tmp/swapped.app/Contents/MacOS/agent-mesh-app" >"$picture/app.log" 2>&1 &
fi
sleep 25
pgrep -x agent-mesh-app >/dev/null || { echo "app is not running after 25s:"; cat "$picture/app.log" 2>/dev/null || true; exit 1; }
echo "app still running after 25s"
screencapture -x "$picture/shot-full.png" || echo "screencapture failed (no window server?)"
ls -la "$picture"/*.png 2>/dev/null || true
killall agent-mesh-app 2>/dev/null || true
sleep 3
cat "$picture/app.log" 2>/dev/null || true
echo "built $dmg"
