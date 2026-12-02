"""scripts/gate-record.sh: the done marker and the per-commit record a gate leaves, and the rule for reusing one."""

import json
import os
import signal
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
    complete = "gate_record_complete; " if rc == 0 else ""
    script = f'source "{repo}/scripts/gate-record.sh"; gate_record_begin {part} {partial}; {complete}exit {rc}'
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


@pytest.mark.parametrize("sig", [signal.SIGTERM, signal.SIGHUP])
def test_a_gate_stopped_by_a_signal_never_records_a_pass(repo, sig):
    """bash runs the EXIT trap with $? = 0 after a SIGTERM or SIGHUP to the script: that is not a pass."""
    commit(repo, "desktop/a.ts", "x")
    # `set -e` as the check scripts have it; the body is short sleeps, so the signal never waits on a long child.
    script = (
        f'set -euo pipefail; source "{repo}/scripts/gate-record.sh"; gate_record_begin desktop; '
        'echo ready; while :; do sleep 0.1; done; gate_record_complete'
    )
    p = subprocess.Popen(["bash", "-c", script], cwd=repo, stdout=subprocess.PIPE, text=True)
    assert p.stdout.readline().strip() == "ready"
    p.send_signal(sig)
    p.wait(timeout=20)
    done = json.loads((repo / ".git" / "gate-desktop.done").read_text())
    assert done["exit"] != 0
    assert not list((repo / ".git" / "mesh-gates").glob("desktop/*.json"))
    code, out = check(repo, "desktop")
    assert code == 1 and out.startswith("run"), out


def test_a_script_that_ends_with_status_0_before_its_last_step_records_no_pass(repo):
    commit(repo, "daemon/a.go", "x")
    script = f'source "{repo}/scripts/gate-record.sh"; gate_record_begin daemon; exit 0'
    subprocess.run(["bash", "-c", script], cwd=repo, check=False)
    assert json.loads((repo / ".git" / "gate-daemon.done").read_text())["exit"] != 0
    assert check(repo, "daemon")[0] == 1


@pytest.mark.parametrize("part", ["daemon", "desktop", "android"])
def test_every_check_script_ends_by_declaring_the_pass(part):
    """The record is a pass only after gate_record_complete: a script without it would never record one."""
    text = (REPO / part / "scripts" / "check.sh").read_text()
    assert "gate_record_begin" in text
    last = [ln for ln in text.splitlines() if ln.strip()][-1]
    assert "all passed" in last
    assert text.rindex("gate_record_complete") < text.rindex("all passed")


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
    commit(repo, "desktop/a.ts", "x")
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


def test_a_part_the_change_does_not_touch_is_not_needed_and_stores_nothing(repo):
    commit(repo, "daemon/a.go", "x")
    code, out = check(repo, "desktop")
    assert code == 0 and out.startswith("not needed"), out
    assert not (repo / ".git" / "mesh-gates").exists()
    # a change that does touch it still has no record to reuse
    commit(repo, "desktop/a.ts", "y")
    code, out = check(repo, "desktop")
    assert code == 1 and out.startswith("run:"), out


def test_gates_scope_full_asks_for_the_gate_of_an_untouched_part(repo):
    commit(repo, "daemon/a.go", "x")
    r = subprocess.run([str(repo / "scripts" / "gate-record.sh"), "check", "desktop"], cwd=repo, capture_output=True, text=True, env={**os.environ, "GATES_SCOPE": "full"})
    assert r.returncode == 1 and r.stdout.startswith("run:"), r.stdout


def run_scoped_gate(repo, part, selection):
    script = f'source "{repo}/scripts/gate-record.sh"; export GATE_SCOPE_SELECTION="{selection}"; gate_record_begin {part}; gate_record_complete; exit 0'
    subprocess.run(["bash", "-c", script], cwd=repo, check=False)


def test_a_scoped_pass_is_reused_for_its_own_merge_result_only(repo):
    commit(repo, "daemon/a.go", "x")
    run_scoped_gate(repo, "daemon", "Go packages: internal/settings")
    (rec,) = (repo / ".git" / "mesh-gates" / "daemon").glob("*.json")
    data = json.loads(rec.read_text())
    assert data["scope"] == "scoped" and data["selection"] == "Go packages: internal/settings", data
    code, out = check(repo, "daemon")
    assert code == 0 and out.startswith("reuse"), out
    # the tree moves, even by a path outside the part: a scoped pass vouches for nothing else
    commit(repo, "android/g.kt", "y")
    code, out = check(repo, "daemon")
    assert code == 1 and "no green" in out, out


def test_a_full_pass_still_covers_later_changes_outside_the_part(repo):
    commit(repo, "daemon/a.go", "x")
    run_gate(repo, "daemon")
    (rec,) = (repo / ".git" / "mesh-gates" / "daemon").glob("*.json")
    assert json.loads(rec.read_text())["scope"] == "full"


def test_a_skipped_gate_leaves_a_done_marker_that_says_so_and_no_record(repo):
    commit(repo, "daemon/a.go", "x")
    script = f'source "{repo}/scripts/gate-record.sh"; gate_record_skip desktop "{repo}"'
    subprocess.run(["bash", "-c", script], cwd=repo, check=True)
    marker = json.loads((repo / ".git" / "gate-desktop.done").read_text())
    assert marker["exit"] == 0 and marker["skipped"] is True, marker
    assert not (repo / ".git" / "mesh-gates").exists()


def test_a_scoped_pass_is_not_reused_when_the_full_gate_is_asked_for(repo):
    commit(repo, "daemon/a.go", "x")
    run_scoped_gate(repo, "daemon", "Go packages: internal/settings")
    r = subprocess.run([str(repo / "scripts" / "gate-record.sh"), "check", "daemon"], cwd=repo, capture_output=True, text=True, env={**os.environ, "GATES_SCOPE": "full"})
    assert r.returncode == 1 and r.stdout.startswith("run:"), r.stdout
    code, out = check(repo, "daemon")
    assert code == 0 and out.startswith("reuse"), out
