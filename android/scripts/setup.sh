#!/usr/bin/env bash
# Installs what the Android build needs under ~/.local/opt, no sudo, nothing global:
#   android-sdk/ (command-line tools, platform-tools, one platform, build-tools), jdk-21/ and gradle-<version>/ (only to
#   bootstrap the wrapper; the project builds with ./gradlew). Safe to re-run. Prints the env scripts/env.sh sets.
set -euo pipefail
OPT="${AGENT_MESH_OPT:-$HOME/.local/opt}"
SDK="$OPT/android-sdk"
CMDLINE_REV=16111833
CMDLINE_SHA1=e025545c62a8e64c7559119566a569fb1dec5f60
PLATFORM=android-37.2
BUILD_TOOLS=37.0.0
GRADLE_VERSION=9.9.2
case "$(uname -m)" in
  # The newer command-line tools' sdkmanager hands over to a native x86-64 `android` program; revision 19's is still the
  # Java one, which runs on an arm64 JDK (the packages it installs are the same).
  aarch64|arm64) CMDLINE_REV=13114758 CMDLINE_SHA1=5fdcc763663eefb86a5b8879697aa6088b041e70 ;;
esac
case "$(uname -m)" in
  aarch64|arm64) JDK_ARCH=aarch64; JDK_SHA256=8c72816a6b308842d5ed1f13e5826b69c567da4784f7238d7e800efa71fe54b1 ;;
  *) JDK_ARCH=x64; JDK_SHA256=bb8a93f9ae6e7a693b2b721e85dbeff26ae1a77447985a8d7afcdd9c7cf6222e ;;
esac
JDK_URL="https://github.com/adoptium/temurin21-binaries/releases/download/jdk-21.0.13.1%2B2/OpenJDK21U-jdk_${JDK_ARCH}_linux_hotspot_21.0.13.1_2.tar.gz"
JDK_DIR="$OPT/jdk-21"

mkdir -p "$SDK" "$OPT/dl"
# The build needs a JDK (javac compiles the generated protobuf Java); the machine may have only a JRE.
if [ ! -x "$JDK_DIR/bin/javac" ]; then
  tgz="$OPT/dl/$(basename "${JDK_URL//%2B/+}")"
  [ -f "$tgz" ] || curl -fL -o "$tgz" "$JDK_URL"
  echo "$JDK_SHA256  $tgz" | sha256sum -c -
  rm -rf "$JDK_DIR" && mkdir -p "$JDK_DIR" && tar -xzf "$tgz" -C "$JDK_DIR" --strip-components=1
  rm -f "$tgz"
fi
# sdkmanager runs on this JDK, not on whatever java the machine has.
export JAVA_HOME="$JDK_DIR" PATH="$JDK_DIR/bin:$PATH"
if [ ! -x "$SDK/cmdline-tools/latest/bin/sdkmanager" ]; then
  zip="$OPT/dl/commandlinetools-linux-${CMDLINE_REV}_latest.zip"
  [ -f "$zip" ] || curl -fL -o "$zip" "https://dl.google.com/android/repository/commandlinetools-linux-${CMDLINE_REV}_latest.zip"
  echo "$CMDLINE_SHA1  $zip" | sha1sum -c -
  rm -rf "$SDK/cmdline-tools" "$OPT/dl/cmdline-tools"
  unzip -q "$zip" -d "$OPT/dl"
  mkdir -p "$SDK/cmdline-tools"
  mv "$OPT/dl/cmdline-tools" "$SDK/cmdline-tools/latest"
  rm -f "$zip"
fi
yes | "$SDK/cmdline-tools/latest/bin/sdkmanager" --sdk_root="$SDK" --licenses >/dev/null || true
"$SDK/cmdline-tools/latest/bin/sdkmanager" --sdk_root="$SDK" "platform-tools" "platforms;$PLATFORM" "build-tools;$BUILD_TOOLS"

if [ ! -x "$OPT/gradle-$GRADLE_VERSION/bin/gradle" ]; then
  zip="$OPT/dl/gradle-$GRADLE_VERSION-bin.zip"
  [ -f "$zip" ] || curl -fL -o "$zip" "https://services.gradle.org/distributions/gradle-$GRADLE_VERSION-bin.zip"
  curl -fsSL "https://services.gradle.org/distributions/gradle-$GRADLE_VERSION-bin.zip.sha256" | awk -v f="$zip" '{print $1"  "f}' | sha256sum -c -
  unzip -q "$zip" -d "$OPT"
  rm -f "$zip"
fi
rmdir "$OPT/dl" 2>/dev/null || true
echo "JDK: $JDK_DIR"
echo "Android SDK: $SDK"
echo "Gradle: $OPT/gradle-$GRADLE_VERSION"
