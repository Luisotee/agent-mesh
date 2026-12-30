#!/usr/bin/env bash
# Exports the Android release key for Play App Signing ("Provide a copy of your app signing key"), so the app on Play
# carries the same certificate as the APK people install from GitHub. Google's PEPK tool encrypts the key with the
# public key the console gave for this app (play-encryption-public-key.pem beside this script, never an argument: the
# output can then be opened by Google alone). Run as released code under the stored secret (docs/releases.md):
#
#   mesh secret run release-android-signing -- <checkout>/scripts/play-export-key.sh OUT
#       writes OUT/play-app-signing-key.zip, to upload in the console
set -euo pipefail

out="${1:-}"
[[ -d "$out" ]] || { echo "play-export-key.sh: usage: play-export-key.sh OUT" >&2; exit 2; }
out="$(cd "$out" && pwd)"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
[[ -f "${AGENT_MESH_ANDROID_SIGNING_FILE:-}" ]] || { echo "play-export-key.sh: AGENT_MESH_ANDROID_SIGNING_FILE is not a file" >&2; exit 1; }

# A secret run gives a fresh HOME: the JDK is in the real home.
real_home="$(getent passwd "$(id -u)" | cut -d: -f6)"
PATH="$PATH:$real_home/.local/opt/jdk-21/bin"
command -v java >/dev/null || { echo "play-export-key.sh: java (JDK) is missing: run android/scripts/setup.sh" >&2; exit 1; }

work="$(mktemp -d)"; trap 'rm -rf "$work"' EXIT
curl -fsSL --max-time 120 -o "$work/pepk.jar" https://www.gstatic.com/play-apps-publisher-rapid/signing-tool/prod/pepk.jar
echo "aaccc0774b240aa5304bdad2a49865e92f229ca73209ecb6eaafe75dc858e24e  $work/pepk.jar" | sha256sum -c - >/dev/null \
  || { echo "play-export-key.sh: pepk.jar is not the one this script was written against" >&2; exit 1; }

tar -xf "$AGENT_MESH_ANDROID_SIGNING_FILE" -C "$work" android-release.p12 android-keystore.password
pw="$(cat "$work/android-keystore.password")"
rm -f "$out/play-app-signing-key.zip"
java -jar "$work/pepk.jar" --keystore="$work/android-release.p12" --alias="${AGENT_MESH_ANDROID_KEY_ALIAS:-agent-mesh}" \
  --keystore-pass="$pw" --key-pass="$pw" --output="$out/play-app-signing-key.zip" --include-cert --rsa-aes-encryption \
  --encryption-key-path="$here/play-encryption-public-key.pem"
echo "wrote $out/play-app-signing-key.zip"
