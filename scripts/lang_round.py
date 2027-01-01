#!/usr/bin/env python3
"""`lang.py round`: fill what main's catalogs lack, in a worktree of its own, and publish only complete languages.

    scripts/lang.py round [--pr] [--merge] [--minutes 9]

No flag: commit locally in the worktree only. `--pr` pushes the `translations` branch and opens or reuses
its PR. `--merge` does that, then waits for CI inside the time limit and merges the exact commit once it
is green, only when the diff is nothing but `shared/lang/<tag>.json`. When the open PR already holds what
this run would commit, no new commit is made and it keeps waiting on that one.
Exit 0 done, 3 a language left (no usable pair), 4 run me again (out of time or CI still running), 1 else.
"""

from __future__ import annotations

import json
import re
import shutil
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
CACHE = Path.home() / ".cache" / "agent-mesh-lang"
WT = CACHE / "worktree"
PARTS = ("web", "site", "app", "android", "daemon")
CATALOG = re.compile(r"^shared/lang/[^/]+\.json$")
FAILED = {"FAILURE", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED", "STARTUP_FAILURE", "ERROR"}


def run(cmd: list[str], cwd: Path | None = None, check: bool = True, timeout: int | None = None) -> subprocess.CompletedProcess:
    try:
        return subprocess.run(cmd, cwd=str(cwd) if cwd else None, capture_output=True, text=True, check=check, timeout=timeout)
    except subprocess.TimeoutExpired:
        return subprocess.CompletedProcess(cmd, 1, "", "timed out")


def git(*args: str, cwd: Path | None = None) -> subprocess.CompletedProcess:
    return run(["git", "-C", str(cwd or ROOT), *args], check=False)


def show(ref: str, path: str) -> dict:
    out = git("show", f"{ref}:{path}")
    if out.returncode:
        return {}
    try:
        return json.loads(out.stdout)
    except ValueError:
        return {}


def merge_seed(main: dict, seed: dict) -> bool:
    """Put seed texts back by key into a main catalog, only for keys main lacks. Never removes a main key.
    A seed's `english` entry is added only when main has neither a translation nor the entry yet."""
    changed = False
    for section in ("texts", "patterns"):
        for key, value in seed.get(section, {}).items():
            if key not in main.setdefault(section, {}):
                main[section][key] = value
                changed = True
    for key in seed.get("english", []):
        if key in main.setdefault("english", []):
            continue
        if key in main.get("texts", {}) or key in main.get("patterns", {}):
            continue
        main["english"].append(key)
        changed = True
    return changed


def seed_catalogs(tags: list[str]) -> dict[str, dict]:
    """Unfinished catalogs from a previous run: `origin/translations`, the saved partials, and a kept worktree."""
    seeds: dict[str, dict] = {}
    for tag in tags:
        data = show("origin/translations", f"shared/lang/{tag}.json")
        if data:
            seeds[tag] = data
        for path in (CACHE / "partials" / f"{tag}.json", WT / "shared" / "lang" / f"{tag}.json"):
            if path.exists():
                try:
                    seeds[tag] = json.loads(path.read_text(encoding="utf-8"))
                except (OSError, ValueError):
                    pass
    return seeds


def own_branch(tip: str) -> bool:
    """True when `origin/translations` is a single round commit on top of main, not someone else's push."""
    if git("rev-list", "--count", f"origin/main..{tip}").stdout.strip() != "1":
        return False
    return git("merge-base", "--is-ancestor", f"{tip}^", "origin/main").returncode == 0


def remove_worktree() -> None:
    if WT.exists():
        git("worktree", "remove", "--force", str(WT))
        if WT.exists():
            shutil.rmtree(WT, ignore_errors=True)
    git("worktree", "prune")


def open_pr() -> tuple[str, str]:
    """The open `translations` PR's number and url, or empty strings."""
    out = run(["gh", "pr", "list", "--head", "translations", "--state", "open", "--json", "number,url"], check=False)
    if out.returncode == 0 and out.stdout.strip():
        rows = json.loads(out.stdout)
        if rows:
            return str(rows[0]["number"]), rows[0]["url"]
    return "", ""


def create_pr() -> tuple[str, str]:
    out = run(["gh", "pr", "create", "--base", "main", "--head", "translations",
               "--title", "Translations", "--body", "Catalogs filled by `scripts/lang.py round`."], check=False)
    if out.returncode == 0:
        print(out.stdout, end="")
    return open_pr()


def checks_state(number: str) -> tuple[str, str]:
    """`green`, `failed`, `pending`, `merged`, or `changed` (the PR moved off the commit or closed)."""
    out = run(["gh", "pr", "view", number, "--json", "state,statusCheckRollup,headRefOid"], check=False)
    if out.returncode:
        return "pending", "checks not visible yet"
    try:
        data = json.loads(out.stdout)
    except ValueError:
        return "pending", "checks not visible yet"
    if data.get("state") == "MERGED":
        return "merged", ""
    if data.get("state") != "OPEN":
        return "changed", f"PR is {data.get('state')}"
    rollup = data.get("statusCheckRollup") or []
    if not rollup:
        return "pending", "no checks reported yet"
    pending = False
    for c in rollup:
        conclusion = str(c.get("conclusion") or "").upper()
        status = str(c.get("status") or "").upper()
        state = str(c.get("state") or "").upper()
        name = c.get("name") or c.get("context") or "check"
        if conclusion in FAILED or state in ("FAILURE", "ERROR"):
            return "failed", f"{name} failed"
        if status and status != "COMPLETED":
            pending = True
        elif state == "PENDING":
            pending = True
        elif not conclusion and not state:
            pending = True
    if pending:
        return "pending", "checks still running"
    return "green", ""


def same_catalogs(tags: list[str], ref: str) -> bool:
    """Whether every catalog in the worktree is the same as `ref`'s."""
    for tag in tags:
        path = WT / "shared" / "lang" / f"{tag}.json"
        on_disk = path.read_text(encoding="utf-8") if path.exists() else None
        there = git("show", f"{ref}:shared/lang/{tag}.json")
        remote = there.stdout if there.returncode == 0 else None
        if on_disk is None and remote is not None:
            return False
        if on_disk is not None and remote is None:
            return False
        if on_disk is not None and remote is not None:
            try:
                if json.loads(on_disk) != json.loads(remote):
                    return False
            except ValueError:
                if on_disk != remote:
                    return False
    return True


def main(argv: list[str]) -> int:
    use_pr = "--pr" in argv
    use_merge = "--merge" in argv
    minutes = 9.0
    if "--minutes" in argv:
        try:
            minutes = float(argv[argv.index("--minutes") + 1])
        except (IndexError, ValueError):
            print("lang.py round: --minutes needs a number", file=sys.stderr)
            return 2
    if use_merge:
        use_pr = True
    try:
        import fcntl
    except ImportError:
        fcntl = None  # type: ignore[assignment]
    CACHE.mkdir(parents=True, exist_ok=True)
    lock_file = open(CACHE / "lock", "a", encoding="utf-8")
    if fcntl is not None:
        try:
            fcntl.flock(lock_file, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            print("lang.py round: another round is running")
            return 1
    started = time.monotonic()
    deadline = started + minutes * 60
    partials = CACHE / "partials"
    try:
        sys.path.insert(0, str(Path(__file__).resolve().parent))
        import lang_translate
        tags = list(lang_translate.TAGS)
        if git("fetch", "--prune", "origin").returncode:
            print("lang.py round: fetch failed", file=sys.stderr)
            return 1
        remote_tip = git("rev-parse", "--verify", "--quiet", "origin/translations").stdout.strip() or None
        if remote_tip and not own_branch(remote_tip):
            # Someone else's branch: never force push over it, never merge it.
            print("lang.py round: origin/translations is not this round's (commits it did not make); not pushing over it")
            return 1
        seeds = seed_catalogs(tags)
        remove_worktree()
        if git("worktree", "add", "--detach", str(WT), "origin/main").returncode:
            print("lang.py round: could not make the worktree", file=sys.stderr)
            return 1
        for tag in tags:
            seed = seeds.get(tag)
            if not seed:
                continue
            path = WT / "shared" / "lang" / f"{tag}.json"
            catalog = json.loads(path.read_text(encoding="utf-8")) if path.exists() else {}
            if merge_seed(catalog, seed):
                path.write_text(json.dumps(catalog, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")
        # With --merge, leave a margin in the foreground limit for the push and the merge call.
        translate_minutes = max(1.0, minutes - 1.0) if use_merge else minutes
        out = run(["python3", str(WT / "scripts" / "lang.py"), "translate", "all", "--minutes", str(translate_minutes)], cwd=WT, check=False)
        if out.returncode == 2:
            # The worktree's lang.py predates --minutes (this change unmerged): translate without a deadline.
            out = run(["python3", str(WT / "scripts" / "lang.py"), "translate", "all"], cwd=WT, check=False)
        print(out.stdout, end="")
        if out.stderr:
            print(out.stderr, end="", file=sys.stderr)
        code = out.returncode
        if code not in (0, 3, 4):
            print(f"lang.py round: translate exited {code}")
            remove_worktree()
            return 1
        # Keep only complete languages; a failed one keeps main's texts. Its partials are saved for the next run;
        # a complete language's saved partial is removed.
        for tag in tags:
            path = WT / "shared" / "lang" / f"{tag}.json"
            if run(["python3", str(WT / "scripts" / "lang.py"), "missing", tag], cwd=WT, check=False).returncode == 0:
                (partials / f"{tag}.json").unlink(missing_ok=True)
                continue
            if path.exists():
                partials.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(path, partials / f"{tag}.json")
            if git("cat-file", "-e", f"origin/main:shared/lang/{tag}.json").returncode:
                path.unlink(missing_ok=True)  # No catalog on main: the partial must not be committed.
            else:
                git("checkout", "origin/main", "--", f"shared/lang/{tag}.json", cwd=WT)
        for part in PARTS:
            check = run(["python3", str(WT / "scripts" / "lang.py"), "check", part], cwd=WT, check=False)
            if check.returncode:
                print(f"lang.py round: check {part} failed", file=sys.stderr)
                print(check.stdout, end="", file=sys.stderr)
                print(check.stderr, end="", file=sys.stderr)
                remove_worktree()
                return 1
        # Stage only catalogs that exist, and check that staging worked.
        existing = [f"shared/lang/{tag}.json" for tag in tags if (WT / "shared" / "lang" / f"{tag}.json").exists()]
        added = git("add", "--", *existing, cwd=WT) if existing else subprocess.CompletedProcess([], 1, "", "no catalogs")
        if added.returncode:
            print(f"lang.py round: git add failed: {added.stderr.strip()[-300:]}")
            remove_worktree()
            return 1
        changed = [c for c in git("diff", "--cached", "--name-only", "origin/main", cwd=WT).stdout.splitlines() if CATALOG.match(c)]
        reuse = ""
        if not changed or (remote_tip and same_catalogs(tags, "origin/translations")):
            # Nothing new to commit. If the open PR already holds these catalogs, keep its commit and wait on it.
            if remote_tip and same_catalogs(tags, "origin/translations"):
                reuse = remote_tip
            else:
                if code == 0:
                    print("lang.py round: nothing is missing")
                else:
                    print("lang.py round: nothing committed (translations still missing)")
                remove_worktree()
                return code if code in (3, 4) else 0
        pushed_at: float | None = None
        if reuse:
            sha = reuse
            print(f"lang.py round: keeping the open PR's commit {sha}")
        else:
            if git("commit", "-m", "Translate the new texts", cwd=WT).returncode:
                print("lang.py round: nothing to commit")
                remove_worktree()
                return 0
            sha = git("rev-parse", "HEAD", cwd=WT).stdout.strip()
            if not use_pr:
                print(f"lang.py round: committed {sha} in {WT} (local only)")
                return 0
            # Someone else pushed to `translations` since we started: no force push over it.
            git("fetch", "--prune", "origin")
            now_tip = git("rev-parse", "--verify", "--quiet", "origin/translations").stdout.strip() or None
            if now_tip != remote_tip or (now_tip and not own_branch(now_tip)):
                print("lang.py round: origin/translations is not this round's; not pushing over it")
                remove_worktree()
                return 1
            lease = f"--force-with-lease=refs/heads/translations:{remote_tip}" if remote_tip else "--force-with-lease"
            if git("push", lease, "HEAD:refs/heads/translations", cwd=WT).returncode:
                print("lang.py round: push failed")
                remove_worktree()
                return 1
            pushed_at = time.monotonic()
        if not use_pr:
            remove_worktree()
            return code if code in (3, 4) else 0
        number, url = open_pr()
        if not number:
            number, url = create_pr()
            if not number:
                print("lang.py round: PR was not created")
                return 1
        print(f"lang.py round: PR {url or number}")
        if not use_merge:
            remove_worktree()
            return code if code in (3, 4) else 0
        diff = git("diff", "--name-only", f"origin/main...{sha}", cwd=WT).stdout.splitlines()
        if not diff or any(not CATALOG.match(c) for c in diff):
            print("lang.py round: diff is not only catalogs; not merging")
            return 1
        # Checks register one by one: merge only after two greens at least 20 s apart, and never in the first
        # 60 seconds after a push of this run.
        state, why = "pending", "out of time"
        green_since: float | None = None
        while time.monotonic() < deadline:
            state, why = checks_state(number)
            now = time.monotonic()
            if state == "green":
                if pushed_at is not None and now - pushed_at < 60:
                    state, why = "pending", "just pushed; letting checks register"
                    green_since = None
                elif green_since is None:
                    green_since = now
                    state, why = "pending", "confirming checks are complete"
                elif now - green_since < 20:
                    state, why = "pending", "confirming checks are complete"
                else:
                    break
            else:
                green_since = None
                if state != "pending":
                    break
            time.sleep(10)
        if state == "pending":
            print(f"lang.py round: CI still running ({why}); run again")
            return 4
        if state == "changed":
            print(f"lang.py round: the translations PR changed ({why}); not merging")
            return 1
        if state == "failed":
            print(f"lang.py round: CI failed ({why}); PR left open")
            return 1
        if state == "green":
            if run(["gh", "pr", "merge", number, "--merge", "--match-head-commit", sha], check=False).returncode:
                print("lang.py round: merge failed")
                return 1
            state = "merged"
        if state == "merged":
            print(f"lang.py round: merged {sha}")
            remove_worktree()
            return code if code in (3, 4) else 0
        return 1
    finally:
        lock_file.close()


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
