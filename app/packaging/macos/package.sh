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

iconset="$work/agent.iconset"; mkdir -p "$iconset"
if command -v rsvg-convert >/dev/null; then
  for spec in "16 icon_16x16" "32 icon_16x16@2x" "32 icon_32x32" "64 icon_32x32@2x" \
              "128 icon_128x128" "256 icon_128x128@2x" "256 icon_256x256" "512 icon_256x256@2x" \
              "512 icon_512x512" "1024 icon_512x512@2x"; do
    set -- $spec
    rsvg-convert -w "$1" -h "$1" "$here/../linux/agent-mesh-desktop.svg" -o "$iconset/$2.png"
  done
else
  # Pillow into a temp folder, never the system python (PEP 668 refuses --user installs on recent Macs).
  python3 -c 'import PIL' 2>/dev/null || python3 -m pip install --quiet --target "$work/pylib" pillow
  PYTHONPATH="$work/pylib${PYTHONPATH:+:$PYTHONPATH}" python3 "$here/makeicon.py" "$iconset"
fi
iconutil -c icns "$iconset" -o "$app/Contents/Resources/agent-mesh.icns"

codesign --force --deep --sign - --identifier dev.agentmesh.desktop "$app"
codesign --verify --deep --strict "$app"

stage="$work/stage"; mkdir -p "$stage"
cp -R "$app" "$stage/agent-mesh.app"
ln -s /Applications "$stage/Applications"
dmg="$out/agent-mesh-$version-mac-$arch.dmg"
hdiutil create -volname "agent-mesh" -srcfolder "$stage" -ov -format UDZO "$dmg"
echo "$dmg"
