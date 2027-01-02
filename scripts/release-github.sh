#!/usr/bin/env bash
# The GitHub side of scripts/release.sh, sourced by it (not run alone): dispatch or find the
# release-build.yml run for this commit, wait for the jobs (re-running the failed ones), fetch
# each part's artifact, and check the files before anything is signed. The workflow holds no
# logic of its own: its jobs call scripts/release.sh --stage --part (and, for the Macs,
# app/packaging/macos/build.sh), and upload release-<part> artifacts. No secret reaches GitHub:
# the run needs none, and signing happens here afterwards (scripts/release-sign.sh).
# shellcheck shell=bash
# release.sh's globals, set before it sources this file (the defaults only name them for the linter).
version="${version:-}"; repo="${repo:-}"; out="${out:-}"; go_bin="${go_bin:-}"; tags="${tags:-}"; ldflags="${ldflags:-}"

# part_files <part>: the exact file names that part of a release ships (version is release.sh's).
part_files() {
  local plain="${version#v}"
  case "$1" in
    daemon) printf '%s\n' "agent-mesh_${version}_linux_amd64.tar.gz" "agent-mesh_${version}_linux_arm64.tar.gz" \
      "agent-mesh_${version}_darwin_amd64.tar.gz" "agent-mesh_${version}_darwin_arm64.tar.gz" \
      "agent-mesh_${version}_windows_amd64.zip" "agent-mesh_${version}_windows_arm64.zip" ;;
    linux-x86_64) printf '%s\n' "agent-mesh-desktop_${plain}_amd64.deb" "agent-mesh-${plain}.AppImage" latest-linux.yml ;;
    linux-aarch64) printf '%s\n' "agent-mesh-desktop_${plain}_arm64.deb" "agent-mesh-${plain}-arm64.AppImage" latest-linux-arm64.yml ;;
    windows) printf '%s\n' "agent-mesh-Setup-${plain}.exe" "agent-mesh-${plain}-win.zip" "agent-mesh-${plain}-arm64-win.zip" latest.yml ;;
    android) printf '%s\n' "agent-mesh_${version}_android-unsigned.apk" "agent-mesh_${version}_android-unsigned.aab" ;;
    macos-arm64) printf '%s\n' "agent-mesh-${plain}-mac-arm64.dmg" ;;
    macos-x64) printf '%s\n' "agent-mesh-${plain}-mac-x64.dmg" ;;
    *) echo "release.sh: unknown release part: $1" >&2; return 2 ;;
  esac
}

gh_api() { (cd "$repo" && gh api "$@"); } # gh_api <endpoint...> : the GitHub API of this repo

github_slug() { # the owner/repo of origin (a public https GitHub URL, as --remote requires)
  local origin slug
  origin="$(git -C "$repo" remote get-url origin 2>/dev/null || true)"
  case "$origin" in
    https://github.com/*)
      slug="${origin#https://github.com/}"; slug="${slug%.git}"; slug="${slug%/}"
      [[ "$slug" == */* ]] && { printf '%s\n' "$slug"; return 0; } ;;
  esac
  (cd "$repo" && gh repo view --json nameWithOwner --jq .nameWithOwner 2>/dev/null)
}

github_run_ids_at() { # github_run_ids_at <commit>: every release-build.yml run id at that commit, newest first
  (cd "$repo" && gh run list --workflow release-build.yml --commit "$1" --json databaseId --jq '.[].databaseId' 2>/dev/null || true)
}

github_find_run() { # github_find_run <run-name>: the newest run at $gh_full whose title is exactly that, or empty
  (cd "$repo" && gh run list --workflow release-build.yml --commit "$gh_full" --json databaseId,displayTitle 2>/dev/null || true) \
    | python3 -I -c 'import json, sys
try:
    rows = json.load(sys.stdin)
except Exception:
    rows = []
for r in rows:
    if r.get("displayTitle") == sys.argv[1]:
        print(r["databaseId"]); break' "$1" | head -n 1 || true
}

# github_classify <jobs.json> <part...>: one line per part: SUCCESS, NEVER (cancelled with no
# steps: no runner ever acquired the job, so it never started rather than failed), FAILED,
# PENDING or MISSING.
github_classify() {
  python3 -I - "$@" <<'PY'
import json, sys
jobs = json.load(open(sys.argv[1]))["jobs"]
by = {}
for j in jobs:
    by.setdefault(j["name"], j)
for part in sys.argv[2:]:
    j = by.get(part)
    if j is None:
        print("MISSING", part)
    elif j.get("conclusion") == "success":
        print("SUCCESS", part)
    elif j.get("conclusion") == "skipped":
        print("MISSING", part)  # switched off by its if: this run was dispatched for other parts
    elif j.get("conclusion") == "cancelled" and not j.get("steps"):
        print("NEVER", part)
    elif j.get("conclusion") is None:
        print("PENDING", part)
    else:
        print("FAILED", part)
PY
}

github_validate_run() { # github_validate_run <id>: check 1 (run level): this repo's workflow, this commit
  local id="$1" tmp problems
  # The RETURN traps in this file clear themselves: a set RETURN trap stays set for later returns,
  # where the function's locals (and `set -u`) would make it fire on an unbound name.
  tmp="$(mktemp)"; trap 'rm -f "$tmp"; trap - RETURN' RETURN
  gh_api "repos/$gh_slug/actions/runs/$id" > "$tmp" 2>/dev/null || {
    echo "release.sh: gh cannot read run $id (signed in as the repo?): refusing files from a run it cannot check" >&2; return 1; }
  problems="$(python3 -I - "$tmp" "$gh_slug" "$gh_full" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
want = {
    "repository.full_name": (r.get("repository") or {}).get("full_name"),
    "head_repository.full_name": (r.get("head_repository") or {}).get("full_name"),
    "path": r.get("path"),
    "event": r.get("event"),
    "head_sha": r.get("head_sha"),
}
expect = {
    "repository.full_name": sys.argv[2],
    "head_repository.full_name": sys.argv[2],
    "path": ".github/workflows/release-build.yml",
    "event": "workflow_dispatch",
    "head_sha": sys.argv[3],
}
for k, v in expect.items():
    if want[k] != v:
        print(f"{k} is {want[k]!r}, expected {v!r}")
PY
)"
  [[ -z "$problems" ]] || { echo "release.sh: run $id is not a release-build.yml workflow_dispatch run at $gh_full for $gh_slug:" >&2
    printf '%s\n' "$problems" >&2; return 1; }
}

# github_choose_ref: set gh_ref (and gh_temp_branch when it is a temporary one) in this shell.
# It runs in github_parts, not in a command substitution, so the temporary branch name survives
# for the EXIT trap that deletes it (a subshell's variables die with the subshell).
github_choose_ref() {
  local branch
  git -C "$repo" fetch -q origin 2>/dev/null || true
  branch="$(git -C "$repo" branch --show-current 2>/dev/null || true)"
  if [[ -n "$branch" && "$(git -C "$repo" rev-parse "origin/$branch" 2>/dev/null || true)" == "$gh_full" ]]; then
    gh_ref="$branch"; gh_temp_branch=""; return 0
  fi
  # The branch has moved on (or this is a detached checkout): dispatch on a temporary branch at
  # exactly this commit, deleted after the fetch. The commit's head_sha is checked either way.
  # Only a commit already on a remote branch: pushing a local-only commit to a temporary branch
  # would publish it, and deleting the branch after would not unpublish it.
  [[ -n "$(git -C "$repo" branch -r --contains "$gh_full" 2>/dev/null)" ]] || {
    echo "release.sh: $gh_full is on no remote branch: push it first (the temporary release-build branch must not publish a local-only commit)" >&2; return 1; }
  gh_temp_branch="release-build/${version#v}-${gh_full:0:12}"
  gh_ref="$gh_temp_branch"
  git -C "$repo" push -q origin "$gh_full:refs/heads/$gh_temp_branch" || {
    echo "release.sh: cannot push $gh_full to a temporary release-build branch to start the workflow" >&2; return 1; }
  echo "release-build.yml will run on the temporary branch $gh_ref (deleted after the fetch)..." >&2
}

github_dispatch() { # github_dispatch <all|macos|daemon> <ref>: start a run on the ref and print its id
  local partsarg="$1" ref="$2" before_ids resp="" id="" body
  before_ids="$(github_run_ids_at "$gh_full")"
  body="$(mktemp)"; trap 'rm -f "$body"; trap - RETURN' RETURN
  python3 -I -c 'import json, sys; json.dump({"ref": sys.argv[1], "inputs": {"parts": sys.argv[2], "version": sys.argv[3]}}, open(sys.argv[4], "w"))' \
    "$ref" "$partsarg" "$version" "$body"
  local err
  err="$(mktemp)"; trap 'rm -f "$body" "$err"; trap - RETURN' RETURN
  if ! resp="$(gh_api -X POST "repos/$gh_slug/actions/workflows/release-build.yml/dispatches" --input "$body" 2>"$err")"; then
    echo "release.sh: GitHub refused to dispatch release-build.yml on $ref:" >&2
    cat "$err" >&2
    return 1
  fi
  id="$(printf '%s' "$resp" | python3 -I -c 'import json, sys
try:
    r = json.load(sys.stdin); print(r.get("database_id") or r.get("id") or "")
except Exception:
    print("")' 2>/dev/null || true)"
  if [[ -z "$id" || "$id" == None ]]; then
    local _try
    for _try in $(seq 1 24); do
      id="$(github_run_ids_at "$gh_full" | grep -vxF -f <(printf '%s\n' "$before_ids") | head -n 1 || true)"
      [[ -n "$id" && "$id" != null ]] && break
      sleep 5
    done
  fi
  [[ -n "$id" && "$id" != null ]] || {
    echo "release.sh: release-build.yml dispatched on $ref but its run for $gh_full never appeared: watch it with 'gh run list --workflow release-build.yml', then re-run with --run <id>" >&2; return 1; }
  printf '%s\n' "$id"
}

# github_wait_run <id> <part...>: poll until the run completes, then re-run what failed: a job
# that never got a runner (cancelled, zero steps) is never-started, so it is re-run several
# times with a pause; a real failure at most once. `gh run rerun --failed` needs the whole run
# to have ended, so the other jobs finish first: the messages say so.
github_wait_run() {
  local id="$1"; shift
  local -a parts=("$@")
  local reruns_never=0 reruns_failed=0 start noticed=" " tmpd state attempt_now=0 want_attempt=0 jobs_json notices cls never failed never_names failed_names
  tmpd="$(mktemp -d)"; trap 'rm -rf "$tmpd"; trap - RETURN' RETURN
  start="$(date +%s)"
  while :; do
    while :; do
      gh_api "repos/$gh_slug/actions/runs/$id" > "$tmpd/run.json" 2>/dev/null || {
        echo "release.sh: gh cannot read run $id: is it still there, and are you signed in?" >&2; return 1; }
      read -r state attempt_now <<<"$(python3 -I -c 'import json, sys
r = json.load(open(sys.argv[1])); print(r.get("status") or "", r.get("run_attempt") or 0)' "$tmpd/run.json" 2>/dev/null || true)"
      [[ "$attempt_now" =~ ^[0-9]+$ ]] || attempt_now=0
      jobs_json="$tmpd/jobs.json"
      gh_api "repos/$gh_slug/actions/runs/$id/jobs?per_page=100" > "$jobs_json" 2>/dev/null || echo '{"jobs":[]}' > "$jobs_json"
      notices="$(python3 -I - "$jobs_json" "$(date +%s)" "$tmpd/run.json" "${parts[@]}" <<'PY'
import calendar, json, sys, time
jobs = json.load(open(sys.argv[1]))["jobs"]
now = int(sys.argv[2])
by = {j["name"]: j for j in jobs}
try:
    run_created = calendar.timegm(time.strptime(json.load(open(sys.argv[3])).get("created_at"), "%Y-%m-%dT%H:%M:%SZ"))
except Exception:
    run_created = now
# Over 10 minutes since the run started with no runner yet: the part's job is absent from the API
# until a runner is acquired (its created_at is then ~its start), or listed as queued. A Mac job
# that never gets a runner is given up on at about 15 minutes; the wait loop re-runs it after.
for part in sys.argv[4:]:
    j = by.get(part)
    waiting = j is None or j.get("status") in ("queued", "waiting", "pending")
    if waiting and now - run_created > 600:
        print(part)
PY
)"
      local jn
      for jn in $notices; do
        case "$noticed" in *" $jn "*) ;;
          *) noticed="$noticed$jn "
            echo "release.sh: job $jn has been queued over 10 minutes without a runner. If it never starts, GitHub gives up on it (about 15 minutes for a Mac job) and this script re-runs it; the fallback is the whole build with --remote HOST (the Mac .dmgs then still come from this workflow), or a local build" >&2 ;;
        esac
      done
      # Completed for an attempt we did not ask for (the API still showing the pre-rerun run) is not done.
      [[ "$state" == completed && "$attempt_now" -ge "$want_attempt" ]] && break
      echo "release-build run $id: $state ($(( ($(date +%s) - start) / 60 )) min elapsed; parts: ${parts[*]})" >&2
      sleep 30
    done
    cls="$(github_classify "$jobs_json" "${parts[@]}")"
    grep -qE '^(NEVER|FAILED|MISSING)' <<<"$cls" || return 0
    failed="$(grep -c '^FAILED ' <<<"$cls" || true)"; failed="$(echo "$failed" | head -1)"; [[ "$failed" =~ ^[0-9]+$ ]] || failed=0
    never="$(grep -c '^NEVER ' <<<"$cls" || true)"; never="$(echo "$never" | head -1)"; [[ "$never" =~ ^[0-9]+$ ]] || never=0
    failed_names="$(grep '^FAILED ' <<<"$cls" | cut -d' ' -f2 | paste -sd' ' - || true)"
    never_names="$(grep '^NEVER ' <<<"$cls" | cut -d' ' -f2 | paste -sd' ' - || true)"
    if [[ "$failed" -gt 0 && "$reruns_failed" -lt 1 ]]; then
      reruns_failed=1
      echo "release.sh: job(s) failed: $failed_names. Re-running the failed jobs once. Note: gh run rerun --failed needs the whole run to have ended, so the other jobs finished first." >&2
      (cd "$repo" && gh run rerun "$id" --failed) || { echo "release.sh: gh could not re-run run $id: see 'gh run view $id --log-failed'" >&2; return 1; }
      want_attempt=$((attempt_now + 1)); sleep 15
      continue
    fi
    if [[ "$never" -gt 0 && "$reruns_never" -lt 3 ]]; then
      reruns_never=$((reruns_never + 1))
      echo "release.sh: job(s) never got a runner (cancelled with no steps, so never started, not a failed build): $never_names. Re-running the failed jobs after a pause (attempt $reruns_never of 3). Note: gh run rerun --failed needs the whole run to have ended, so the other jobs finished first." >&2
      sleep 60
      (cd "$repo" && gh run rerun "$id" --failed) || { echo "release.sh: gh could not re-run run $id" >&2; return 1; }
      want_attempt=$((attempt_now + 1))
      continue
    fi
    if grep -q '^MISSING ' <<<"$cls"; then
      # Nothing to re-run: the run was dispatched for other parts (its other jobs are skipped).
      # Return 2 so the caller dispatches a run for these parts instead of failing every retry.
      echo "release.sh: release-build run $id has no job for: $(grep '^MISSING ' <<<"$cls" | cut -d' ' -f2 | paste -sd' ' -)" >&2
      return 2
    fi
    echo "release.sh: release-build run $id did not finish clean:" >&2
    printf '%s\n' "$cls" >&2
    echo "Re-run this same command to try the failed jobs again, or fall back to the whole build: --remote HOST on the build server (the Mac .dmgs then still come from this workflow, parts=macos), or a local build. A Mac part has no other source." >&2
    return 1
  done
}

github_fetch_part() { # github_fetch_part <id> <part>: check 2 (the artifact's digest) and 3 (exact contents), then take the files
  local id="$1" part="$2" tmp aid digest got f
  local -a expected_files=()
  tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"; trap - RETURN' RETURN
  gh_api "repos/$gh_slug/actions/runs/$id/artifacts?per_page=100" > "$tmp/artifacts.json" 2>/dev/null || {
    echo "release.sh: gh cannot list run $id's artifacts" >&2; return 1; }
  local wr_id wr_sha
  read -r aid digest wr_id wr_sha <<<"$(python3 -I - "$tmp/artifacts.json" "release-$part" <<'PY'
import json, sys
for a in json.load(open(sys.argv[1]))["artifacts"]:
    if a["name"] == sys.argv[2] and not a.get("expired"):
        wr = a.get("workflow_run") or {}
        print(a["id"], a.get("digest") or "", wr.get("id") or "", wr.get("head_sha") or "")
        break
PY
)" || true
  [[ -n "${aid:-}" ]] || { echo "release.sh: run $id has no release-$part artifact (its job succeeded but uploaded nothing?): refusing" >&2; return 1; }
  # The artifacts were listed under this run, so its id matches by construction; check its head anyway when the API reports it.
  if [[ -n "${wr_id:-}" && "$wr_id" != "$id" ]]; then
    echo "release.sh: the release-$part artifact belongs to run $wr_id, not run $id: refusing" >&2; return 1; fi
  if [[ -n "${wr_sha:-}" && "$wr_sha" != "$gh_full" ]]; then
    echo "release.sh: the release-$part artifact's run is at $wr_sha, not $gh_full: refusing" >&2; return 1; fi
  gh_api "repos/$gh_slug/actions/artifacts/$aid/zip" > "$tmp/artifact.zip" 2>/dev/null || {
    echo "release.sh: gh cannot download the release-$part artifact of run $id" >&2; return 1; }
  if [[ "${digest:-}" == sha256:* ]]; then
    got="$(sha256 "$tmp/artifact.zip" | awk '{print $1}')"
    [[ "$got" == "${digest#sha256:}" ]] || {
      echo "release.sh: the downloaded release-$part zip (${got}) does not match the digest the API reports for run $id (${digest#sha256:}): refusing" >&2; return 1; }
  else
    echo "release.sh: the API reports no sha256 digest for the release-$part artifact of run $id: refusing what cannot be checked whole" >&2; return 1
  fi
  mkdir -p "$tmp/files"
  mapfile -t expected_files < <(part_files "$part")
  python3 -I - "$tmp/artifact.zip" "$tmp/files" "${expected_files[@]}" <<'PY' || {
import os, sys, zipfile
zpath, dest, expected = sys.argv[1], sys.argv[2], sys.argv[3:]
z = zipfile.ZipFile(zpath)
names = z.namelist()
bad = []
if len(names) != len(set(names)):
    bad.append("duplicate names")
for info in z.infolist():
    if "/" in info.filename or info.is_dir():
        bad.append(f"{info.filename}: not a plain file at the artifact root")
    elif (info.external_attr >> 16) & 0o170000 == 0o120000:
        bad.append(f"{info.filename}: a link")
    elif info.file_size == 0:
        bad.append(f"{info.filename}: empty")
missing = [f for f in expected if f not in names]
extra = [f for f in names if f not in expected]
if missing:
    bad.append("missing: " + ", ".join(missing))
if extra:
    bad.append("unexpected: " + ", ".join(extra))
if bad:
    print("release.sh: the release artifact does not hold exactly the expected files:")
    for b in bad:
        print("  " + b)
    sys.exit(1)
for name in names:
    with z.open(name) as src, open(os.path.join(dest, name), "wb") as dst:
        dst.write(src.read())
PY
    echo "release.sh: refusing the release-$part artifact of run $id (see above)" >&2; return 1; }
  while read -r f; do
    [[ -s "$tmp/files/$f" ]] || { echo "release.sh: $f from run $id is missing or empty: refusing" >&2; return 1; }
    case "$part" in
      daemon|android) cp -f "$tmp/files/$f" "$out/" ;; # the daemon archives and the unsigned Android files enter SHA256SUMS by glob and by the signing step, not via take
      *) take "$tmp/files/$f" ;;
    esac
  done < <(part_files "$part")
}

# Check 4: the fetched daemon archives against this commit's sources, and every program rebuilt
# here byte for byte. A mismatch stops the release before signing.
github_check_daemon() {
  local tmp mismatch=0 a top gov
  tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"; trap - RETURN' RETURN
  local d
  cmp_against() { # cmp_against <archive file> <repo path> <archive path>
    if ! diff -r "$2" "$3" > "$tmp/diff.out" 2>&1; then
      echo "release.sh: $1: $3 differs from $2 (this commit):" >&2; head -n 20 "$tmp/diff.out" >&2; mismatch=1
    fi
  }
  cmp_file() { # cmp_file <archive file> <repo path> <archive path>
    if ! cmp -s "$2" "$3"; then
      echo "release.sh: $1: $3 differs from $2 (this commit)" >&2; mismatch=1
    fi
  }
  while read -r a; do
    d="$tmp/${a%.tar.gz}"; d="${d%.zip}"; mkdir -p "$d"
    top="$d/${a%.tar.gz}"; top="${top%.zip}"
    case "$a" in
      *.tar.gz) tar -xzf "$out/$a" -C "$d" || { echo "release.sh: cannot unpack $a" >&2; mismatch=1; continue; } ;;
      *.zip) python3 -I -m zipfile -e "$out/$a" "$d" || { echo "release.sh: cannot unpack $a" >&2; mismatch=1; continue; } ;;
    esac
    [[ -d "$top" ]] || { echo "release.sh: $a does not hold one top folder" >&2; mismatch=1; continue; }
    # Nothing beside the one top folder, and nothing in it but plain files and folders: cmp and diff
    # follow links, so a linked bin/meshd could compare equal to the rebuilt program while the signed
    # archive holds a link out of the folder (and install-release.sh takes a folder beside the top one).
    if [[ "$(cd "$d" && ls -A)" != "${a%.tar.gz}" && "$(cd "$d" && ls -A)" != "${a%.zip}" ]]; then
      echo "release.sh: $a holds more than its one top folder beside it: $(cd "$d" && ls -A | paste -sd' ' -)" >&2; mismatch=1; continue
    fi
    local badtypes
    badtypes="$(find "$d" ! -type f ! -type d -print | head -5)"
    if [[ -n "$badtypes" ]]; then
      echo "release.sh: $a holds entries that are not plain files or folders (links?): $badtypes" >&2; mismatch=1; continue
    fi
    # Exactly the entries release.sh packs, no more: an extra file in the archive would be signed too.
    local want_top want_bin got_top got_bin
    want_top="LICENSE README.md bin rules share web"
    want_bin="mesh meshd mesh-relay mesh-term"
    case "$a" in
      *.tar.gz) want_top="$want_top install-release.sh install.sh packaging" ;;
      *.zip) want_bin="mesh.exe meshd.exe mesh-term.exe" ;;
    esac
    if [[ -f "$repo/release/minisign.pub" ]]; then want_top="$want_top minisign.pub"; fi
    got_top="$(cd "$top" && ls -A | sort | paste -sd' ' -)"
    got_bin="$(cd "$top/bin" 2>/dev/null && ls -A | sort | paste -sd' ' - || true)"
    [[ "$got_top" == "$(printf '%s\n' $want_top | sort | paste -sd' ' -)" ]] || { echo "release.sh: $a holds unexpected top-level entries: $got_top" >&2; mismatch=1; }
    [[ "$got_bin" == "$(printf '%s\n' $want_bin | sort | paste -sd' ' -)" ]] || { echo "release.sh: $a holds unexpected bin/ entries: $got_bin" >&2; mismatch=1; }
    cmp_against "$a" "$repo/daemon/share" "$top/share"
    cmp_against "$a" "$repo/rules" "$top/rules"
    cmp_file "$a" "$repo/README.md" "$top/README.md"
    cmp_file "$a" "$repo/LICENSE" "$top/LICENSE"
    case "$a" in
      *.tar.gz)
        cmp_against "$a" "$repo/daemon/packaging" "$top/packaging"
        cmp_file "$a" "$repo/install.sh" "$top/install.sh"
        cmp_file "$a" "$repo/scripts/install-release.sh" "$top/install-release.sh" ;;
    esac
    if [[ -f "$repo/release/minisign.pub" ]]; then cmp_file "$a" "$repo/release/minisign.pub" "$top/minisign.pub"; fi
  done < <(part_files daemon)
  # Every target's programs, rebuilt here with release.sh's own flags (and -buildvcs=false, as the
  # runner builds; pure Go, CGO_ENABLED=0, so cross-building is cheap), must be byte-identical to
  # the fetched archives'. The web/ folder is not compared (docs/releases.md, "Trust").
  local t2 goos arch bname suffix
  # Build with daemon/go.mod's Go, whatever this machine's own is: a newer local Go would rebuild
  # different programs and fail every release (GOTOOLCHAIN downloads the pinned one when needed).
  gov="$(sed -n 's/^go \(.*\)$/\1/p' "$repo/daemon/go.mod" | head -1)"
  for t2 in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64 windows_arm64; do
    goos="${t2%_*}"; arch="${t2#*_}"; suffix=""
    [[ "$goos" != windows ]] || suffix=.exe
    mkdir -p "$tmp/rebuilt-$t2"
    if [[ "$goos" == windows ]]; then
      (cd "$repo/daemon" && env CGO_ENABLED=0 GOTOOLCHAIN="go$gov" GOOS=windows GOARCH="$arch" "$go_bin" build -trimpath -buildvcs=false -tags "$tags" \
        -ldflags "$ldflags -H windowsgui" -o "$tmp/rebuilt-$t2/" ./cmd/meshd ./cmd/mesh-term \
        && env CGO_ENABLED=0 GOTOOLCHAIN="go$gov" GOOS=windows GOARCH="$arch" "$go_bin" build -trimpath -buildvcs=false -tags "$tags" \
        -ldflags "$ldflags" -o "$tmp/rebuilt-$t2/" ./cmd/mesh) || mismatch=1
    else
      (cd "$repo/daemon" && env CGO_ENABLED=0 GOTOOLCHAIN="go$gov" GOOS="$goos" GOARCH="$arch" "$go_bin" build -trimpath -buildvcs=false -tags "$tags" \
        -ldflags "$ldflags" -o "$tmp/rebuilt-$t2/" ./cmd/meshd ./cmd/mesh ./cmd/mesh-term ./cmd/mesh-relay) || mismatch=1
    fi
    top="$tmp/agent-mesh_${version}_$t2/agent-mesh_${version}_$t2"
    for bname in meshd mesh mesh-term mesh-relay; do
      [[ "$goos" != windows || "$bname" != mesh-relay ]] || continue
      if ! cmp -s "$tmp/rebuilt-$t2/$bname$suffix" "$top/bin/$bname$suffix" 2>/dev/null; then
        echo "release.sh: bin/$bname$suffix in agent-mesh_${version}_$t2 archive is not byte-identical to the same program rebuilt here" >&2; mismatch=1
      fi
    done
  done
  if [[ "$mismatch" != 0 ]]; then
    echo "release.sh: check 4 failed: the GitHub-built daemon does not match this commit. The rebuild used Go $gov (daemon/go.mod, GOTOOLCHAIN; this machine's own Go is $(cd "$repo/daemon" && "$go_bin" version)). The runner installs the same go$gov (scripts/setup-build-host.sh)." >&2
    echo "Stopping before signing: nothing from this run is signed." >&2
    exit 1
  fi
  echo "check 4: the daemon archives match this commit's sources, hold no unexpected entries, and every program rebuilt here is byte-identical"
}

# github_parts <part...>: find or start the run for this commit, wait (with re-runs), fetch and
# check each part, and take its files into $out. With --run <id> that run is used as it stands.
github_parts() {
  local -a parts=("$@")
  local partsarg id f
  command -v gh >/dev/null || {
    echo "release.sh: the release files come from GitHub Actions (release-build.yml): gh is needed (install it and run gh auth login)" >&2; exit 1; }
  gh_slug="$(github_slug)" || { echo "release.sh: cannot tell which GitHub repo this is (origin must be a public https GitHub URL)" >&2; exit 1; }
  gh_full="$(git -C "$repo" rev-parse HEAD)"
  gh_temp_branch=""
  # The temporary branch (github_choose_ref) goes when this script ends, however it ends.
  trap 'if [[ -n "${gh_temp_branch:-}" ]]; then git -C "$repo" push -q origin ":refs/heads/$gh_temp_branch" >/dev/null 2>&1 || true; fi' EXIT
  partsarg=all
  if [[ ${#parts[@]} == 1 && "${parts[0]}" == daemon ]]; then partsarg=daemon
  elif [[ ${#parts[@]} == 2 && "${parts[0]}" == macos-arm64 && "${parts[1]}" == macos-x64 ]]; then partsarg=macos; fi
  id="${github_run_id:-}"
  if [[ -z "$id" ]]; then
    # Only a run dispatched for this version and these parts (its run-name says both).
    id="$(github_find_run "release-build (${partsarg}, ${version})")"
    [[ "$id" == null ]] && id=""
  fi
  if [[ -z "$id" ]]; then
    github_choose_ref || exit 1
    id="$(github_dispatch "$partsarg" "$gh_ref")" || exit 1
  fi
  echo "release-build.yml run $id at $gh_full (parts: ${parts[*]}): watch it with 'gh run view $id'" >&2
  github_validate_run "$id" || { echo "release.sh: refusing every file of run $id" >&2; exit 1; }
  # The newest run at this commit may have been dispatched for other parts (a parts=macos run of an
  # earlier --remote attempt, say): a completed run without one of these parts cannot serve them.
  local pre_tmp pre_status
  pre_tmp="$(mktemp -d)"
  gh_api "repos/$gh_slug/actions/runs/$id" > "$pre_tmp/run.json" 2>/dev/null || true
  pre_status="$(python3 -I -c 'import json, sys
try:
    print(json.load(open(sys.argv[1])).get("status") or "")
except Exception:
    print("")' "$pre_tmp/run.json" 2>/dev/null || true)"
  if [[ "$pre_status" == completed ]]; then
    gh_api "repos/$gh_slug/actions/runs/$id/jobs?per_page=100" > "$pre_tmp/jobs.json" 2>/dev/null || echo '{"jobs":[]}' > "$pre_tmp/jobs.json"
    if github_classify "$pre_tmp/jobs.json" "${parts[@]}" | grep -q '^MISSING '; then
      echo "release.sh: run $id was dispatched for other parts: starting a new run for ${parts[*]}" >&2
      rm -rf "$pre_tmp"
      github_choose_ref || exit 1
      id="$(github_dispatch "$partsarg" "$gh_ref")" || exit 1
      github_validate_run "$id" || { echo "release.sh: refusing every file of run $id" >&2; exit 1; }
    else
      rm -rf "$pre_tmp"
    fi
  else
    rm -rf "$pre_tmp"
  fi
  local wait_rc=0
  github_wait_run "$id" "${parts[@]}" || wait_rc=$?
  if [[ "$wait_rc" == 2 ]]; then
    echo "release.sh: starting a new run for ${parts[*]}..." >&2
    github_choose_ref || exit 1
    id="$(github_dispatch "$partsarg" "$gh_ref")" || exit 1
    github_validate_run "$id" || { echo "release.sh: refusing every file of run $id" >&2; exit 1; }
    github_wait_run "$id" "${parts[@]}" || exit 1
  elif [[ "$wait_rc" != 0 ]]; then
    exit 1
  fi
  github_validate_run "$id" || { echo "release.sh: refusing every file of run $id" >&2; exit 1; }
  for f in "${parts[@]}"; do github_fetch_part "$id" "$f" || exit 1; done
  for f in "${parts[@]}"; do
    [[ "$f" == daemon ]] && github_check_daemon
  done
  if [[ -n "$gh_temp_branch" ]]; then
    git -C "$repo" push -q origin ":refs/heads/$gh_temp_branch" >/dev/null 2>&1 || true
    echo "temporary branch $gh_temp_branch deleted" >&2
    gh_temp_branch="" # the EXIT trap would only delete it again
  fi
  echo "GitHub release files: taken from release-build.yml run $id at $gh_full (parts: ${parts[*]})"
}
