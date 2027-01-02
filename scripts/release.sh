#!/usr/bin/env bash
# Builds agent-mesh's release archives locally (by hand: CI runs the checks, not the release): the daemon, the `mesh` CLI, the
# terminal host and the relay for linux and darwin (macOS), each on amd64 and arm64 (and all but the relay for windows/amd64 and
# windows/arm64, a zip each), with the share folder and the installer, checksums and (when asked) a detached minisign signature over SHA256SUMS.
# With --apps it also builds the apps into the same folder, all under the signed SHA256SUMS: the desktop's debs and AppImages,
# its Windows installer (x64 and arm64 in one) and two zips, with the update files the older app reads (app/scripts/package.sh), and
# the Android APK signed with the release keystore, and the app bundle (AAB) Play takes, signed with the same one. It publishes nothing: tags and GitHub Releases are the maintainer's.
#
#   scripts/release.sh --version v1.2.3 --out DIR [--sign-key ~/.config/agent-mesh-release/minisign.key] [--no-sign] [--allow-dirty]
#       [--apps --android-keystore FILE --android-password-file FILE] [--run ID | --macos-dir DIR]
#
# --github (the way a release is built now, docs/releases.md "Build on GitHub's runners") has GitHub's hosted
# runners build every file from the release commit (.github/workflows/release-build.yml); this machine only
# fetches, checks (scripts/release-github.sh), signs and verifies. --run ID names that workflow's run (with a
# local or --remote build it is the run the .dmgs are taken from, parts=macos as --macos-run used to be);
# --stage --part NAME builds one part into --out with no key, as a runner job does. The macOS .dmgs (--apps,
# without --github) still come only from that workflow: a successful run at exactly the release commit, found
# or started and waited for below. --macos-dir is a test-build convenience (with --no-sign or a stage build);
# a signed release refuses it, so it cannot be a way around the workflow.
#   scripts/release.sh --verify DIR [--pubkey release/minisign.pub]
#
# --remote HOST (a host of the knowledge store, `mesh ssh --host`) builds on that host instead of here, so a release does not
# fill this machine's memory: the host clones the pushed commit (never a copy of this tree), builds everything
# (`--stage`: no keys, Android left unsigned, no SHA256SUMS) as --remote-user (default: its login user), and the files
# come back here, where the Android signing and the SHA256SUMS signature are made. --sign-secret NAME
# and --android-secret NAME sign through `mesh secret run` with stored secrets (scripts/release-sign.sh, docs/releases.md)
# instead of key files. No key ever reaches the build host.
#
# A release is built from a clean, tagged commit: a dirty tree is refused unless --allow-dirty, and a HEAD that
# is not the version's tag is warned about. --no-sign is for a local test build; a real release is signed, and
# the installer verifies the signature against a public key pinned in the repo or given by the user.
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
module="github.com/Luisotee/agent-mesh/daemon"
tags="ts_omit_logtail,ts_omit_peerapiserver"
version="" out="dist" sign_key="" no_sign=0 allow_dirty=0 verify_dir="" pubkey="${AGENT_MESH_MINISIGN_PUB:-}"
apps=0 android_keystore="${AGENT_MESH_ANDROID_KEYSTORE:-}" android_pw_file=""
remote="" remote_user="" stage_only=0 sign_secret="" android_secret="" macos_dir="" github=0 part="" github_run_id=""

usage() {
  sed -n '2,31p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
  exit "${1:-2}"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --version) version="$2"; shift 2 ;;
    --out) out="$2"; shift 2 ;;
    --sign-key) sign_key="$2"; shift 2 ;;
    --no-sign) no_sign=1; shift ;;
    --allow-dirty) allow_dirty=1; shift ;;
    --pubkey) pubkey="$2"; shift 2 ;;
    --verify) verify_dir="$2"; shift 2 ;;
    --apps) apps=1; shift ;;
    --macos-dir) macos_dir="$2"; shift 2 ;;
    --github) github=1; shift ;;
    --run) github_run_id="$2"; shift 2 ;;
    --macos-run) github_run_id="$2"; shift 2 ;; # the old name for --run, kept accepted
    --part) part="$2"; shift 2 ;;
    --android-keystore) android_keystore="$2"; shift 2 ;;
    --android-password-file) android_pw_file="$2"; shift 2 ;;
    --remote) remote="$2"; shift 2 ;;
    --remote-user) remote_user="$2"; shift 2 ;;
    --stage) stage_only=1; shift ;;
    --sign-secret) sign_secret="$2"; shift 2 ;;
    --android-secret) android_secret="$2"; shift 2 ;;
    -h|--help) usage 0 ;;
    *) echo "release.sh: unknown argument: $1" >&2; usage 2 ;;
  esac
done

sha256() { # sha256 <file...>: the checksum, the same format sha256sum -c reads
  if command -v sha256sum >/dev/null; then sha256sum "$@"; else shasum -a 256 "$@"; fi
}
check_sums() { # check_sums <dir>: verify SHA256SUMS there
  local dir="$1" tool
  if command -v sha256sum >/dev/null; then tool=sha256sum; else tool="shasum -a 256"; fi
  (cd "$dir" && $tool -c SHA256SUMS)
}
find_go() {
  if command -v go >/dev/null; then command -v go
  elif [[ -x "$HOME/.local/go/bin/go" ]]; then echo "$HOME/.local/go/bin/go"
  else return 1; fi
}
host_arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo amd64 ;;
    aarch64|arm64) echo arm64 ;;
    *) echo "" ;;
  esac
}
# The GitHub fetch: github_parts (dispatch/find the release-build.yml run, wait, fetch, checks 1-4) and
# part_files (each part's exact file names). Sourced, not run: its functions use this script's globals.
# shellcheck source=release-github.sh
source "$repo/scripts/release-github.sh"

verify() {
  local dir="$1" arch
  [[ -f "$dir/SHA256SUMS" ]] || { echo "release.sh: $dir/SHA256SUMS is missing" >&2; exit 1; }
  check_sums "$dir" || { echo "release.sh: a checksum does not match (corrupted or tampered archive)" >&2; exit 1; }
  local n os v f
  for os in linux darwin; do
    n=$(find "$dir" -maxdepth 1 -name "agent-mesh_*_${os}_*.tar.gz" | wc -l)
    [[ "$n" == 2 ]] || { echo "release.sh: expected two $os archives, found $n" >&2; exit 1; }
  done
  # A release with the apps has all of them: without a latest*.yml the Electron apps up to v0.6.15 never find this one.
  if [[ -n "$(find "$dir" -maxdepth 1 \( -name 'agent-mesh-*' -o -name 'agent-mesh_*_android*' -o -name 'latest*.yml' \) -print -quit)" ]]; then
    v="$(basename "$(find "$dir" -maxdepth 1 -name 'agent-mesh_*_linux_amd64.tar.gz' | head -1)" _linux_amd64.tar.gz)"; v="${v#agent-mesh_v}"
    for f in "agent-mesh-desktop_${v}_amd64.deb" "agent-mesh-desktop_${v}_arm64.deb" "agent-mesh-$v.AppImage" "agent-mesh-$v-arm64.AppImage" \
      "agent-mesh-Setup-$v.exe" "agent-mesh-$v-win.zip" "agent-mesh-$v-arm64-win.zip" latest.yml latest-linux.yml latest-linux-arm64.yml \
      "agent-mesh_v${v}_android.apk" "agent-mesh_v${v}_android.aab" \
      agent-mesh-android.apk agent-mesh-windows-setup.exe agent-mesh-linux-amd64.deb agent-mesh-linux-amd64.AppImage; do
      [[ -f "$dir/$f" ]] || { echo "release.sh: the release has apps, but no $f" >&2; exit 1; }
    done
    # A release that lists a macOS .dmg has both, under their stable website names too.
    if awk '{ sub(/^\*/, "", $2) } $2 ~ /-mac-(arm64|x64)\.dmg$/ { found = 1 } END { exit !found }' "$dir/SHA256SUMS"; then
      for f in "agent-mesh-$v-mac-arm64.dmg" "agent-mesh-$v-mac-x64.dmg" agent-mesh-macos-arm64.dmg agent-mesh-macos-x64.dmg; do
        [[ -f "$dir/$f" ]] || { echo "release.sh: the release lists macOS .dmgs, but no $f" >&2; exit 1; }
      done
    fi
  fi
  # Every file is under the signature: what the list leaves out is not part of the release.
  for f in "$dir"/*; do
    f="${f##*/}"
    [[ "$f" == SHA256SUMS* ]] || awk -v f="$f" '{ sub(/^\*/, "", $2) } $2 == f { found = 1 } END { exit !found }' "$dir/SHA256SUMS" \
      || { echo "release.sh: $f is not in SHA256SUMS" >&2; exit 1; }
  done
  if [[ -f "$dir/SHA256SUMS.minisig" ]]; then
    [[ -n "$pubkey" ]] || { echo "release.sh: SHA256SUMS.minisig is there but no pinned public key: pass --pubkey (a .pub beside the archive is not a pin)" >&2; exit 1; }
    command -v minisign >/dev/null || { echo "release.sh: minisign is needed to verify the signature (install it, or verify SHA256SUMS elsewhere)" >&2; exit 1; }
    minisign -Vm "$dir/SHA256SUMS" -p "$pubkey" || { echo "release.sh: the signature does not verify against $pubkey" >&2; exit 1; }
    echo "signature: ok against $pubkey"
  else
    echo "warning: SHA256SUMS has no .minisig: checksums only, not an authentic release" >&2
  fi
  arch="$(host_arch)"
  local tgz hostos
  case "$(uname -s)" in Darwin) hostos=darwin ;; *) hostos=linux ;; esac
  tgz=$(find "$dir" -maxdepth 1 -name "agent-mesh_*_${hostos}_${arch}.tar.gz" | head -1)
  if [[ -n "$arch" && -n "$tgz" ]]; then
    local tmp; tmp=$(mktemp -d); trap 'rm -rf "$tmp"' RETURN
    tar -xzf "$tgz" -C "$tmp"
    local bin; bin=$(find "$tmp" -maxdepth 3 -path '*/bin/mesh' -type f | head -1)
    [[ -n "$bin" ]] || { echo "release.sh: $tgz has no bin/mesh" >&2; exit 1; }
    local got; got=$("$bin" version); got="${got%% (*}" # the commit and its time follow the version, in brackets
    local want; want=$(basename "$tgz"); want="${want#agent-mesh_}"; want="${want%%_${hostos}_*}"
    [[ "$got" == "mesh $want" ]] || { echo "release.sh: the archive says '$got', its name says 'mesh $want'" >&2; exit 1; }
    echo "smoke: $got ($arch)"
  fi
  echo "verified $dir"
}

if [[ -n "$verify_dir" ]]; then
  verify "$verify_dir"
  exit 0
fi

[[ -n "$version" ]] || { echo "release.sh: --version vX.Y.Z is required (tags are the maintainer's)" >&2; exit 2; }
if ! [[ "$version" =~ ^v?[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$ ]]; then
  echo "release.sh: version $version: use a tag like v1.2.3 or 1.2.3-rc1" >&2; exit 2
fi
case "$part" in
  ""|daemon|linux-x86_64|linux-aarch64|windows|android|macos-arm64|macos-x64) ;;
  *) echo "release.sh: --part $part: use daemon, linux-x86_64, linux-aarch64, windows, android, macos-arm64 or macos-x64" >&2; exit 2 ;;
esac
if [[ -n "$part" && "$stage_only" == 0 ]]; then
  echo "release.sh: --part builds one part into --out with no key (a runner job does this): give --stage" >&2; exit 2
fi
if [[ "$github" == 1 && -n "$remote" ]]; then
  echo "release.sh: --github and --remote are two ways to build the whole release: give one (the fallback for --github is a whole --remote or local build)" >&2; exit 2
fi
if [[ "$github" == 1 && "$stage_only" == 1 ]]; then
  echo "release.sh: --github fetches the parts a runner built and signs here: it is not a --stage build" >&2; exit 2
fi
if [[ "$github" == 1 && -n "$part" ]]; then
  echo "release.sh: --github fetches the whole release (or the daemon alone without --apps): --part is for a --stage build" >&2; exit 2
fi
if [[ "$github" == 1 && -n "$macos_dir" ]]; then
  echo "release.sh: --github takes the .dmgs from the workflow too: --macos-dir would bypass it" >&2; exit 2
fi
if [[ -n "$(git -C "$repo" status --porcelain)" && "$allow_dirty" == 0 ]]; then
  echo "release.sh: the tree is dirty: commit or set aside the changes, or pass --allow-dirty for a test build" >&2; exit 1
fi
if tag=$(git -C "$repo" describe --tags --exact-match HEAD 2>/dev/null) && [[ "$tag" != "$version" ]]; then
  echo "warning: HEAD is tagged $tag, not $version" >&2
elif [[ -z "${tag:-}" ]]; then
  echo "warning: HEAD has no tag: a real release is built from the version's tag" >&2
fi
go_bin="$(find_go)" || { echo "release.sh: needs Go (go on PATH, or ~/.local/go/bin/go)" >&2; exit 1; }
if [[ "$stage_only" == 1 ]]; then
  no_sign=1 # a stage build (on a build host) holds no key: the caller signs
elif [[ "$no_sign" == 1 ]]; then
  echo "warning: --no-sign: this is a test build, not a release" >&2
elif [[ -n "$sign_secret" ]]; then
  command -v mesh >/dev/null || { echo "release.sh: --sign-secret needs mesh on PATH" >&2; exit 1; }
else
  [[ -n "$sign_key" ]] || { echo "release.sh: --sign-key <minisign key> is required for a release (or --no-sign for a test build)" >&2; exit 1; }
  command -v minisign >/dev/null || {
    echo "release.sh: signing needs minisign (install it, or pass --no-sign for a test build)" >&2; exit 1
  }
fi

if [[ "$apps" == 1 ]]; then
  # The apps carry the archives' version: the desktop's is release/VERSION, Android shows its versionName.
  plain="${version#v}"
  repo_v="$(cat "$repo/release/VERSION")"
  android_v="$(sed -n 's/^ *versionName = "\(.*\)"$/\1/p' "$repo/android/app/build.gradle.kts" | head -1)"
  [[ "$repo_v" == "$plain" ]] || { echo "release.sh: release/VERSION is $repo_v, not $plain" >&2; exit 1; }
  [[ "$android_v" == "$plain" ]] || { echo "release.sh: android/app/build.gradle.kts versionName is $android_v, not $plain" >&2; exit 1; }
  # pnpm builds the web client in the daemon archives and the Windows files; the Linux desktop and Android parts need none.
  command -v pnpm >/dev/null || [[ -n "$remote" || "$github" == 1 || "$part" == linux-* || "$part" == android || "$part" == macos-* ]] || { echo "release.sh: --apps needs pnpm (the web client in the Windows files)" >&2; exit 1; }
fi
# The keystore is only needed when this run signs Android: a --no-sign test build from --remote/--github leaves the pair unsigned.
if [[ "$apps" == 1 && "$stage_only" == 0 && -z "$android_secret" && ( "$no_sign" == 0 || ( -z "$remote" && "$github" == 0 ) ) ]]; then
  [[ -n "$android_keystore" && -f "$android_keystore" ]] || {
    echo "release.sh: --apps needs the Android release keystore: --android-keystore FILE (or AGENT_MESH_ANDROID_KEYSTORE)" >&2; exit 1
  }
  if [[ -n "$android_pw_file" ]]; then
    [[ -f "$android_pw_file" ]] || { echo "release.sh: $android_pw_file is not a file" >&2; exit 1; }
    AGENT_MESH_ANDROID_KEYSTORE_PASSWORD="$(cat "$android_pw_file")"
  fi
  [[ -n "${AGENT_MESH_ANDROID_KEYSTORE_PASSWORD:-}" ]] || {
    echo "release.sh: the keystore's password: --android-password-file FILE (or AGENT_MESH_ANDROID_KEYSTORE_PASSWORD)" >&2; exit 1
  }
  export AGENT_MESH_ANDROID_KEYSTORE_PASSWORD
  android_keystore="$(cd "$(dirname "$android_keystore")" && pwd)/$(basename "$android_keystore")"
fi
if [[ "$apps" == 1 && "$stage_only" == 0 && -n "$android_secret" ]]; then
  [[ -n "$remote" || "$github" == 1 ]] || { echo "release.sh: --android-secret signs what a --remote or --github build brings back: give one of them too (a local build signs with --android-keystore)" >&2; exit 1; }
  command -v mesh >/dev/null || { echo "release.sh: --android-secret needs mesh on PATH" >&2; exit 1; }
fi

# A release has its notes for the apps and every text in every language it offers (docs/languages.md, docs/releases.md);
# a test build does not wait for them.
if [[ "$no_sign" == 0 ]]; then
  notes_file="$repo/daemon/share/notes/${version#v}.md"
  [[ -f "$notes_file" ]] || { echo "release.sh: $notes_file is missing: write this release's notes, run scripts/notes.py, commit, then release" >&2; exit 1; }
  python3 "$repo/scripts/notes.py" --check >&2 || { echo "release.sh: shared/notes/notes.json is out of date: run scripts/notes.py and commit, then release" >&2; exit 1; }
  python3 "$repo/scripts/lang.py" missing >&2 || { echo "release.sh: translations are missing: scripts/lang.py translate all, commit, then release" >&2; exit 1; }
fi

mkdir -p "$out"
out="$(cd "$out" && pwd)"
commit="$(git -C "$repo" rev-parse --short=12 HEAD 2>/dev/null || true)"
ctime="$(git -C "$repo" log -1 --format=%cI HEAD 2>/dev/null || true)"
ldflags="-s -w -X ${module}/internal/version.Version=${version} -X ${module}/internal/version.Commit=${commit} -X ${module}/internal/version.CommitTime=${ctime}"
# The web client (web/dist-web) goes beside bin/ and share/ in every archive: meshd serves it from <lib>/web.
# A --remote build gets the archives, the desktop app and the unsigned Android files from the build host.
targets=(linux_amd64 linux_arm64 darwin_amd64 darwin_arm64) win_archs=(amd64 arm64)
# A --remote or --github build gets the archives from the host or the runners; a --stage --part build makes only its part.
if [[ -n "$remote" || "$github" == 1 || ( -n "$part" && "$part" != daemon ) ]]; then targets=() win_archs=(); fi
web=""
if [[ -z "$remote" && "$github" == 0 && ( -z "$part" || "$part" == daemon ) ]]; then web="$("$repo/web/scripts/build-web.sh")"; fi
for target in ${targets[@]+"${targets[@]}"}; do
  goos="${target%_*}" arch="${target#*_}"
  name="agent-mesh_${version}_${target}"
  stage="$out/$name"
  rm -rf "$stage" "$out/$name.tar.gz"
  mkdir -p "$stage/bin"
  echo "building $name..."
  (cd "$repo/daemon" && env CGO_ENABLED=0 GOOS="$goos" GOARCH="$arch" "$go_bin" build -trimpath -buildvcs=false -tags "$tags" \
    -ldflags "$ldflags" -o "$stage/bin/" ./cmd/meshd ./cmd/mesh ./cmd/mesh-term ./cmd/mesh-relay)
  cp -R "$repo/daemon/share" "$stage/share"
  cp -R "$web" "$stage/web"
  cp -R "$repo/daemon/packaging" "$stage/packaging"
  cp -R "$repo/rules" "$stage/rules"
  cp "$repo/install.sh" "$stage/install.sh"
  cp "$repo/scripts/install-release.sh" "$stage/install-release.sh"
  [[ ! -f "$repo/release/minisign.pub" ]] || cp "$repo/release/minisign.pub" "$stage/minisign.pub"
  cp "$repo/README.md" "$repo/LICENSE" "$stage/"
  tar -czf "$out/$name.tar.gz" -C "$out" "$name"
  rm -rf "$stage"
done
# Windows: meshd and mesh-term are GUI-subsystem programs (no console window at logon: the logon task starts them),
# mesh is a console one. The installer (`mesh service install`, the desktop app's installer) sets it up; no relay here.
for arch in ${win_archs[@]+"${win_archs[@]}"}; do
  name="agent-mesh_${version}_windows_${arch}"
  stage="$out/$name"
  rm -rf "$stage" "$out/$name.zip"
  mkdir -p "$stage/bin"
  echo "building $name..."
  (cd "$repo/daemon" && env CGO_ENABLED=0 GOOS=windows GOARCH="$arch" "$go_bin" build -trimpath -buildvcs=false -tags "$tags" \
    -ldflags "$ldflags -H windowsgui" -o "$stage/bin/" ./cmd/meshd ./cmd/mesh-term \
    && env CGO_ENABLED=0 GOOS=windows GOARCH="$arch" "$go_bin" build -trimpath -buildvcs=false -tags "$tags" \
    -ldflags "$ldflags" -o "$stage/bin/" ./cmd/mesh)
  cp -R "$repo/daemon/share" "$stage/share"
  cp -R "$web" "$stage/web"
  cp -R "$repo/rules" "$stage/rules"
  [[ ! -f "$repo/release/minisign.pub" ]] || cp "$repo/release/minisign.pub" "$stage/minisign.pub"
  cp "$repo/README.md" "$repo/LICENSE" "$stage/"
  (cd "$out" && python3 -m zipfile -c "$name.zip" "$name")
  rm -rf "$stage"
done
# Every file a release ships goes under SHA256SUMS, apps included: one signature vouches for all of them.
app_assets=()
take() { # take <file>: copy a built app file into $out
  cp -f "$1" "$out/"
  app_assets+=("$(basename "$1")")
}
# remote_build: build everything on the build host, from a clean clone of the pushed commit, and
# bring the files back into $out. The host runs this same script with --stage (no keys, Android unsigned, no SHA256SUMS).
# The run sits in a fixed folder per version and commit, detached from the connection: running the same command again
# re-attaches to a build still going, or fetches a finished one.
ruser_cmd() { # the command on the build host, as the build user when --remote-user is given
  if [[ -n "$remote_user" ]]; then printf 'sudo -n -u %q -H bash -lc %q' "$remote_user" "$1"; else printf 'bash -lc %q' "$1"; fi
}
rsh() { mesh ssh --host "$remote" -- "$(ruser_cmd "$1")"; } # rsh <script>: run it on the host
remote_build() {
  command -v mesh >/dev/null || { echo "release.sh: --remote needs mesh on PATH" >&2; exit 1; }
  local full origin
  full="$(git -C "$repo" rev-parse HEAD)"
  git -C "$repo" fetch -q origin 2>/dev/null || true
  [[ -n "$(git -C "$repo" branch -r --contains "$full" 2>/dev/null)" ]] \
    || { echo "release.sh: --remote builds the pushed commit: $full is on no remote branch, push it first" >&2; exit 1; }
  origin="$(git -C "$repo" remote get-url origin)"
  [[ "$origin" =~ ^https://github\.com/[A-Za-z0-9._/-]+$ ]] || { echo "release.sh: --remote clones origin ($origin): it must be a public https GitHub URL" >&2; exit 1; }
  run="agent-mesh-release/${version}-${full:0:12}" # global: remote_cleanup needs it
  local flags="--version $version --out ~/$run/out --stage"
  [[ "$apps" == 0 ]] || flags="$flags --apps"
  echo "remote build on $remote: $run"
  rsh "set -euo pipefail; mkdir -p ~/$run; cd ~/agent-mesh-release
    [ -d repo.git ] || git clone --quiet --mirror '$origin' repo.git
    git -C repo.git fetch --quiet --prune origin
    if [ ! -f ~/$run/started ]; then
      rm -rf ~/$run/src ~/$run/out ~/$run/tmp ~/$run/rc ~/$run/log
      git -C repo.git worktree prune
      git -C repo.git worktree add --quiet --detach ~/$run/src $full
      mkdir -p ~/$run/out ~/$run/tmp
      date +%s > ~/$run/started
      setsid nohup bash -lc 'echo \$\$ > ~/$run/pid; export TMPDIR=~/$run/tmp GOTMPDIR=~/$run/tmp TEMP=~/$run/tmp TMP=~/$run/tmp; cd ~/$run/src && scripts/release.sh $flags --allow-dirty; echo \$? > ~/$run/rc' > ~/$run/log 2>&1 < /dev/null &
    fi"
  local off=0 chunk rc lost=0 prc
  chunk="$(mktemp)"
  while :; do
    prc=0
    rsh "if [ -f ~/$run/rc ]; then echo \"DONE \$(cat ~/$run/rc)\"; elif [ -f ~/$run/pid ] && ! kill -0 \$(cat ~/$run/pid) 2>/dev/null; then echo DEAD; else echo RUNNING; fi; tail -c +$((off + 1)) ~/$run/log" > "$chunk" 2> "$chunk.err" || prc=$?
    if (( prc != 0 )); then
      # A lost connection is not the end of the build, which goes on there detached: try again (the log tail is
      # re-read from the same offset), and only fail after a run of losses in a row. A failure that is not a lost
      # connection (an unknown host, a refused guard, a host key that no longer matches, a remote error) fails at
      # once, with ssh's own words: retrying it ten times would only bury the real cause. ssh says nothing when
      # its server-alive probes time out, which is why an empty stderr at ssh's own exit code retries too.
      if ! grep -Eiq 'connection|timed out|kex_exchange|not responding|reset by peer|network is unreachable|no route to host' "$chunk.err" && ! { (( prc == 255 )) && [[ ! -s "$chunk.err" ]]; }; then
        echo "release.sh: polling $remote failed: $(cat "$chunk.err")" >&2
        rm -f "$chunk" "$chunk.err"
        exit 1
      fi
      lost=$((lost + 1))
      cat "$chunk.err" >&2
      rm -f "$chunk"
      if (( lost >= 10 )); then
        echo "release.sh: lost the connection to $remote $lost times in a row (the build goes on there: run the same command to re-attach)" >&2
        exit 1
      fi
      echo "release.sh: lost the connection to $remote (attempt $lost/10; the build goes on there: trying again)" >&2
      sleep 30
      continue
    fi
    lost=0
    state="$(head -1 "$chunk")"
    tail -n +2 "$chunk" >&2 # not `tee /dev/stderr`: that reopens a log file from its start and overwrites it
    tail -n +2 "$chunk" | wc -c > "$chunk.n"
    # tail -n +2 drops the first line, which holds no log bytes: the log's bytes are what is left
    off=$((off + $(cat "$chunk.n")))
    [[ "$state" == RUNNING ]] || break
    sleep 30
  done
  rm -f "$chunk" "$chunk.n" "$chunk.err"
  if [[ "$state" == DEAD ]]; then
    remote_host_clean
    echo "release.sh: the build on $remote ended without a result (the host rebooted or the build was killed): see ~/$run/log there, remove ~/$run to rebuild" >&2
    exit 1
  fi
  rc="${state#DONE }"
  if [[ "$rc" != 0 ]]; then
    remote_host_clean
    echo "release.sh: the build on $remote failed ($rc): see ~/$run/log there (remove ~/$run to rebuild)" >&2
    exit 1
  fi
  echo "fetching the build from $remote..."
  local tarball m
  local -a members
  tarball="$(mktemp)"
  mesh ssh --host "$remote" -- "$(ruser_cmd "tar -C ~/$run/out -cf - .")" > "$tarball"
  # Only plain files named in the tar are taken, never a path out of $out or a link, and only these are checksummed and signed.
  mapfile -t members < <(tar -tvf "$tarball" | awk '$1 ~ /^-/ {print $NF}' | sed 's|^\./||')
  [[ "$(tar -tf "$tarball" | sed 's|^\./||' | grep -c .)" == "${#members[@]}" ]] \
    || { echo "release.sh: the build host's tar holds more than plain files: not taking it" >&2; rm -f "$tarball"; exit 1; }
  for m in "${members[@]}"; do
    [[ "$m" =~ ^[A-Za-z0-9._+-]+$ && "$m" != .* ]] || { echo "release.sh: the build host's tar has the odd name '$m': not taking it" >&2; rm -f "$tarball"; exit 1; }
  done
  tar -C "$out" -xf "$tarball" "${members[@]/#/./}"
  rm -f "$tarball"
  for m in "${members[@]}"; do
    case "$m" in
      agent-mesh_*_linux_*.tar.gz|agent-mesh_*_darwin_*.tar.gz|agent-mesh_*_windows_*.zip|agent-mesh_*_android*|SHA256SUMS*) ;;
      *) app_assets+=("$m") ;;
    esac
  done
}
# remote_host_clean: runs the shared build-host cleaner on the remote host (force mode, non-fatal) after a release build ends.
remote_host_clean() {
  local script="$repo/daemon/internal/hkclean/offload_clean.sh"
  [[ -f "$script" ]] || return 0
  {
    printf 'mode=force\n'
    cat "$script"
  } | mesh ssh --host "$remote" -- "$(ruser_cmd "bash -s")" >/dev/null 2>&1 || true
}
# remote_cleanup: the build host's copy goes only once everything that needs it (the local signing) has worked, so a re-run
# after a failed signing fetches the files again.
remote_cleanup() {
  rsh "rm -rf ~/$run/src ~/$run/out ~/$run/tmp; git -C ~/agent-mesh-release/repo.git worktree prune" || true
  remote_host_clean
}
if [[ -n "$remote" ]]; then
  remote_build
fi
if [[ "$github" == 1 ]]; then
  # Every file from GitHub's runners at this commit, checked before signing (scripts/release-github.sh).
  if [[ "$apps" == 1 ]]; then
    github_parts daemon linux-x86_64 linux-aarch64 windows android macos-arm64 macos-x64
  else
    github_parts daemon
  fi
fi
if [[ "$apps" == 1 && -z "$remote" && "$github" == 0 ]]; then
  if [[ -z "$part" ]]; then
    echo "building the desktop app (Linux and Windows)..."
    app_out="$(mktemp -d)"
    "$repo/app/scripts/package.sh" --version "$version" --out "$app_out"
    for f in "$app_out"/*; do take "$f"; done
    rm -rf "${app_out:?}"
  elif [[ "$part" == linux-* || "$part" == windows ]]; then
    echo "building the desktop app ($part)..."
    app_out="$(mktemp -d)"
    "$repo/app/scripts/package.sh" --version "$version" --out "$app_out" "$part"
    for f in "$app_out"/*; do take "$f"; done
    rm -rf "${app_out:?}"
  elif [[ "$part" == macos-* ]]; then
    [[ "$(uname -s)" == Darwin ]] || { echo "release.sh: --part $part is built on a Mac (app/packaging/macos/build.sh)" >&2; exit 1; }
    echo "building the desktop app ($part)..."
    app_out="$(mktemp -d)"; app_pic="$(mktemp -d)"
    "$repo/app/packaging/macos/build.sh" "$app_out" "$app_pic"
    while read -r f; do take "$app_out/$f"; done < <(part_files "$part")
    rm -rf "${app_out:?}" "${app_pic:?}"
  fi
fi
if [[ "$apps" == 1 && ( -z "$part" || "$part" == android ) && ( -n "$remote" || "$github" == 1 ) && "$stage_only" == 0 && "$no_sign" == 0 ]]; then
  # The build host (or GitHub's runner) left unsigned Android files: sign them here, with the stored secret or the key files.
  echo "signing the Android APK and bundle here..."
  if [[ -n "$android_secret" ]]; then
    mesh secret run --name "$android_secret" -- "$repo/scripts/release-sign.sh" android "$out" "$version"
  else
    AGENT_MESH_ANDROID_KEYSTORE="$android_keystore" "$repo/scripts/release-sign.sh" android "$out" "$version"
  fi
  app_assets+=("agent-mesh_${version}_android.apk" "agent-mesh_${version}_android.aab")
elif [[ "$apps" == 1 && ( -z "$part" || "$part" == android ) && ( -n "$remote" || "$github" == 1 ) && "$no_sign" == 1 ]]; then
  echo "leaving the Android APK and bundle unsigned (--no-sign test build: nothing is signed)"
  app_assets+=("agent-mesh_${version}_android-unsigned.apk" "agent-mesh_${version}_android-unsigned.aab")
elif [[ "$apps" == 1 && ( -z "$part" || "$part" == android ) && "$stage_only" == 1 ]]; then
  echo "building the Android APK and bundle, unsigned (the caller signs)..."
  for task in assembleRelease bundleRelease; do
    (cd "$repo/android" && source scripts/env.sh >/dev/null && ./gradlew --no-daemon -q "$task")
  done
  cp -f "$repo/android/app/build/outputs/apk/release/app-release-unsigned.apk" "$out/agent-mesh_${version}_android-unsigned.apk"
  cp -f "$repo/android/app/build/outputs/bundle/release/app-release.aab" "$out/agent-mesh_${version}_android-unsigned.aab"
elif [[ "$apps" == 1 && -z "$part" ]]; then
  echo "building the Android APK (signed with the release keystore)..."
  apk="$repo/android/app/build/outputs/apk/release/app-release.apk"
  rm -f "$apk"
  (cd "$repo/android" && source scripts/env.sh >/dev/null \
    && AGENT_MESH_ANDROID_KEYSTORE="$android_keystore" ./gradlew --no-daemon -q assembleRelease)
  [[ -f "$apk" ]] || { echo "release.sh: no signed $apk was built" >&2; exit 1; }
  # The APK's one signer must be the keystore's certificate, never the debug key.
  # apksigner and keytool come from the same toolchain env as the build (android/scripts/env.sh sets ANDROID_HOME and the JDK).
  signer_tools="$(cd "$repo/android" && source scripts/env.sh >/dev/null && command -v keytool >/dev/null \
    && ls -d "$ANDROID_HOME"/build-tools/*/apksigner | sort -V | tail -1)" \
    || { echo "release.sh: apksigner (Android SDK) or keytool (JDK) is missing: run android/scripts/setup.sh" >&2; exit 1; }
  got="$("$signer_tools" verify --print-certs "$apk" 2>/dev/null | sed -n 's/.*certificate SHA-256 digest: //p' | sort -u)"
  want="$(cd "$repo/android" && source scripts/env.sh >/dev/null && keytool -list -keystore "$android_keystore" -storetype PKCS12 \
    -alias "${AGENT_MESH_ANDROID_KEY_ALIAS:-agent-mesh}" -storepass:env AGENT_MESH_ANDROID_KEYSTORE_PASSWORD \
    | sed -n 's/.*(SHA-256): //p' | tr -d ':' | tr 'A-F' 'a-f')"
  [[ -n "$want" && "$got" == "$want" ]] || { echo "release.sh: the APK is not signed by the release keystore's certificate" >&2; exit 1; }
  echo "android: signed by $want"
  cp -f "$apk" "$out/agent-mesh_${version}_android.apk"
  app_assets+=("agent-mesh_${version}_android.apk")
  echo "building the Android app bundle for Google Play (signed with the same keystore)..."
  aab="$repo/android/app/build/outputs/bundle/release/app-release.aab"
  rm -f "$aab"
  (cd "$repo/android" && source scripts/env.sh >/dev/null \
    && AGENT_MESH_ANDROID_KEYSTORE="$android_keystore" ./gradlew --no-daemon -q bundleRelease)
  [[ -f "$aab" ]] || { echo "release.sh: no signed $aab was built" >&2; exit 1; }
  # apksigner doesn't read a bundle, so its one signer comes from the archive's signature block instead.
  got_aab="$(cd "$repo/android" && source scripts/env.sh >/dev/null && keytool -printcert -jarfile "$aab" \
    | sed -n 's/.*SHA256: //p' | tr -d ':' | tr 'A-F' 'a-f' | sort -u)"
  [[ -n "$want" && "$got_aab" == "$want" ]] || { echo "release.sh: the AAB is not signed by the release keystore's certificate" >&2; exit 1; }
  echo "android bundle: signed by $want"
  cp -f "$aab" "$out/agent-mesh_${version}_android.aab"
  app_assets+=("agent-mesh_${version}_android.aab")
fi
# macos_dmgs: the macOS .dmgs, from this repo's release-build.yml only (its macos parts, found or started
# and waited for by github_parts): a successful run at exactly the release commit, or the .dmgs are refused,
# so a .dmg of unknown origin never reaches SHA256SUMS. --macos-dir skips the workflow and is refused for a
# signed release (above): it exists for test builds. With --github the caller has already fetched them.
macos_dmgs() {
  local plain="${version#v}" f
  local -a want=("agent-mesh-$plain-mac-arm64.dmg" "agent-mesh-$plain-mac-x64.dmg")
  if [[ -n "$macos_dir" ]]; then
    [[ "$no_sign" == 0 && "$stage_only" == 0 ]] && {
      echo "release.sh: --macos-dir would bypass release-build.yml: a signed release takes its .dmgs from that workflow (pass --run, or none and let --apps fetch them)" >&2; exit 1; }
    for f in "${want[@]}"; do
      [[ -f "$macos_dir/$f" && -s "$macos_dir/$f" ]] || { echo "release.sh: --macos-dir has no $f" >&2; exit 1; }
      take "$macos_dir/$f"
    done
    echo "macOS .dmgs: taken from --macos-dir $macos_dir (test build only)"
    return 0
  fi
  github_parts macos-arm64 macos-x64
}
if [[ ( "$apps" == 1 || -n "$macos_dir$github_run_id" ) && "$stage_only" == 0 && "$github" == 0 ]]; then
  macos_dmgs
fi
# Copies under names that never change, which the website's download buttons point at (site/src/content.ts).
if [[ "$apps" == 1 && "$stage_only" == 0 ]]; then
  for pair in "agent-mesh_${version}_android.apk:agent-mesh-android.apk" "agent-mesh-Setup-${version#v}.exe:agent-mesh-windows-setup.exe" \
    "agent-mesh-desktop_${version#v}_amd64.deb:agent-mesh-linux-amd64.deb" "agent-mesh-${version#v}.AppImage:agent-mesh-linux-amd64.AppImage" \
    "agent-mesh-${version#v}-mac-arm64.dmg:agent-mesh-macos-arm64.dmg" "agent-mesh-${version#v}-mac-x64.dmg:agent-mesh-macos-x64.dmg"; do
    # The signed Android APK's stable copy is the one file a --no-sign test build does not have (it keeps the unsigned pair).
    if [[ ! -f "$out/${pair%:*}" && "$no_sign" == 1 && "${pair%:*}" == *"_android.apk" ]]; then
      echo "not making ${pair#*:}: the Android pair is unsigned in this test build"
      continue
    fi
    cp -f "$out/${pair%:*}" "$out/${pair#*:}"
    app_assets+=("${pair#*:}")
  done
fi
[[ -z "$remote" ]] || remote_cleanup
if [[ "$stage_only" == 1 ]]; then
  echo "staged in $out (not checksummed or signed: the caller does that)"
  exit 0
fi
rm -f "$out/SHA256SUMS" # never write through a link
(cd "$out" && sha256 agent-mesh_*_linux_*.tar.gz agent-mesh_*_darwin_*.tar.gz agent-mesh_*_windows_*.zip ${app_assets[@]+"${app_assets[@]}"} > SHA256SUMS && rm -f SHA256SUMS.minisig SHA256SUMS.sig)
echo "wrote $out/SHA256SUMS"
if [[ "$no_sign" == 1 ]]; then
  :
elif [[ -n "$sign_secret" ]]; then
  mesh secret run --name "$sign_secret" -- "$repo/scripts/release-sign.sh" minisign "$out"
else
  minisign -S -s "$sign_key" -m "$out/SHA256SUMS"
  echo "signed $out/SHA256SUMS.minisig"
fi
# Release folders pile up beside each other (each holds the apps, about 0.5 GB): in the documented layout (`~/agent-mesh-dist/<version>`)
# only the newest two stay. Only a sibling folder that holds a SHA256SUMS (a build of this script) is ever removed.
parent="$(cd "$out/.." && pwd)"
if [[ "$(basename "$parent")" == agent-mesh-dist ]]; then
  while IFS= read -r old; do
    [[ -f "$old/SHA256SUMS" ]] || continue
    echo "removing the older build $old (only the newest two stay in $parent)"
    rm -rf -- "$old"
  done < <(ls -1dt "$parent"/*/ 2>/dev/null | sed 's:/$::' | tail -n +3)
fi
if [[ "$apps" == 1 ]]; then
  apps_line="  - Apps:                 ${#app_assets[@]} files, under SHA256SUMS (the Windows build is not code-signed)"
else
  apps_line="  - Apps:                 not built: --apps (with the Android keystore) builds them into $out"
fi
cat >&2 <<EOF

Release $version is built in $out. It is not published.
  - Verify it:            scripts/release.sh --verify "$out" --pubkey release/minisign.pub
$apps_line
  - Publish (the user):   a GitHub Release for $version with every file in $out (docs/releases.md, "Publish").
EOF
