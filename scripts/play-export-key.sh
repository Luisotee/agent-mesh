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
for tool in java keytool; do
  command -v "$tool" >/dev/null || { echo "play-export-key.sh: $tool (JDK) is missing: run android/scripts/setup.sh" >&2; exit 1; }
done

umask 077
work="$(mktemp -d)"; trap 'rm -rf "$work"' EXIT
curl -fsSL --max-time 120 -o "$work/pepk.jar" https://www.gstatic.com/play-apps-publisher-rapid/signing-tool/prod/pepk.jar
echo "aaccc0774b240aa5304bdad2a49865e92f229ca73209ecb6eaafe75dc858e24e  $work/pepk.jar" | sha256sum -c - >/dev/null \
  || { echo "play-export-key.sh: pepk.jar is not the one this script was written against" >&2; exit 1; }

tar -xf "$AGENT_MESH_ANDROID_SIGNING_FILE" -C "$work" android-release.p12 android-keystore.password
alias_="${AGENT_MESH_ANDROID_KEY_ALIAS:-agent-mesh}"
# PEPK takes a password only as an argument (any process list shows it) or at a prompt. It gets a copy of the key under a
# password made for this run alone, in the private temp folder; the release password goes to keytool by variable name.
AGENT_MESH_PW="$(cat "$work/android-keystore.password")"
AGENT_MESH_ONCE="$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')"
export AGENT_MESH_PW AGENT_MESH_ONCE
keytool -importkeystore -noprompt \
  -srckeystore "$work/android-release.p12" -srcstoretype PKCS12 -srcalias "$alias_" -srcstorepass:env AGENT_MESH_PW -srckeypass:env AGENT_MESH_PW \
  -destkeystore "$work/once.p12" -deststoretype PKCS12 -deststorepass:env AGENT_MESH_ONCE -destkeypass:env AGENT_MESH_ONCE >/dev/null 2>&1 \
  || { echo "play-export-key.sh: could not copy the key out of the release keystore" >&2; exit 1; }
once="$AGENT_MESH_ONCE"
unset AGENT_MESH_PW AGENT_MESH_ONCE
rm -f "$work/android-release.p12" "$work/android-keystore.password" "$out/play-app-signing-key.zip"
java -jar "$work/pepk.jar" --keystore="$work/once.p12" --alias="$alias_" --keystore-pass="$once" --key-pass="$once" \
  --output="$out/play-app-signing-key.zip" --include-cert --rsa-aes-encryption --encryption-key-path="$here/play-encryption-public-key.pem"
echo "wrote $out/play-app-signing-key.zip"
