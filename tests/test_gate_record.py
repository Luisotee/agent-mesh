"""scripts/gate-record.sh: the done marker and the per-commit record a gate leaves, and the rule for reusing one."""

import json
import os
import subprocess
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parent.parent
HELPER = REPO / "scripts" / "gate-record.sh"


def git(cwd, *args):
    env = {**os.environ, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"}
    return subprocess.run(["git", *args], cwd=cwd, env=env, check=True, capture_output=True, text=True).stdout.strip()


def commit(cwd, path, text, msg="c"):
    p = Path(cwd) / path
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(text)
    git(cwd, "add", "-A")
    git(cwd, "commit", "-qm", msg)
    return git(cwd, "rev-parse", "HEAD")


@pytest.fixture
def repo(tmp_path):
    """A repo whose scripts/ holds the helper, on main, with a worktree-style branch checked out."""
    r = tmp_path / "repo"
    r.mkdir()
    git(r, "init", "-q", "-b", "main")
    (r / "scripts").mkdir()
    (r / "scripts" / "gate-record.sh").write_text(HELPER.read_text())
    (r / "scripts" / "gate-record.sh").chmod(0o755)
    for d in ("daemon", "desktop", "android", "proto", "shared"):
        (r / d).mkdir()
        (r / d / "f.txt").write_text("1\n")
    git(r, "add", "-A")
    git(r, "commit", "-qm", "init")
    git(r, "checkout", "-qb", "work")
    return r


def run_gate(repo, part, rc=0, partial=""):
    """What a check script does: source the helper, begin, and exit with rc."""
    script = f'source "{repo}/scripts/gate-record.sh"; gate_record_begin {part} {partial}; exit {rc}'
    subprocess.run(["bash", "-c", script], cwd=repo, check=False)


def check(repo, part, head="HEAD"):
    r = subprocess.run([str(repo / "scripts" / "gate-record.sh"), "check", part, head], cwd=repo, capture_output=True, text=True)
    return r.returncode, r.stdout


def test_a_passing_gate_leaves_a_done_marker_and_a_record_that_the_same_head_reuses(repo):
    commit(repo, "daemon/a.go", "x")
    run_gate(repo, "daemon")
    done = json.loads((repo / ".git" / "gate-daemon.done").read_text())
    assert done["exit"] == 0 and done["head"] == git(repo, "rev-parse", "HEAD")
    code, out = check(repo, "daemon")
    assert code == 0 and out.startswith("reuse"), out


def test_a_failed_gate_leaves_a_marker_with_its_exit_and_no_record(repo):
    commit(repo, "daemon/a.go", "x")
    run_gate(repo, "daemon", rc=3)
    assert json.loads((repo / ".git" / "gate-daemon.done").read_text())["exit"] == 3
    code, out = check(repo, "daemon")
    assert code == 1 and out.startswith("run"), out


def test_a_partial_gate_is_never_reused(repo):
    commit(repo, "daemon/a.go", "x")
    run_gate(repo, "daemon", partial="partial")
    assert (repo / ".git" / "gate-daemon.done").exists()
    assert check(repo, "daemon")[0] == 1


def test_a_new_gate_removes_the_old_marker_before_it_runs(repo):
    commit(repo, "daemon/a.go", "x")
    run_gate(repo, "daemon")
    script = f'source "{repo}/scripts/gate-record.sh"; gate_record_begin daemon; test ! -e .git/gate-daemon.done && echo gone; kill -9 $$'
    out = subprocess.run(["bash", "-c", script], cwd=repo, capture_output=True, text=True).stdout
    assert "gone" in out  # killed by SIGKILL: no marker is written, which is what a waiter reads as failed
    assert not (repo / ".git" / "gate-daemon.done").exists()


def test_a_fix_outside_a_parts_paths_keeps_its_result_and_a_fix_inside_them_does_not(repo):
    commit(repo, "daemon/a.go", "x")
    for part in ("daemon", "desktop", "android"):
        run_gate(repo, part)
    commit(repo, "android/g.kt", "fix")
    code, out = check(repo, "daemon")
    assert code == 0, out
    assert check(repo, "desktop")[0] == 0
    code, out = check(repo, "android")
    assert code == 1 and "android/g.kt" in out, out
    commit(repo, "daemon/b.go", "fix2")
    assert check(repo, "daemon")[0] == 1


def test_a_main_that_moved_without_touching_the_part_keeps_the_result(repo):
    commit(repo, "daemon/a.go", "x")
    run_gate(repo, "desktop")
    git(repo, "checkout", "-q", "main")
    commit(repo, "android/main.kt", "m")
    git(repo, "checkout", "-q", "work")
    code, out = check(repo, "desktop")
    assert code == 0, out
    git(repo, "checkout", "-q", "main")
    commit(repo, "desktop/x.ts", "m2")
    git(repo, "checkout", "-q", "work")
    assert check(repo, "desktop")[0] == 1


def test_a_gate_over_uncommitted_changes_records_nothing(repo):
    commit(repo, "daemon/a.go", "x")
    (repo / "daemon" / "a.go").write_text("changed")
    run_gate(repo, "daemon")
    assert check(repo, "daemon")[0] == 1


def test_done_file_names_this_checkouts_marker(repo):
    out = subprocess.run([str(repo / "scripts" / "gate-record.sh"), "done-file", "daemon"], cwd=repo, capture_output=True, text=True).stdout.strip()
    assert out == str(repo / ".git" / "gate-daemon.done")
