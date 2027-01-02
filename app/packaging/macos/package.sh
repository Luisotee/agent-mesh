#!/usr/bin/env bash
# Packs the macOS desktop app: agent-mesh.app (ad-hoc signed) inside agent-mesh-<version>-mac-<arch>.dmg.
#
#   app/packaging/macos/package.sh <built program> <version> <out dir>
#
# Runs on macOS (sips/iconutil/hdiutil/codesign). No Apple Developer account is involved, by decision: the
# signature is ad-hoc (`codesign -s -`), which Apple Silicon requires to run at all; the one-time Gatekeeper
# step on first download is documented in docs/install.md. The file name is the one updates.rs downloads.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
program="${1:?usage: package.sh <built program> <version> <out dir>}"
version="${2:?}"; version="${version#v}"
out="${3:?}"; mkdir -p "$out"; out="$(cd "$out" && pwd)"
case "$(uname -m)" in
  arm64) arch=arm64 ;;
  x86_64) arch=x64 ;;
  *) echo "package.sh: not a Mac (uname -m: $(uname -m))" >&2; exit 1 ;;
esac
[[ -x "$program" ]] || { echo "package.sh: $program is not an executable program" >&2; exit 1; }

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
app="$work/agent-mesh.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp "$program" "$app/Contents/MacOS/agent-mesh-app"
chmod 755 "$app/Contents/MacOS/agent-mesh-app"
sed "s/@VERSION@/$version/g" "$here/Info.plist.in" > "$app/Contents/Info.plist"

# The committed .icns (makeicon.py regenerates it from agent-mesh-desktop.svg): no icon tooling and no
# network fetch in a release build, so nothing unpinned runs between the compiler and codesign.
if [[ -f "$here/agent-mesh.icns" ]]; then
  cp "$here/agent-mesh.icns" "$app/Contents/Resources/agent-mesh.icns"
else
  iconset="$work/agent.iconset"; mkdir -p "$iconset"
  python3 -c 'import PIL' 2>/dev/null || python3 -m pip install --quiet --target "$work/pylib" pillow
  PYTHONPATH="$work/pylib${PYTHONPATH:+:$PYTHONPATH}" python3 "$here/makeicon.py" "$iconset"
  iconutil -c icns "$iconset" -o "$app/Contents/Resources/agent-mesh.icns"
fi

codesign --force --deep --sign - --identifier dev.agentmesh.desktop "$app"
codesign --verify --deep --strict "$app"

stage="$work/stage"; mkdir -p "$stage"
cp -R "$app" "$stage/agent-mesh.app"
ln -s /Applications "$stage/Applications"
dmg="$out/agent-mesh-$version-mac-$arch.dmg"
hdiutil create -volname "agent-mesh" -srcfolder "$stage" -ov -format UDZO "$dmg"
echo "$dmg"
