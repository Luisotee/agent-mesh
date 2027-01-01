#!/usr/bin/env python3
"""`lang.py round`: fill what main's catalogs lack, in a worktree of its own, and publish only complete languages.

    scripts/lang.py round [--pr] [--merge] [--minutes 9]

No flag: commit locally in the worktree only. `--pr` pushes the `translations` branch and opens or reuses
its PR. `--merge` does that, then merges the exact commit once CI is green, only when the diff is nothing
but `shared/lang/<tag>.json`. Exit 0 done, 3 a language left (no usable pair), 4 out of time, 1 anything else.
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
    """Put seed texts back by key into a main catalog, only for keys main lacks. Never removes a main key."""
    changed = False
    for section in ("texts", "patterns"):
        for key, value in seed.get(section, {}).items():
            if key not in main.setdefault(section, {}):
                main[section][key] = value
                changed = True
    for key in seed.get("english", []):
        if key not in main.setdefault("english", []):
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
    try:
        sys.path.insert(0, str(Path(__file__).resolve().parent))
        import lang_translate
        tags = list(lang_translate.TAGS)
        if git("fetch", "--prune", "origin").returncode:
            print("lang.py round: fetch failed", file=sys.stderr)
            return 1
        remote_tip = git("rev-parse", "--verify", "--quiet", "origin/translations").stdout.strip() or None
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
        # With --merge, leave room in the 10-minute foreground limit for the push, CI and merge.
        translate_minutes = max(1.0, minutes - 1.5) if use_merge else minutes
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
        # Keep only complete languages; a failed one keeps main's texts, but its partials are saved for the next run.
        partials = CACHE / "partials"
        for tag in tags:
            if run(["python3", str(WT / "scripts" / "lang.py"), "missing", tag], cwd=WT, check=False).returncode:
                path = WT / "shared" / "lang" / f"{tag}.json"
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
        git("add", *[f"shared/lang/{tag}.json" for tag in tags], cwd=WT)
        changed = git("diff", "--cached", "--name-only", "origin/main", cwd=WT).stdout.splitlines()
        changed = [c for c in changed if CATALOG.match(c)]
        if not changed:
            print("lang.py round: nothing is missing")
            remove_worktree()
            return code if code in (3, 4) else 0
        if git("commit", "-m", "Translate the new texts", cwd=WT).returncode:
            print("lang.py round: nothing to commit")
            return 0
        sha = git("rev-parse", "HEAD", cwd=WT).stdout.strip()
        if not use_pr:
            print(f"lang.py round: committed {sha} in {WT} (local only)")
            return 0
        # Someone else pushed to `translations` since we started, or it holds commits this round did not make:
        # no force push over it.
        git("fetch", "--prune", "origin")
        now_tip = git("rev-parse", "--verify", "--quiet", "origin/translations").stdout.strip() or None
        if now_tip != remote_tip or (now_tip and not own_branch(now_tip)):
            print("lang.py round: origin/translations is not this round's; not pushing over it")
            return 1
        lease = f"--force-with-lease=refs/heads/translations:{remote_tip}" if remote_tip else "--force-with-lease"
        if git("push", lease, f"HEAD:refs/heads/translations", cwd=WT).returncode:
            print("lang.py round: push failed")
            return 1
        pr = run(["gh", "pr", "list", "--head", "translations", "--state", "open", "--json", "number,url"],
                 check=False)
        number, url = "", ""
        if pr.returncode == 0 and pr.stdout.strip():
            rows = json.loads(pr.stdout)
            if rows:
                number, url = str(rows[0]["number"]), rows[0]["url"]
        if not number:
            created = run(["gh", "pr", "create", "--base", "main", "--head", "translations",
                           "--title", "Translations", "--body", "Catalogs filled by `scripts/lang.py round`."], check=False)
            if created.returncode:
                print("lang.py round: PR was not created")
                return 1
            print(created.stdout, end="")
            rows = json.loads(run(["gh", "pr", "list", "--head", "translations", "--state", "open",
                                   "--json", "number,url"], check=False).stdout or "[]")
            if rows:
                number, url = str(rows[0]["number"]), rows[0]["url"]
        print(f"lang.py round: PR {url or number}")
        if not use_merge:
            remove_worktree()
            return code if code in (3, 4) else 0
        diff = git("diff", "--name-only", f"origin/main...{sha}", cwd=WT).stdout.splitlines()
        if not diff or any(not CATALOG.match(c) for c in diff):
            print("lang.py round: diff is not only catalogs; not merging")
            return 1
        for _ in range(6):  # Checks register a few seconds after the push; wait for them before watching.
            listed = run(["gh", "pr", "checks", number], check=False)
            if "no checks reported" not in listed.stdout + listed.stderr:
                break
            time.sleep(10)
        budget = max(30, int(600 - (time.monotonic() - started)))
        checks = run(["gh", "pr", "checks", number, "--watch", "--interval", "10"], check=False, timeout=budget)
        if checks.returncode:
            print("lang.py round: CI is not green; PR left open")
            return 1
        if run(["gh", "pr", "merge", number, "--merge", "--match-head-commit", sha], check=False).returncode:
            print("lang.py round: merge failed")
            return 1
        print(f"lang.py round: merged {sha}")
        remove_worktree()
        return code if code in (3, 4) else 0
    finally:
        lock_file.close()


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
