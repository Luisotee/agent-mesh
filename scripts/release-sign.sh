#!/usr/bin/env bash
# The signing steps of a release, run on the machine that holds the keys (never on a build host), as released code under
# `mesh secret run` (docs/releases.md, "Signing with the stored secrets"). It never calls `mesh`: inside a secret run a
# `mesh` would fall back to the device token. The secret reaches it as a file whose path is in an environment variable.
#
#   MINISIGN_KEY=<key file>  scripts/release-sign.sh minisign OUT
#       signs OUT/SHA256SUMS (after checking every file it lists is there and matches) into OUT/SHA256SUMS.minisig
#   AGENT_MESH_ANDROID_SIGNING_FILE=<tar of android-release.p12 + android-keystore.password>  scripts/release-sign.sh android OUT VERSION
#   (or AGENT_MESH_ANDROID_KEYSTORE=<p12> with AGENT_MESH_ANDROID_KEYSTORE_PASSWORD or ..._PASSWORD_FILE)
#       signs OUT/agent-mesh_VERSION_android-unsigned.{apk,aab} into agent-mesh_VERSION_android.{apk,aab}, checks that the one
#       signer is the keystore's certificate, and removes the unsigned files
set -euo pipefail

mode="${1:-}" out="${2:-}" version="${3:-}"
[[ -d "$out" ]] || { echo "release-sign.sh: usage: release-sign.sh minisign OUT | android OUT VERSION" >&2; exit 2; }
out="$(cd "$out" && pwd)"

# A secret run gives a fresh HOME: the tools are in the real home's user-level installs.
real_home="$(getent passwd "$(id -u)" | cut -d: -f6)"
PATH="$PATH:$real_home/.local/bin:$real_home/.local/opt/jdk-21/bin"
opt="$real_home/.local/opt"

sha256_check() { if command -v sha256sum >/dev/null; then (cd "$out" && sha256sum -c SHA256SUMS >/dev/null); else (cd "$out" && shasum -a 256 -c SHA256SUMS >/dev/null); fi; }

case "$mode" in
  minisign)
    [[ -n "${MINISIGN_KEY:-}" && -f "$MINISIGN_KEY" ]] || { echo "release-sign.sh: MINISIGN_KEY is not a file" >&2; exit 1; }
    command -v minisign >/dev/null || { echo "release-sign.sh: minisign is not installed" >&2; exit 1; }
    [[ -s "$out/SHA256SUMS" ]] || { echo "release-sign.sh: $out/SHA256SUMS is missing" >&2; exit 1; }
    sha256_check || { echo "release-sign.sh: a file in SHA256SUMS does not match: not signing" >&2; exit 1; }
    rm -f "$out/SHA256SUMS.minisig"
    minisign -S -s "$MINISIGN_KEY" -m "$out/SHA256SUMS"
    echo "signed $out/SHA256SUMS.minisig"
    ;;
  android)
    [[ -n "$version" ]] || { echo "release-sign.sh: android needs OUT and VERSION" >&2; exit 2; }
    work="$(mktemp -d)"; trap 'rm -rf "$work"' EXIT
    store="${AGENT_MESH_ANDROID_KEYSTORE:-}" pw="${AGENT_MESH_ANDROID_KEYSTORE_PASSWORD:-}"
    if [[ -n "${AGENT_MESH_ANDROID_SIGNING_FILE:-}" ]]; then
      tar -xf "$AGENT_MESH_ANDROID_SIGNING_FILE" -C "$work" android-release.p12 android-keystore.password
      store="$work/android-release.p12"; pw="$(cat "$work/android-keystore.password")"
    elif [[ -n "${AGENT_MESH_ANDROID_KEYSTORE_PASSWORD_FILE:-}" ]]; then
      pw="$(cat "$AGENT_MESH_ANDROID_KEYSTORE_PASSWORD_FILE")"
    fi
    [[ -f "$store" && -n "$pw" ]] || { echo "release-sign.sh: no Android keystore and password given" >&2; exit 1; }
    alias_="${AGENT_MESH_ANDROID_KEY_ALIAS:-agent-mesh}"
    export AGENT_MESH_PW="$pw"
    sdk="${ANDROID_HOME:-$opt/android-sdk}"
    apksigner="$(ls -d "$sdk"/build-tools/*/apksigner 2>/dev/null | sort -V | tail -1)"
    [[ -n "$apksigner" ]] && command -v keytool >/dev/null && command -v jarsigner >/dev/null \
      || { echo "release-sign.sh: apksigner (Android SDK) or keytool/jarsigner (JDK) is missing: run android/scripts/setup.sh" >&2; exit 1; }
    apk_in="$out/agent-mesh_${version}_android-unsigned.apk" aab_in="$out/agent-mesh_${version}_android-unsigned.aab"
    [[ -f "$apk_in" && -f "$aab_in" ]] || { echo "release-sign.sh: the unsigned apk and aab for $version are not in $out" >&2; exit 1; }
    want="$(keytool -list -keystore "$store" -storetype PKCS12 -alias "$alias_" -storepass:env AGENT_MESH_PW \
      | sed -n 's/.*(SHA-256): //p' | tr -d ':' | tr 'A-F' 'a-f')"
    [[ -n "$want" ]] || { echo "release-sign.sh: the keystore has no certificate for alias $alias_" >&2; exit 1; }
    "$apksigner" sign --v4-signing-enabled false --ks "$store" --ks-key-alias "$alias_" --ks-pass env:AGENT_MESH_PW --key-pass env:AGENT_MESH_PW \
      --out "$out/agent-mesh_${version}_android.apk" "$apk_in"
    got="$("$apksigner" verify --print-certs "$out/agent-mesh_${version}_android.apk" 2>/dev/null \
      | sed -n 's/.*certificate SHA-256 digest: //p' | sort -u)"
    [[ "$got" == "$want" ]] || { echo "release-sign.sh: the APK is not signed by the release keystore's certificate" >&2; rm -f "$out/agent-mesh_${version}_android.apk"; exit 1; }
    echo "android: signed by $want"
    cp "$aab_in" "$out/agent-mesh_${version}_android.aab"
    jarsigner -keystore "$store" -storetype PKCS12 -storepass:env AGENT_MESH_PW -keypass:env AGENT_MESH_PW \
      -sigalg SHA256withRSA -digestalg SHA-256 "$out/agent-mesh_${version}_android.aab" "$alias_" >/dev/null
    got_aab="$(keytool -printcert -jarfile "$out/agent-mesh_${version}_android.aab" | sed -n 's/.*SHA256: //p' | tr -d ':' | tr 'A-F' 'a-f' | sort -u)"
    [[ "$got_aab" == "$want" ]] || { echo "release-sign.sh: the AAB is not signed by the release keystore's certificate" >&2; rm -f "$out/agent-mesh_${version}_android.aab"; exit 1; }
    echo "android bundle: signed by $want"
    rm -f "$apk_in" "$aab_in"
    ;;
  *) echo "release-sign.sh: usage: release-sign.sh minisign OUT | android OUT VERSION" >&2; exit 2 ;;
esac
