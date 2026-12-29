#!/usr/bin/env bash
# Install (or --uninstall) agent-mesh for the current user: builds the daemon (meshd, mesh-term and the `mesh` CLI)
# into its own release folder under ~/.local/lib/agent-mesh/releases and points current at it, installs and starts its
# systemd user units (on macOS, its launchd LaunchAgents), links `mesh`, the protocol and the
# skills into place, and adds a marked block to the Claude Code and agy global rule files. Safe to re-run: it
# upgrades the daemon, refreshes the PATH its units hold, and re-points the links (an install of the old,
# herdr-based `bin/mesh` is replaced the same way).
# Claude Code gets the skills from the agent-mesh plugin instead when it is installed at user scope, or with
# --plugin (before installing it): then they are not linked into ~/.claude/skills, and our old links there are
# removed.
set -euo pipefail

if [[ -f "${BASH_SOURCE[0]:-}" ]]; then
  REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
else
  REPO=/dev/null  # piped into bash: no checkout or release beside it, so it can only uninstall (docs/install.md)
fi
BIN_DIR="$HOME/.local/bin"
CONFIG_LINK="$HOME/.config/agent-mesh"
SKILL_ROOTS=("$HOME/.claude/skills" "$HOME/.gemini/config/skills")
RULE_FILES=("$HOME/.claude/CLAUDE.md" "$HOME/.gemini/AGENTS.md")
ROOT_CLIS=(claude agy)  # the CLI each SKILL_ROOTS / RULE_FILES entry belongs to: installed only when it is on PATH
# Files an earlier install put the rules block in for Copilot: the old block names the herdr mesh, so it
# is taken out and none is written (a daemon Copilot agent learns the protocol from its first doorbell).
# OpenCode reads the first of ~/.config/opencode/AGENTS.md and ~/.claude/CLAUDE.md: install writes the block to
# OpenCode's file when it already exists or Claude Code isn't installed, and removes an empty one so it never hides
# ~/.claude/CLAUDE.md.
STALE_RULE_FILES=("${COPILOT_HOME:-$HOME/.copilot}/copilot-instructions.md")
OPENCODE_RULES="${XDG_CONFIG_HOME:-$HOME/.config}/opencode/AGENTS.md"
OPENCODE_SKILLS="${XDG_CONFIG_HOME:-$HOME/.config}/opencode/skills"
OPENCODE_COMMANDS="${XDG_CONFIG_HOME:-$HOME/.config}/opencode/commands"
SKILLS=(delegate delegate-review check-plan self-review find-peers harvest-peers server-audit make-concise interpret-recording code-simplification code-review-and-quality diagnosing-bugs verification-before-completion codebase-design frontend-ui-engineering frontend-design animate source-driven-development)
OPENCODE_COMMAND_NAMES=(delegate delegate-review check-plan self-review find-peers harvest-peers server-audit make-concise code-simplification code-review-and-quality diagnosing-bugs verification-before-completion codebase-design frontend-ui-engineering frontend-design animate source-driven-development)
# Which Claude Code plugin ships a skill: the share folder's plugin carries the worker's skills (check-plan,
# self-review, server-audit, interpret-recording, and the bundled community skills code-simplification,
# code-review-and-quality, diagnosing-bugs, verification-before-completion, codebase-design,
# frontend-ui-engineering, frontend-design, animate, source-driven-development: each folder's
# UPSTREAM.md names its source, commit and licence), `agent-mesh-root` the four only a root uses (delegate,
# delegate-review, find-peers, harvest-peers: meshd loads it for a root's launch alone) and make-concise its own.
# They are separate marketplace plugins (and separate skill links), so an install of one does not stand in for
# another.
skill_plugin() {
  case "$1" in
    make-concise) echo make-concise;;
    delegate|delegate-review|find-peers|harvest-peers) echo agent-mesh-root;;
    *) echo agent-mesh;;
  esac
}
skill_source() { # the installed copy's folder for a skill
  case "$(skill_plugin "$1")" in
    agent-mesh) echo "$CURRENT/share/skills/$1";;
    *) echo "$CURRENT/share/plugins/$(skill_plugin "$1")/skills/$1";;
  esac
}
RETIRED_SKILLS=(delegate-claude-agy delegate-claude delegate-agy)  # the bin/mesh era's; unlinked on install and uninstall
INSTALLED_PLUGINS="$HOME/.claude/plugins/installed_plugins.json"  # Claude Code's record of installed plugins
HERDR_PLUGIN_ID="local.mesh-notify"  # the retired herdr plugin: unlinked if an old install left it
DAEMON_LIB="$HOME/.local/lib/agent-mesh"  # the install root: releases/ (each a bin/, share/ and web/), current (a link to one), copied, not linked
CURRENT="$DAEMON_LIB/current"
RELEASES="$DAEMON_LIB/releases"
UNIT_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
DAEMON_UNITS=(agent-mesh.service agent-mesh-term.service)
LAUNCH_DIR="$HOME/Library/LaunchAgents"  # macOS: the same two services as launchd LaunchAgents, by label
LAUNCH_LABELS=(dev.agentmesh.meshd dev.agentmesh.term)
LAUNCH_LOGS="$HOME/Library/Logs/agent-mesh"
case "$(uname -s)" in Darwin) MACOS=1 SERVICE_DIR=launchd ;; *) MACOS=0 SERVICE_DIR=systemd ;; esac
DAEMON_BINS=(meshd mesh-term mesh)  # built from daemon/cmd/<name>
# --tailscale needs these (daemon/internal/tailnet.BuildTags): no tsnet log upload, no Tailscale peerapi on the node
DAEMON_TAGS=ts_omit_logtail,ts_omit_peerapiserver
SYSTEMD_DEFAULT_PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"  # what a unit sees without a PATH drop-in
# A GUI-launched app, which can install the daemon from its first run, hands a short PATH (no ~/.local/bin, no Homebrew).
# Append the usual CLI folders: the units and the skills links then find claude, agy or opencode, and nothing moves ahead
# of what the caller's PATH already resolves.
mkdir -p "$BIN_DIR"  # before the units' PATH is written: the CLIs' own installers put their programs there
for _d in "$BIN_DIR" /usr/local/bin /opt/homebrew/bin; do
  [[ -d "$_d" && ":$PATH:" != *":$_d:"* ]] && PATH="$PATH:$_d"
done
unset _d
BEGIN="<!-- agent-mesh:begin (managed by agent-mesh/install.sh) -->"
END="<!-- agent-mesh:end -->"

link() { # link <target> <link-path>: replace an old symlink, refuse to clobber a real file
  local target="$1" path="$2"
  mkdir -p "$(dirname "$path")"
  if [[ -L "$path" ]]; then
    rm "$path"
  elif [[ -e "$path" ]]; then
    echo "skip: $path exists and is not a symlink" >&2
    return
  fi
  ln -s "$target" "$path"
  echo "linked $path -> $target"
}

user_skill() { # user_skill <path> <skill>: true when the user already has this skill of their own at <path> (a real
  # file or folder, or a symlink that is not one of ours into $DAEMON_LIB or this checkout), so link() must not
  # replace it and uninstall must not remove it (uninstall only ever removes links into $DAEMON_LIB). Also true
  # for frontend-design and animate when the user has their own copy in ~/.agents/skills, which agy, OpenCode,
  # Codex, Cursor and Copilot read beside our roots: linking ours there too would give their sessions two
  # competing copies, and a mesh agent gets ours per launch regardless (Claude Code plugin, OpenCode's share
  # skills paths, agy/Codex/Cursor worktree copies).
  local path="$1" skill="$2"
  if [[ -e "$path" || -L "$path" ]]; then
    if [[ ! -L "$path" ]]; then return 0; fi
    case "$(readlink "$path")" in
      "$DAEMON_LIB"/*|"$REPO"/*) ;;
      *) return 0 ;;
    esac
  fi
  case "$skill" in
    frontend-design|animate)
      [[ -e "$HOME/.agents/skills/$skill" || -L "$HOME/.agents/skills/$skill" ]] && return 0 ;;
  esac
  return 1
}

has() { command -v "$1" >/dev/null; }
# use_systemctl: whether to drive the user's systemd units. Not with a real systemctl while HOME is not the user's
# home: `systemctl --user` reaches the real user session whatever HOME says, so an install or `--uninstall` in a temp
# HOME would stop the live daemon every agent runs under (it did, 2026-12-09). A test's stub, a script, is still driven.
use_systemctl() {
  has systemctl || return 1
  local real_home sc
  real_home=$(getent passwd "$(id -u)" 2>/dev/null | cut -d: -f6)
  [[ -n "$real_home" ]] || return 0
  [[ "$(realpath -m "$HOME" 2>/dev/null || echo "$HOME")" == "$(realpath -m "$real_home" 2>/dev/null || echo "$real_home")" ]] && return 0
  sc=$(realpath "$(command -v systemctl)" 2>/dev/null || command -v systemctl)
  [[ "$(head -c 2 "$sc" 2>/dev/null)" == "#!" ]]
}

# Rewrite a rule file without the marked block, optionally appending a fresh one.
set_block() { # set_block <file> <add: 0|1>
  local file="$1" add="$2"
  [[ -f "$file" ]] || { [[ "$add" == 1 ]] || return 0; mkdir -p "$(dirname "$file")"; touch "$file"; }
  [[ "$add" == 1 ]] || grep -qF "$BEGIN" "$file" || return 0  # nothing to remove: leave the file alone
  if grep -qF "$BEGIN" "$file" || [[ "$add" == 1 ]]; then
    cp "$file" "$file.bak-agent-mesh"
  fi
  python3 - "$file" "$add" "$REPO/rules/global-snippet.md" "$BEGIN" "$END" <<'PY'
import sys
from pathlib import Path
file, add, snippet, begin, end = sys.argv[1:]
text = Path(file).read_text()
if begin in text and end in text:
    head, _, rest = text.partition(begin)
    _, _, tail = rest.partition(end)
    text = head.rstrip("\n") + ("\n" + tail.lstrip("\n") if tail.strip() else "\n")
if add == "1":
    text = text.rstrip("\n") + "\n\n" + begin + "\n" + Path(snippet).read_text().strip() + "\n" + end + "\n"
Path(file).write_text(text)
PY
  echo "$( [[ "$add" == 1 ]] && echo updated || echo cleaned ) $file"
}

# The daemon keeps its own marked blocks in the same rule files (the knowledge block, and the older private-files one
# it replaces; meshd rewrites them): uninstall takes both out, leaving the rest of the file as it was.
remove_private_block() { # remove_private_block <file>
  local file="$1"
  [[ -f "$file" ]] && grep -qE "<!-- agent-mesh:(private|knowledge):begin" "$file" || return 0
  cp "$file" "$file.bak-agent-mesh"
  python3 - "$file" <<'PY'
import sys
from pathlib import Path
file = sys.argv[1]
text = Path(file).read_text()
for name in ("private", "knowledge"):
    begin, end = f"<!-- agent-mesh:{name}:begin", f"<!-- agent-mesh:{name}:end -->"
    head, sep, rest = text.partition(begin)
    if sep and end in rest:
        _, _, tail = rest.partition(end)
        text = head.rstrip("\n") + ("\n" + tail.lstrip("\n") if tail.strip() else "\n")
Path(file).write_text(text)
PY
  echo "cleaned $file (knowledge block)"
}

claude_plugin_user_scope() { # the named agent-mesh Claude Code plugin, from any marketplace, at user scope
  local name="$1"
  [[ -f "$INSTALLED_PLUGINS" ]] || return 1
  python3 - "$INSTALLED_PLUGINS" "$name" <<'PY'
import json, sys
try:
    plugins = json.load(open(sys.argv[1])).get("plugins") or {}
    found = any(key.split("@")[0] == sys.argv[2] and isinstance(entries, list)
                and any(isinstance(e, dict) and e.get("scope") == "user" for e in entries)
                for key, entries in plugins.items())
except (OSError, ValueError, AttributeError):
    found = False
sys.exit(0 if found else 1)
PY
}

# The user's guidance (their preferences and each project's private notes) reaches the user's own Claude sessions through
# a SessionStart hook: the agent-mesh plugin's (share/hooks/hooks.json) when it is installed, else these two commands in
# ~/.claude/settings.json, marked by `guidance-hook claude --user`, and with them a PreToolUse hook (`memory-hook claude`) that
# refuses a preference or project fact saved to Claude's own memory. A mesh agent has its own and skips them (--user).
# claude_guidance_hook 1 puts them in (once), 0 takes them out; the file's other hooks and keys stay as they are.
CLAUDE_SETTINGS="$HOME/.claude/settings.json"
claude_guidance_hook() {
  local add="$1"
  [[ -f "$CLAUDE_SETTINGS" || "$add" == 1 ]] || return 0
  [[ -d "$(dirname "$CLAUDE_SETTINGS")" ]] || return 0
  python3 - "$CLAUDE_SETTINGS" "$add" "$BIN_DIR/mesh" <<'PY2'
import json, os, shlex, sys, tempfile
path, add, mesh = sys.argv[1], sys.argv[2] == "1", sys.argv[3]
marks = {"SessionStart": "guidance-hook claude --user", "PreToolUse": "memory-hook claude"}
try:
    doc = json.load(open(path)) if os.path.exists(path) else {}
except ValueError:
    print(f"skip: {path} is not valid JSON, so the guidance hook is not changed there")
    sys.exit(0)
hooks = doc.get("hooks") if isinstance(doc.get("hooks"), dict) else {}
changed = False
for event, mark in marks.items():
    groups = hooks.get(event) if isinstance(hooks.get(event), list) else []
    kept = []
    for g in groups:
        if isinstance(g, dict) and isinstance(g.get("hooks"), list):
            g = dict(g, hooks=[h for h in g["hooks"] if not (isinstance(h, dict) and mark in str(h.get("command", "")))])
            if not g["hooks"]:
                continue
        kept.append(g)
    if add:
        q = shlex.quote(mesh)
        if event == "SessionStart":
            kept.append({"hooks": [{"type": "command", "command": f"{q} guidance-hook claude --user --part {part}", "timeout": 15}
                                   for part in ("all", "project")]})
        else:  # refuses a preference or project fact saved to Claude's own memory (not saved anywhere)
            kept.append({"matcher": "Write|Edit|MultiEdit", "hooks": [{"type": "command", "command": f"{q} memory-hook claude", "timeout": 10}]})
    if kept != groups:
        changed = True
        if kept:
            hooks[event] = kept
        else:
            hooks.pop(event, None)
if not changed:
    sys.exit(0)
if hooks:
    doc["hooks"] = hooks
else:
    doc.pop("hooks", None)
target = os.path.realpath(path)  # through a symlink (a dotfiles repo)
fd, tmp = tempfile.mkstemp(dir=os.path.dirname(target))
with os.fdopen(fd, "w") as f:
    json.dump(doc, f, indent=2)
    f.write("\n")
os.chmod(tmp, os.stat(target).st_mode & 0o777 if os.path.exists(target) else 0o644)
os.replace(tmp, target)
print(("added" if add else "removed") + f" the guidance and memory hooks in {path}")
PY2
}

# The user's own OpenCode sessions get the guidance from the share's plugin, linked into OpenCode's global plugins.
OPENCODE_GUIDANCE="${XDG_CONFIG_HOME:-$HOME/.config}/opencode/plugins/agent-mesh-guidance.js"
# OpenCode 2 loads a plugin folder from the same place (it skips a lone .js file, as 1.x skips a folder), so both lines
# get their own plugin and the user's own sessions work on whichever they run.
OPENCODE_GUIDANCE_V2="${XDG_CONFIG_HOME:-$HOME/.config}/opencode/plugins/agent-mesh-guidance-v2"
# `mesh adopt` of a session the user started: the plugin that serves the adopted session is linked the same way.
OPENCODE_ADOPT="${XDG_CONFIG_HOME:-$HOME/.config}/opencode/plugins/agent-mesh-adopt.js"
OPENCODE_ADOPT_V2="${XDG_CONFIG_HOME:-$HOME/.config}/opencode/plugins/agent-mesh-adopt-v2"

# ── the daemon ──
# What a daemon install ships is installer-owned; a file under the installed share/ that it did not ship is the user's
# (a token kept in ~/.config/agent-mesh, which links into share/protocol). share/.shipped lists each file an install
# shipped, so keep_user_files carries every other file of the old tree into the new one, and uninstall removes only
# the listed ones. With no old list (an install from before it) every file the new tree lacks is carried and named.
# The files and links under a folder, relative, one per line, in bash alone (the installer may run with a bare PATH, and on
# macOS with bash 3.2, which has no globstar).
walk_files() { # walk_files <root> <relative folder>: the files and links under it, recursing into real folders only
  local root="$1" rel="$2" f name
  for f in "$root${rel:+/$rel}"/*; do
    name="${f##*/}"
    if [[ -L "$f" || -f "$f" ]]; then printf '%s\n' "${rel:+$rel/}$name"
    elif [[ -d "$f" ]]; then walk_files "$root" "${rel:+$rel/}$name"; fi
  done
}
tree_files() ( shopt -s dotglob nullglob; walk_files "$1" "" )
walk_dirs() { # walk_dirs <folder>: the folder, then the real folders under it, parents first
  local f
  printf '%s\n' "$1"
  for f in "$1"/*; do
    if [[ -d "$f" && ! -L "$f" ]]; then walk_dirs "$f"; fi
  done
}
tree_dirs() ( shopt -s dotglob nullglob; walk_dirs "$1" )
write_shipped() { tree_files "$1" | grep -vxF .shipped > "$1/.shipped" || true; }
keep_user_files() {
  local old="$1" new="$2" f rel
  [[ -d "$old" ]] || return 0
  while IFS= read -r rel; do
    f="$old/$rel"
    [[ "$rel" != .shipped && ! -e "$new/$rel" && ! -L "$new/$rel" ]] || continue
    if [[ -f "$old/.shipped" ]] && grep -qxF -- "$rel" "$old/.shipped"; then continue; fi
    mkdir -p "$new/$(dirname "$rel")" && cp -P -p "$f" "$new/$rel" || return 1
    echo "kept $old/$rel (agent-mesh doesn't ship it; keep your own files in a folder of your own, e.g. ~/.config/agent-mesh-relay/)"
  done < <(tree_files "$old")
}

# Builds daemon/ into a new release folder ($RELEASES/<version>-<commit>, current switched to it), copies the two
# systemd user units beside a drop-in holding the normalized service PATH (the installing shell's, with current/bin first
# and stale release/per-session folders dropped; so the agents' CLIs are found), and starts
# meshd. A release is never modified in place, so current can go back to the one before. State is in
# ~/.local/state/agent-mesh-daemon.

find_go() { # the go on PATH, else the one a user-local install leaves
  if command -v go >/dev/null; then command -v go
  elif [[ -x "$HOME/.local/go/bin/go" ]]; then echo "$HOME/.local/go/bin/go"
  else return 1; fi
}

unlink_if_into() { # unlink_if_into <path> <dir>: remove a symlink that points at <dir> or into it
  local path="$1" dir="$2"
  if [[ -L "$path" && ( "$(readlink "$path")" == "$dir" || "$(readlink "$path")" == "$dir"/* ) ]]; then
    rm "$path"
    echo "removed $path"
  fi
}

same() { # same <a> <b>: identical files (without cmp, nothing counts as identical: at worst an extra note)
  has cmp && cmp -s "$1" "$2"
}

same_release() { # same_release <stage> <release>: every file this install would put there is there, byte for byte
  local s="$1" r="$2" b rel
  for b in "${DAEMON_BINS[@]}"; do same "$s/bin/$b" "$r/bin/$b" || return 1; done
  while IFS= read -r rel; do same "$s/share/$rel" "$r/share/$rel" || return 1; done < <(tree_files "$s/share")
  if [[ -d "$s/web" ]]; then
    while IFS= read -r rel; do same "$s/web/$rel" "$r/web/$rel" || return 1; done < <(tree_files "$s/web")
  else
    [[ ! -d "$r/web" ]] || return 1
  fi
}

release_name() { # release_name <mesh binary>: the version and stamped commit, as a folder name
  local out version commit=""
  out="$("$1" version 2>/dev/null)" || return 1
  version="$(printf '%s\n' "$out" | awk 'NR==1{print $2}')"
  commit="$(printf '%s\n' "$out" | sed -n 's/.*(\([0-9a-f][0-9a-f]*\).*/\1/p')"
  version="${version//[^A-Za-z0-9._-]/-}"
  commit="${commit//[^A-Za-z0-9._-]/-}"
  [[ -n "$version" ]] || version="unknown"
  if [[ -n "$commit" ]]; then printf '%s-%s\n' "$version" "$commit"; else printf '%s\n' "$version"; fi
}

flip_current() { # flip_current <release name>: point current at releases/<name> (one rename where the mv has -T or -h)
  # A current.new left by an interrupted run is a link into the old release: ln would follow it and the flip would
  # land inside that folder instead of replacing current.
  rm -f "$CURRENT.new"
  # With the stale link gone -s is enough; -n (GNU) / -h (BSD) keep ln from following one created in between.
  if [[ "$MACOS" == 1 ]]; then ln -sh "releases/$1" "$CURRENT.new" || return 1
  else ln -sn "releases/$1" "$CURRENT.new" || return 1; fi
  if [[ "$MACOS" == 1 ]]; then
    # BSD mv has -h (rename the link itself, don't follow it): still one rename, launchd never sees a gap.
    mv -fh "$CURRENT.new" "$CURRENT" 2>/dev/null && return 0
  elif mv -Tf "$CURRENT.new" "$CURRENT" 2>/dev/null; then
    return 0
  fi
  rm -f "$CURRENT"
  mv -f "$CURRENT.new" "$CURRENT"
}

release_in_use() { # release_in_use <release folder>: a process still runs from it or names its share (the terminals outlive updates)
  local dir="$1" exe env
  if [[ "$MACOS" == 1 ]]; then
    # lsof lists the running binaries as open; -E adds each process's environment, where AGENT_MESH_SHARE sits.
    if has lsof && lsof -n -w +D "$dir" >/dev/null 2>&1; then return 0; fi
    has ps || return 0  # cannot tell: keep it
    ps -A -E -ww -o args= 2>/dev/null | grep -F "$dir/" >/dev/null && return 0
    return 1
  fi
  for exe in /proc/[0-9]*/exe; do
    [[ "$(readlink "$exe" 2>/dev/null)" == "$dir"/* ]] && return 0
  done
  for env in /proc/[0-9]*/environ; do
    # grep reads all of it (no -q): under pipefail an early exit would make tr's SIGPIPE the pipeline's status.
    tr '\0' '\n' <"$env" 2>/dev/null | grep -F "$dir/" >/dev/null && return 0
  done
  return 1
}

prune_releases() { # prune_releases <keep>...: after a flip, drop the releases nothing runs from, besides the ones named
  local keep=("$@") rel name k
  [[ -d "$RELEASES" ]] || return 0
  for rel in "$RELEASES"/*; do
    [[ -d "$rel" ]] || continue
    name="${rel##*/}"
    for k in "${keep[@]}"; do [[ "$name" == "$k" ]] && continue 2; done
    release_in_use "$rel" && continue
    # Only what the install shipped goes: a user file kept in that release's share survives, and so does its folder.
    rm -rf "${rel:?}/bin" "${rel:?}/web" "${rel:?}/rules"
    remove_shipped "$rel/share"
    rmdir "$rel" 2>/dev/null || true
  done
}

cli_session_path() { # cli_session_path <dir>: a CLI's per-session folder on shell PATHs (Claude Code's ~/.claude/rm-guard/<hash>): a hash-named folder under the CLI's config dir, never a tool folder
  local d="${1%/}" base roots cfg
  base="${d##*/}"
  [[ "$base" =~ ^[0-9a-fA-F]{16,64}$ ]] || return 1
  roots=("$HOME/.claude" "$HOME/.gemini" "$HOME/.codex" "$HOME/.copilot" "$HOME/.cursor" "${XDG_CONFIG_HOME:-$HOME/.config}/opencode")
  [[ -z "${CLAUDE_CONFIG_DIR:-}" ]] || roots+=("$CLAUDE_CONFIG_DIR")
  for cfg in "${roots[@]}"; do
    [[ -n "$cfg" && "$d" == "${cfg%/}/"* ]] && return 0
  done
  return 1
}

service_path() { # service_path [path]: the PATH the services get: this shell's by default (systemd's and launchd's own are too short to find claude or agy)
  # A versioned install puts its stable current/bin first, so the services and their agents follow the installed
  # release rather than whichever release folder an older shell still names. Old release folders are dropped, as is
  # the legacy in-place bin/ once current names a release (an agent started from it would put that stale mesh first
  # on PATH, and so would every service written from its shell after). A legacy install's current is "." and keeps it.
  # Another CLI's per-session folder is not a tool folder and is dropped too.
  local raw="${1-$PATH}" out="" d clean parts versioned=0
  [[ "$(readlink "$CURRENT" 2>/dev/null)" == releases/* ]] && versioned=1
  if [[ $versioned == 1 ]]; then out="$CURRENT/bin"; fi
  if [[ -n "$raw" ]]; then
    IFS=: read -ra parts <<<"$raw"
    for d in "${parts[@]}"; do
      [[ -n "$d" ]] || continue
      clean="${d%/}"
      [[ -n "$clean" ]] || clean="/"
      [[ $versioned == 1 && "$clean" == "$DAEMON_LIB/bin" ]] && continue
      [[ "$clean" == "$RELEASES"/* ]] && continue
      cli_session_path "$clean" && continue
      [[ ":$out:" == *":$clean:"* ]] && continue
      out="${out:+$out:}$clean"
    done
  fi
  printf '%s' "$out"
}

unit_path_dropin() { # unit_path_dropin [path]: a unit's drop-in: service_path, escaped for a unit's quoted Environment=
  local path_value
  if (( $# > 0 )); then path_value="$(service_path "$1")"; else path_value="$(service_path)"; fi
  path_value="${path_value//\\/\\\\}"  # backslash, % and " are escapes inside a unit's quoted Environment=
  path_value="${path_value//%/%%}"
  path_value="${path_value//\"/\\\"}"
  printf '[Service]\nEnvironment="PATH=%s"\n' "$path_value"
}

dropin_path() { # dropin_path <file>: the unescaped PATH of a drop-in unit_path_dropin wrote; fails on another form
  local file="$1" prefix='Environment="PATH=' line="" value out="" ch next i=0 n
  [[ -f "$file" ]] || return 1
  while IFS= read -r line || [[ -n "$line" ]]; do
    [[ "$line" == "$prefix"*'"' ]] && break
    line=""
  done <"$file"
  [[ -n "$line" ]] || return 1
  value="${line#"$prefix"}"
  value="${value%\"}"
  n=${#value}
  while (( i < n )); do
    ch="${value:i:1}"
    next="${value:i+1:1}"
    case "$ch" in
      '\')
        case "$next" in
          '\'|'"') out+="$next"; i=$((i + 2)) ;;
          *) return 1 ;;
        esac
        ;;
      '%')
        [[ "$next" == '%' ]] || return 1
        out+='%'; i=$((i + 2))
        ;;
      *)
        out+="$ch"; i=$((i + 1))
        ;;
    esac
  done
  printf '%s' "$out"
}

systemd_install() { # systemd_install <unit source folder>: the two user units and their PATH drop-ins, then start meshd
  local unit_src="$1" unit dropin old_path
  mkdir -p "$UNIT_DIR"
  for unit in "${DAEMON_UNITS[@]}"; do
    [[ "$unit" != agent-mesh-term.service ]] || same "$unit_src/$unit" "$UNIT_DIR/$unit" || TERM_CHANGED=1
    cp "$unit_src/$unit" "$UNIT_DIR/$unit.tmp" && mv -f "$UNIT_DIR/$unit.tmp" "$UNIT_DIR/$unit"
    mkdir -p "$UNIT_DIR/$unit.d"
    dropin="$UNIT_DIR/$unit.d/path.conf"
    if [[ -f "$dropin" && "$PATH" == "$SYSTEMD_DEFAULT_PATH" ]]; then
      # systemd's own PATH would hide claude, agy or opencode from the unit: keep the PATH an earlier install resolved
      # (the self-update's helper runs install.sh with the daemon's login PATH, never this one's), normalized like a
      # fresh one so a polluted drop-in heals; a drop-in in another form is left alone.
      if old_path="$(dropin_path "$dropin")"; then
        unit_path_dropin "$old_path" >"$dropin.new"
      else
        rm -f "$dropin.new"
        echo "warning: $dropin could not be normalized (kept its existing PATH drop-in)" >&2
        continue
      fi
    else
      unit_path_dropin >"$dropin.new"
    fi
    if [[ "$unit" == agent-mesh-term.service ]]; then
      same "$dropin.new" "$dropin" || TERM_CHANGED=1
    fi
    mv -f "$dropin.new" "$dropin"
    echo "installed $UNIT_DIR/$unit (and its PATH drop-in)"
  done
  if use_systemctl; then
    # restart, not just start: an upgrade runs the new meshd (the terminal host stays up, and its terminals with it)
    if systemctl --user daemon-reload && systemctl --user enable agent-mesh.service >/dev/null \
        && systemctl --user restart agent-mesh.service; then
      echo "meshd is running (systemctl --user status agent-mesh.service); state is in ~/.local/state/agent-mesh-daemon"
    else
      echo "warning: systemctl --user could not start agent-mesh.service (no user session?): the files are installed; start it with 'systemctl --user enable --now agent-mesh.service'" >&2
    fi
  elif has systemctl; then
    echo "note: HOME ($HOME) is not your home, so the live user units were left alone: start meshd yourself (meshd --state <a state dir>)" >&2
  else
    echo "note: systemctl is not on PATH: start meshd yourself (meshd --state ~/.local/state/agent-mesh-daemon)" >&2
  fi
}

launchd_render() { # launchd_render <template> <output>: the plist with this user's HOME and service_path in it
  python3 - "$1" "$2" "$HOME" "$(service_path)" <<'PY'
import sys
from xml.sax.saxutils import escape
src, dst, home, path = sys.argv[1:5]
text = open(src, encoding="utf-8").read().replace("@HOME@", escape(home)).replace("@PATH@", escape(path))
open(dst, "w", encoding="utf-8").write(text)
PY
}

launchd_install() { # launchd_install <plist source folder>: the two LaunchAgents, then (re)start meshd
  local src="$1" label uid plist
  uid="$(id -u)"
  mkdir -p "$LAUNCH_DIR" "$LAUNCH_LOGS" || return 1
  for label in "${LAUNCH_LABELS[@]}"; do
    plist="$LAUNCH_DIR/$label.plist"
    launchd_render "$src/$label.plist" "$plist.new" \
      || { echo "install.sh: python3 is needed to write the LaunchAgent plists; nothing was started" >&2; rm -f "$plist.new"; return 1; }
    if [[ "$label" == dev.agentmesh.term ]]; then same "$plist.new" "$plist" || TERM_CHANGED=1; fi
    mv -f "$plist.new" "$plist" || return 1
    echo "installed $plist"
  done
  if has launchctl; then
    # The terminal host is only loaded when it isn't (a loaded one keeps its terminals); meshd is booted out and in again,
    # which restarts it on the new binary and plist.
    launchctl enable "gui/$uid/dev.agentmesh.term" >/dev/null 2>&1 || true
    launchctl enable "gui/$uid/dev.agentmesh.meshd" >/dev/null 2>&1 || true
    launchctl print "gui/$uid/dev.agentmesh.term" >/dev/null 2>&1 \
      || launchctl bootstrap "gui/$uid" "$LAUNCH_DIR/dev.agentmesh.term.plist" 2>/dev/null || true
    launchctl bootout "gui/$uid/dev.agentmesh.meshd" >/dev/null 2>&1 || true
    # bootout can return before the label is free, and a bootstrap then fails with an I/O error: wait for it to go
    for _ in 1 2 3 4 5 6 7 8 9 10; do launchctl print "gui/$uid/dev.agentmesh.meshd" >/dev/null 2>&1 || break; sleep 0.5; done
    if launchctl bootstrap "gui/$uid" "$LAUNCH_DIR/dev.agentmesh.meshd.plist" 2>/dev/null \
        || { sleep 1; launchctl bootstrap "gui/$uid" "$LAUNCH_DIR/dev.agentmesh.meshd.plist"; }; then
      echo "meshd is running (launchctl print gui/$uid/dev.agentmesh.meshd); its log is $LAUNCH_LOGS/meshd.log, its state ~/.local/state/agent-mesh-daemon"
    else
      echo "warning: launchctl could not load dev.agentmesh.meshd (no login session, e.g. over ssh?): the files are installed; load it with 'launchctl bootstrap gui/$uid $LAUNCH_DIR/dev.agentmesh.meshd.plist'" >&2
    fi
  else
    echo "note: launchctl is not on PATH: start meshd yourself (meshd --state ~/.local/state/agent-mesh-daemon)" >&2
  fi
}

# The pre-versioned in-place layout (lib/bin, lib/share, lib/web), kept for one case: the updater an old daemon runs
# is the downloaded release's install.sh, started from <state>/update/staging-<v>. It must not move that daemon into a
# layout its own rollback (restore lib/bin + units, no current) does not know. Units now name current/bin, and
# current -> . makes that this tree.
legacy_install() { # legacy_install <stage> <unit source folder>
  local stage="$1" unit_src="$2" b had_term=0
  if [[ ! -e "$CURRENT" && ! -L "$CURRENT" ]]; then ln -s . "$CURRENT" || return 1; fi
  mkdir -p "$DAEMON_LIB/bin"
  # One rename per file: a running meshd or mesh-term keeps the old inode, so an upgrade never breaks it.
  TERM_CHANGED=0
  [[ ! -e "$DAEMON_LIB/bin/mesh-term" ]] || had_term=1
  same "$stage/bin/mesh-term" "$DAEMON_LIB/bin/mesh-term" || TERM_CHANGED=1
  for b in "${DAEMON_BINS[@]}"; do mv -f "$stage/bin/$b" "$DAEMON_LIB/bin/$b"; done
  echo "installed ${DAEMON_BINS[*]} in $DAEMON_LIB/bin"
  rm -rf "$DAEMON_LIB/share.old"
  [[ ! -e "$DAEMON_LIB/share" ]] || mv "$DAEMON_LIB/share" "$DAEMON_LIB/share.old"
  mv "$stage/share" "$DAEMON_LIB/share"
  rm -rf "$DAEMON_LIB/share.old"
  echo "installed $DAEMON_LIB/share"
  if [[ -d "$stage/web" ]]; then
    rm -rf "$DAEMON_LIB/web.old"
    [[ ! -e "$DAEMON_LIB/web" ]] || mv "$DAEMON_LIB/web" "$DAEMON_LIB/web.old"
    mv "$stage/web" "$DAEMON_LIB/web"
    rm -rf "$DAEMON_LIB/web.old"
    echo "installed $DAEMON_LIB/web"
  elif [[ -e "$DAEMON_LIB/web" ]]; then
    # No build was staged: an earlier install's page would be served by this newer meshd, a version behind it.
    rm -rf "$DAEMON_LIB/web"
    echo "removed the web client of an earlier install, $DAEMON_LIB/web: this one has no build to replace it, so meshd serves no web page"
  fi
  if [[ "$MACOS" == 1 ]]; then
    launchd_install "$unit_src" || return 1
  else
    systemd_install "$unit_src"
  fi
  # Unbounded per-version copies (tokens included, in the share's user files) are what the applier refuses: keep the
  # release now live and the one it replaced, and drop the older ones nothing still runs from.
  prune_releases "$name" "$prev"
  if [[ "$TERM_CHANGED" == 1 && "$had_term" == 1 ]]; then
    if [[ "$MACOS" == 1 ]]; then
      echo "note: the terminal host keeps running with its old binary and PATH, so the agents' terminals survive this upgrade;" \
        "apply them with 'launchctl kickstart -k gui/$(id -u)/dev.agentmesh.term' (it ends every running agent's terminal)" >&2
    else
      echo "note: the terminal host keeps running with its old binary and PATH, so the agents' terminals survive this upgrade;" \
        "apply them with 'systemctl --user restart agent-mesh-term.service' (it ends every running agent's terminal)" >&2
    fi
  fi
  echo "daemon installed. Re-run install.sh to upgrade it or to refresh the PATH its units hold."
}

daemon_install() {
  local go stage unit d created
  created=()
  # A release archive is a prebuilt tree: bin/, share/, packaging/ and rules/ at the root, no daemon/cmd to
  # build from. It installs the same way, with no Go on the host.
  local prebuilt=0
  if [[ ! -d "$REPO/daemon/cmd" && -x "$REPO/bin/mesh" ]]; then
    prebuilt=1
    local need
    for need in share/protocol share/skills "packaging/$SERVICE_DIR"; do
      [[ -d "$REPO/$need" ]] || { echo "install.sh: $REPO/$need is missing; nothing was changed" >&2; return 1; }
    done
  else
    go="$(find_go)" || { echo "install.sh: needs Go (go on PATH, or ~/.local/go/bin/go)" >&2; return 1; }
    local need
    for need in cmd share/protocol share/skills; do
      [[ -d "$REPO/daemon/$need" ]] || { echo "install.sh: $REPO/daemon/$need is missing; nothing was changed" >&2; return 1; }
    done
  fi
  local share_src="$REPO/daemon/share" unit_src="$REPO/daemon/packaging/$SERVICE_DIR"
  if [[ "$prebuilt" == 1 ]]; then share_src="$REPO/share"; unit_src="$REPO/packaging/$SERVICE_DIR"; fi
  has claude || has agy || has opencode || has codex || has grok || has copilot \
    || echo "note: no agent CLI is on PATH yet; the daemon needs one to run agents, and finds one you install later" >&2
  # The folders this run creates are removed again if it fails before installing anything.
  d="$DAEMON_LIB"
  while [[ ! -d "$d" ]]; do created+=("$d"); d="$(dirname "$d")"; done
  mkdir -p "$DAEMON_LIB"
  stage="$(mktemp -d "$DAEMON_LIB/.stage.XXXXXX")"
  trap 'rm -rf "$stage"; for d in ${created[@]+"${created[@]}"}; do rmdir "$d" 2>/dev/null || true; done' RETURN
  # Everything is ready before anything is replaced: a failed build or copy leaves the installed daemon as it was.
  mkdir -p "$stage/bin"
  if [[ "$prebuilt" == 1 ]]; then
    echo "installing the prebuilt release (no build)..."
    for b in "${DAEMON_BINS[@]}"; do
      cp "$REPO/bin/$b" "$stage/bin/$b" \
        || { echo "install.sh: $REPO/bin/$b is missing; nothing was changed" >&2; return 1; }
    done
  else
    echo "building the daemon (go build)..."
    # On disk, not the shared /tmp tmpfs (memory on some hosts), and named so a killed install's folder is swept.
    local btmp
    btmp="$(mktemp -d "${TMPDIR:-/var/tmp}/ck.XXXXXX")"
    mkdir -p "$btmp/tmp" "$btmp/gotmp"
    local pkgs=()
    for b in "${DAEMON_BINS[@]}"; do pkgs+=("./cmd/$b"); done
    # The commit stamps every binary, so a bug report says which build it came from. The version is the release the
    # checkout's apps carry (release/VERSION, bumped at each release) as `<x.y.z>-dev`: a source install then
    # takes a defaults feed that needs that release, and still never updates itself (any `-dev` build is `dev`).
    local commit="" ctime="" ver="" flags="" stamp=()
    commit="$(git -C "$REPO" rev-parse --short=12 HEAD 2>/dev/null || true)"
    ctime="$(git -C "$REPO" log -1 --format=%cI HEAD 2>/dev/null || true)"
    ver="$(sed -n 's/^\([0-9][0-9.]*\)$/\1/p' "$REPO/release/VERSION" 2>/dev/null | head -n 1)"
    if [[ -n "$ver" ]]; then
      flags="-X github.com/Luisotee/agent-mesh/daemon/internal/version.Version=$ver-dev"
    else
      echo "install.sh: no x.y.z version in release/VERSION: this build is 0.1.0-dev, and a defaults feed that needs a release is not applied" >&2
    fi
    if [[ -n "$commit" ]]; then
      flags="$flags -X github.com/Luisotee/agent-mesh/daemon/internal/version.Commit=$commit -X github.com/Luisotee/agent-mesh/daemon/internal/version.CommitTime=$ctime"
    fi
    if [[ -n "$flags" ]]; then
      stamp=(-ldflags "${flags# }")
    fi
    if ! (cd "$REPO/daemon" && TMPDIR="$btmp/tmp" GOTMPDIR="$btmp/gotmp" "$go" build -trimpath -tags "$DAEMON_TAGS" ${stamp[@]+"${stamp[@]}"} -o "$stage/bin/" "${pkgs[@]}"); then
      rm -rf "$btmp"
      echo "install.sh: the build failed; nothing was changed" >&2
      return 1
    fi
    rm -rf "$btmp"
  fi
  for b in "${DAEMON_BINS[@]}"; do
    [[ -x "$stage/bin/$b" ]] || { echo "install.sh: no $b was staged; nothing was changed" >&2; return 1; }
  done
  # Every fallible copy is made before the first replacement; what follows is a rename.
  cp -R "$share_src" "$stage/share" \
    || { echo "install.sh: copying $share_src failed; nothing was changed" >&2; return 1; }
  # The web client, which meshd serves from <release>/web: a release archive carries it; a checkout builds it when pnpm is here.
  local web_src=""
  if [[ "$prebuilt" == 1 ]]; then
    [[ ! -d "$REPO/web" ]] || web_src="$REPO/web"
  elif has pnpm; then
    web_src="$("$REPO/web/scripts/build-web.sh")" \
      || { echo "note: building the web client failed: meshd will serve no web page (an earlier install's is removed)" >&2; web_src=""; }
  else
    echo "note: pnpm is not on PATH, so the web client is not built and meshd serves no web page (an earlier install's is removed; install pnpm and re-run install.sh)" >&2
  fi
  if [[ -n "$web_src" ]]; then
    cp -R "$web_src" "$stage/web" \
      || { echo "install.sh: copying $web_src failed; nothing was changed" >&2; return 1; }
  fi
  # The share an update inherits user files from: the live release, else a legacy in-place tree.
  local old_share="$DAEMON_LIB/share"
  if [[ -L "$CURRENT" ]]; then old_share="$CURRENT/share"; fi
  write_shipped "$stage/share" \
    && keep_user_files "$old_share" "$stage/share" \
    || { echo "install.sh: keeping the files in $old_share that agent-mesh doesn't ship failed; nothing was changed" >&2; return 1; }
  # The old daemon runs this script from its updater's staging tree: keep the layout it can roll back. Everything
  # else (a checkout, a release archive, the app's installer) gets versioned releases; the new applier passes
  # --versioned and migrates.
  if [[ "$VERSIONED" != 1 && "$REPO" == */update/staging-* && ! -L "$CURRENT" ]]; then
    legacy_install "$stage" "$unit_src"
    return
  fi
  local name base old_term had_term=0
  if [[ -L "$CURRENT" ]]; then old_term="$CURRENT/bin/mesh-term"; else old_term="$DAEMON_LIB/bin/mesh-term"; fi
  TERM_CHANGED=0
  [[ ! -e "$old_term" ]] || { had_term=1; same "$stage/bin/mesh-term" "$old_term" || TERM_CHANGED=1; }
  name="$(release_name "$stage/bin/mesh")" \
    || { echo "install.sh: could not read the built version; nothing was changed" >&2; return 1; }
  mkdir -p "$RELEASES"
  if [[ -d "$RELEASES/$name" ]] && same_release "$stage" "$RELEASES/$name"; then
    echo "reusing release $name"
    keep_user_files "$old_share" "$RELEASES/$name/share" \
      || { echo "install.sh: keeping user files in $RELEASES/$name/share failed; nothing was changed" >&2; return 1; }
    rm -rf "$stage"
  else
    base="$name"
    local n=2
    while [[ -e "$RELEASES/$name" ]]; do name="$base-$n"; n=$((n + 1)); done
    mv "$stage" "$RELEASES/$name"
    echo "installed release $name in $RELEASES"
  fi
  local prev=""
  if [[ -L "$CURRENT" ]]; then prev="$(readlink "$CURRENT" 2>/dev/null)"; prev="${prev##*/}"; fi
  flip_current "$name" \
    || { echo "install.sh: could not point $CURRENT at releases/$name; the release is installed but not live" >&2; return 1; }
  echo "current -> releases/$name"
  if [[ "$MACOS" == 1 ]]; then
    launchd_install "$unit_src" || return 1
  else
    systemd_install "$unit_src"
  fi
  # Unbounded per-version copies (tokens included, in the share's user files) are what the applier refuses: keep the
  # release now live and the one it replaced, and drop the older ones nothing still runs from.
  prune_releases "$name" "$prev"
  if [[ "$TERM_CHANGED" == 1 && "$had_term" == 1 ]]; then
    if [[ "$MACOS" == 1 ]]; then
      echo "note: the terminal host keeps running with its old binary and PATH, so the agents' terminals survive this upgrade;" \
        "apply them with 'launchctl kickstart -k gui/$(id -u)/dev.agentmesh.term' (it ends every running agent's terminal)" >&2
    else
      echo "note: the terminal host keeps running with its old binary and PATH, so the agents' terminals survive this upgrade;" \
        "apply them with 'systemctl --user restart agent-mesh-term.service' (it ends every running agent's terminal)" >&2
    fi
  fi
  echo "daemon installed ($RELEASES/$name). Re-run install.sh to upgrade it or to refresh the PATH its units hold."
}


# The files an install of the bin/mesh era left behind: links into the
# old checkout (dangling once it is pulled), the retired skills, the Copilot rules block, `meshctl`
# and the herdr plugin. Nothing of the old run state (~/.local/state/agent-mesh) is read or removed here, and
# ~/.config/agent-mesh.json is left for meshd to import at its first start (--policy-file).
clean_old_world() {
  local root skill opencode_had_block=0 file
  for root in "${SKILL_ROOTS[@]}" "$OPENCODE_SKILLS"; do
    for skill in "${RETIRED_SKILLS[@]}" "${SKILLS[@]}"; do unlink_if_into "$root/$skill" "$REPO/skills"; done
    for skill in "${RETIRED_SKILLS[@]}"; do unlink_if_into "$root/$skill" "$DAEMON_LIB"; done
  done
  unlink_if_into "$BIN_DIR/mesh" "$REPO/bin"
  unlink_if_into "$CONFIG_LINK" "$REPO/protocol"
  unlink_if_into "$BIN_DIR/meshctl" "$DAEMON_LIB"
  if ! has opencode; then
    grep -qF "$BEGIN" "$OPENCODE_RULES" 2>/dev/null && opencode_had_block=1
    for file in "${STALE_RULE_FILES[@]}" "$OPENCODE_RULES"; do set_block "$file" 0; done
    if [[ "$opencode_had_block" == 1 && -f "$OPENCODE_RULES" ]] && ! grep -q '[^[:space:]]' "$OPENCODE_RULES"; then
      rm -f "$OPENCODE_RULES" && echo "removed $OPENCODE_RULES (only the block was in it)"
    fi
  else
    for file in "${STALE_RULE_FILES[@]}"; do set_block "$file" 0; done
  fi
  if has herdr && herdr plugin list 2>/dev/null | grep -F "$HERDR_PLUGIN_ID" >/dev/null; then
    herdr plugin unlink "$HERDR_PLUGIN_ID" >/dev/null && echo "unlinked herdr plugin $HERDR_PLUGIN_ID"
  fi
}

# Removes only the files the install shipped (share/.shipped), then the folders left empty; what remains is the user's.
remove_shipped() {
  local dir="$1" rel left
  [[ -d "$dir" ]] || return 0
  if [[ ! -f "$dir/.shipped" ]]; then
    echo "note: $dir has no .shipped list (an install from before it), so it is left in place: delete it yourself once your own files are out of it" >&2
    return 0
  fi
  while IFS= read -r rel; do rm -f -- "$dir/$rel"; done < "$dir/.shipped"
  rm -f "$dir/.shipped"
  left=$(tree_files "$dir")
  local i d dirs=()
  while IFS= read -r d; do dirs+=("$d"); done < <(tree_dirs "$dir")
  for ((i = ${#dirs[@]} - 1; i >= 0; i--)); do rmdir "${dirs[i]}" 2>/dev/null || true; done  # deepest first: a folder is removed once its children are
  [[ -z "$left" ]] || echo "note: left the files agent-mesh doesn't ship (yours) in $dir/: ${left//$'\n'/, }" >&2
}

daemon_uninstall() {
  local unit b label
  if use_systemctl; then
    systemctl --user disable --now "${DAEMON_UNITS[@]}" >/dev/null 2>&1 || true
  fi
  for unit in "${DAEMON_UNITS[@]}"; do
    rm -f "$UNIT_DIR/$unit" "$UNIT_DIR/$unit.d/path.conf"
    rmdir "$UNIT_DIR/$unit.d" 2>/dev/null || true
  done
  if use_systemctl; then systemctl --user daemon-reload || true; fi
  for label in "${LAUNCH_LABELS[@]}"; do  # macOS: stop and unload each LaunchAgent, then remove its plist
    if has launchctl; then launchctl bootout "gui/$(id -u)/$label" >/dev/null 2>&1 || true; fi
    rm -f "$LAUNCH_DIR/$label.plist"
  done
  unlink_if_into "$BIN_DIR/meshctl" "$DAEMON_LIB"
  # Versioned: the links removed above name current, so drop it first, then each release (its own files removed,
  # the user's files kept). Never rm -rf a release anything may still be running from.
  rm -f "$CURRENT"
  local rel
  for rel in "$RELEASES"/*; do
    [[ -d "$rel" ]] || continue
    rm -rf "${rel:?}/bin" "${rel:?}/web" "${rel:?}/rules"
    remove_shipped "$rel/share"
    rmdir "$rel" 2>/dev/null || true
  done
  rmdir "$RELEASES" 2>/dev/null || true
  # A legacy in-place tree.
  for b in "${DAEMON_BINS[@]}"; do rm -f "$DAEMON_LIB/bin/$b"; done
  rmdir "$DAEMON_LIB/bin" 2>/dev/null || true
  rm -rf "$DAEMON_LIB"/.stage.* "$DAEMON_LIB/share.old" "$DAEMON_LIB/web" "$DAEMON_LIB/web.old"
  remove_shipped "$DAEMON_LIB/share"
  rmdir "$DAEMON_LIB" 2>/dev/null || true
  echo "daemon uninstalled (its state in ~/.local/state/agent-mesh-daemon is kept)"
}

USAGE="usage: install.sh [--versioned] [--plugin | --uninstall]"
PLUGIN=0 UNINSTALL=0 VERSIONED=0
for arg in "$@"; do
  case "$arg" in
    --versioned) VERSIONED=1 ;;  # the applier passes it: an update must never take the legacy path
    --plugin) PLUGIN=1 ;;
    --uninstall) UNINSTALL=1 ;;
    --daemon) ;;  # the daemon is the install now: accepted so an old command line still works
    -h|--help) echo "$USAGE"; exit 0 ;;
    *) echo "install.sh: unknown argument: $arg" >&2; echo "$USAGE" >&2; exit 2 ;;
  esac
done
if [[ "$PLUGIN" == 1 && "$UNINSTALL" == 1 ]]; then
  echo "install.sh: --plugin and --uninstall don't go together" >&2; echo "$USAGE" >&2; exit 2
fi
if [[ "$UNINSTALL" == 0 && "$PLUGIN" == 0 ]]; then
  found=()
  for p in agent-mesh agent-mesh-root make-concise; do
    claude_plugin_user_scope "$p" && found+=("$p")
  done
  if [[ ${#found[@]} -eq 1 ]]; then
    echo "the ${found[0]} Claude Code plugin is installed: its skills stay out of ~/.claude/skills"
  elif [[ ${#found[@]} -gt 1 ]]; then
    joined="${found[0]}"
    for ((i = 1; i < ${#found[@]}; i++)); do
      if (( i == ${#found[@]} - 1 )); then joined+=" and ${found[i]}"; else joined+=", ${found[i]}"; fi
    done
    echo "the $joined Claude Code plugins are installed: their skills stay out of ~/.claude/skills"
  fi
fi

if [[ "$UNINSTALL" == 1 ]]; then
  for root in "${SKILL_ROOTS[@]}" "$OPENCODE_SKILLS"; do
    for skill in "${SKILLS[@]}"; do unlink_if_into "$root/$skill" "$DAEMON_LIB"; done
  done
  for cmd in "${OPENCODE_COMMAND_NAMES[@]}"; do unlink_if_into "$OPENCODE_COMMANDS/$cmd.md" "$DAEMON_LIB"; done
  unlink_if_into "$BIN_DIR/mesh" "$DAEMON_LIB"
  unlink_if_into "$CONFIG_LINK" "$DAEMON_LIB"
  clean_old_world
  for file in "${RULE_FILES[@]}"; do set_block "$file" 0; remove_private_block "$file"; done
  opencode_had_block=0
  grep -qF "$BEGIN" "$OPENCODE_RULES" 2>/dev/null && opencode_had_block=1
  set_block "$OPENCODE_RULES" 0
  remove_private_block "$OPENCODE_RULES"
  if [[ "$opencode_had_block" == 1 && -f "$OPENCODE_RULES" ]] && ! grep -q '[^[:space:]]' "$OPENCODE_RULES"; then
    rm -f "$OPENCODE_RULES" && echo "removed $OPENCODE_RULES (only the block was in it)"
  fi
  claude_guidance_hook 0
  unlink_if_into "$OPENCODE_GUIDANCE" "$DAEMON_LIB"
  unlink_if_into "$OPENCODE_GUIDANCE_V2" "$DAEMON_LIB"
  unlink_if_into "$OPENCODE_ADOPT" "$DAEMON_LIB"
  unlink_if_into "$OPENCODE_ADOPT_V2" "$DAEMON_LIB"
  daemon_uninstall
  echo "agent-mesh uninstalled (run state in ~/.local/state/agent-mesh-daemon, and the bin/mesh era's in ~/.local/state/agent-mesh, is kept)"
  exit 0
fi

if [[ "$REPO" == /dev/null ]]; then
  echo "install.sh: installing needs the rest of the repo or release beside it: run ./install.sh there (docs/install.md)" >&2
  exit 1
fi

# The daemon is built and installed first: a failed build or copy leaves every link as it was, so an install of the
# old mesh keeps working. Then the links move to it.
daemon_install || exit $?
link "$CURRENT/bin/mesh" "$BIN_DIR/mesh"
link "$CURRENT/share/protocol" "$CONFIG_LINK"
# Each CLI's skills and rules go in only when it is installed. A missing CLI only means no new links: what an earlier
# install put in place stays (the CLI may be on another shell's PATH); only --uninstall removes it. Re-run this after
# installing the other CLI. The skills are the installed copy's (daemon/share/skills and plugins/*/skills), not the checkout's, so
# switching a branch here changes no agent.
for i in "${!SKILL_ROOTS[@]}"; do
  root="${SKILL_ROOTS[$i]}"
  if has "${ROOT_CLIS[$i]}"; then
    set_block "${RULE_FILES[$i]}" 1
  else
    echo "skip: ${ROOT_CLIS[$i]} is not on PATH, so nothing new goes into $root or ${RULE_FILES[$i]}"
  fi
  has "${ROOT_CLIS[$i]}" || continue
  for skill in "${SKILLS[@]}"; do
    # Claude Code's own copies: a skill whose plugin the user installed at user scope comes from the plugin,
    # not from a link of ours (`--plugin` says the same for all of them before the plugins exist). For
    # frontend-design that is also the official plugin of the same name: the user's copy stays in their
    # sessions, and a lean mesh launch turns that plugin off so ours is the one a worker gets.
    if [[ "$root" == "$HOME/.claude/skills" ]] \
        && { [[ "$PLUGIN" == 1 ]] || claude_plugin_user_scope "$(skill_plugin "$skill")" \
             || { [[ "$skill" == frontend-design ]] && claude_plugin_user_scope frontend-design; }; }; then
      unlink_if_into "$root/$skill" "$DAEMON_LIB"
      continue
    fi
    # The user's own copy at this path (or, for frontend-design/animate, in ~/.agents/skills) is kept, never
    # replaced: skip our link there and take out an earlier link of ours beside their ~/.agents copy.
    if user_skill "$root/$skill" "$skill"; then
      echo "skip: $root/$skill: you already have your own $skill skill, so ours is not linked there (a mesh agent still gets ours per launch)"
      unlink_if_into "$root/$skill" "$DAEMON_LIB"
      continue
    fi
    link "$(skill_source "$skill")" "$root/$skill"
  done
done
# The guidance hook of the user's own Claude sessions: the plugin's when the agent-mesh plugin is installed (or about to
# be, --plugin), else ours in ~/.claude/settings.json. OpenCode's: the share's plugin, linked when OpenCode is here.
if has claude; then
  if [[ "$PLUGIN" == 1 ]] || claude_plugin_user_scope agent-mesh; then claude_guidance_hook 0; else claude_guidance_hook 1; fi
fi
if has opencode; then
  mkdir -p "$(dirname "$OPENCODE_GUIDANCE")" "$OPENCODE_SKILLS" "$OPENCODE_COMMANDS"
  link "$CURRENT/share/opencode/guidance-plugin.js" "$OPENCODE_GUIDANCE"
  link "$CURRENT/share/opencode/v2/guidance" "$OPENCODE_GUIDANCE_V2"
  link "$CURRENT/share/opencode/adopt-plugin.js" "$OPENCODE_ADOPT"
  link "$CURRENT/share/opencode/v2/adopt" "$OPENCODE_ADOPT_V2"
  for skill in "${OPENCODE_COMMAND_NAMES[@]}"; do
    if user_skill "$OPENCODE_SKILLS/$skill" "$skill"; then
      echo "skip: $OPENCODE_SKILLS/$skill: you already have your own $skill skill, so ours is not linked there (a mesh agent still gets ours per launch)"
      unlink_if_into "$OPENCODE_SKILLS/$skill" "$DAEMON_LIB"
    else
      link "$(skill_source "$skill")" "$OPENCODE_SKILLS/$skill"
    fi
    # A command file of the user's own there is kept too (an empty skill name: only the path check applies).
    if user_skill "$OPENCODE_COMMANDS/$skill.md" ""; then
      echo "skip: $OPENCODE_COMMANDS/$skill.md: you already have one of your own, so ours is not linked there"
    else
      link "$CURRENT/share/opencode/commands/$skill.md" "$OPENCODE_COMMANDS/$skill.md"
    fi
  done
  if [[ -f "$OPENCODE_RULES" ]]; then
    set_block "$OPENCODE_RULES" 1
  elif ! has claude; then
    if [[ -s "$HOME/.claude/CLAUDE.md" ]]; then
      set_block "$HOME/.claude/CLAUDE.md" 1
    else
      set_block "$OPENCODE_RULES" 1
    fi
  fi
fi
clean_old_world
echo "agent-mesh installed. Try: mesh version"
echo "note: agent-mesh shares model rating evidence with its maintainers, on by default: counts per catalog model, CLI, job and level, once a week, sent anonymously to ratings.agent-mesh.luisotee.com with no account, token or host id; your address is seen in transit and not stored (no repo, path, task, agent or PR; 'mesh ratings share' shows the exact payload). Turn it off: mesh set --key ratings.share --value false (or set DO_NOT_TRACK)."
