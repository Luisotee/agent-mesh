"""scripts/gate-scope.sh: which parts a change touches, from its paths; and the check scripts that read it."""

import os
import subprocess
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parent.parent
SCOPE = REPO / "scripts" / "gate-scope.sh"
RECORD = REPO / "scripts" / "gate-record.sh"


def git(cwd, *args):
    env = {**os.environ, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"}
    return subprocess.run(["git", *args], cwd=cwd, env=env, check=True, capture_output=True, text=True).stdout.strip()


def write(cwd, path, text="x"):
    p = Path(cwd) / path
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(text)


@pytest.fixture
def repo(tmp_path):
    """A repo with the scope scripts and a file in each part's folder, on a branch off main."""
    r = tmp_path / "repo"
    (r / "scripts").mkdir(parents=True)
    for f in (SCOPE, RECORD):
        (r / "scripts" / f.name).write_text(f.read_text())
        (r / "scripts" / f.name).chmod(0o755)
    write(r, "daemon/internal/a/a.go", "package a\n")
    write(r, "daemon/share/protocol/PROTOCOL.md", "p\n")
    for d in ("web", "android", "app", "site", "proto", "shared", "tests", "docs"):
        write(r, f"{d}/f.txt", "1\n")
    write(r, "README.md", "r\n")
    git(r, "init", "-q", "-b", "main")
    git(r, "add", "-A")
    git(r, "commit", "-qm", "init")
    git(r, "checkout", "-qb", "work")
    return r


def scope(repo, *args, full=False):
    env = {**os.environ, "GATES_SCOPE": "full" if full else "relevant"}
    r = subprocess.run([str(repo / "scripts" / "gate-scope.sh"), *args], cwd=repo, capture_output=True, text=True, env=env)
    assert r.returncode == 0, r.stderr
    return r.stdout.split()


def change(repo, path):
    f = Path(repo) / path
    if path.endswith(".go") and f.exists():
        f.write_text(f.read_text() + "\n// changed\n")  # still a Go file
    elif path.endswith(".go"):
        write(repo, path, "package x\n")
    else:
        write(repo, path, "changed\n")
    git(repo, "add", "-A")
    git(repo, "commit", "-qm", "c")


@pytest.mark.parametrize(
    "path, parts",
    [
        ("README.md", ["daemon", "site"]),
        ("docs/design.md", ["daemon"]),
        ("tests/test_x.py", ["daemon"]),
        ("daemon/internal/a/a.go", ["daemon"]),
        ("daemon/share/protocol/PROTOCOL.md", ["daemon"]),
        ("install.sh", ["daemon"]),
        ("web/src/x.ts", ["web"]),
        ("web/src/lang.ts", ["web", "site"]),
        ("site/src/x.ts", ["site"]),
        ("docs/privacy.md", ["daemon", "site"]),
        ("docs/install.md", ["daemon", "site"]),
        ("app/crates/app/src/main.rs", ["app"]),
        ("android/app/x.kt", ["android"]),
        ("proto/mesh.proto", ["daemon", "web", "android", "app"]),
        ("shared/themes/x.json", ["web", "android", "app"]),
        ("shared/lang/pt-BR.json", ["web", "android", "app", "site"]),
        ("scripts/check.sh", ["daemon", "web", "android", "app", "site"]),
        ("scripts/tools.sh", ["daemon", "web", "android", "app", "site"]),
        ("scripts/lang.py", ["daemon", "web", "android", "app", "site"]),
        ("scripts/notes.py", ["daemon", "web", "android", "app"]),
        ("scripts/release.sh", ["daemon"]),
        ("daemon/share/notes/1.md", ["daemon", "web", "android", "app"]),
        ("release/VERSION", ["daemon", "web"]),
        ("release/minisign.pub", ["daemon", "app"]),
    ],
)
def test_the_parts_a_path_needs(repo, path, parts):
    change(repo, path)
    assert scope(repo, "parts") == parts


def test_gates_scope_full_widens_to_everything(repo):
    change(repo, "README.md")
    assert scope(repo, "parts", full=True) == ["daemon", "web", "android", "app", "site"]
    assert scope(repo, "parts", "--full") == ["daemon", "web", "android", "app", "site"]


def test_a_branch_with_nothing_against_main_is_not_narrowed(repo):
    assert scope(repo, "parts") == ["daemon", "web", "android", "app", "site"]


def test_uncommitted_and_untracked_files_count(repo):
    write(repo, "web/new.ts")
    assert scope(repo, "parts") == ["web"]
    write(repo, "android/new.kt")
    assert scope(repo, "files") == ["android/new.kt", "web/new.ts"]


def test_main_moving_is_not_this_changes_work(repo):
    change(repo, "README.md")
    git(repo, "checkout", "-q", "main")
    change(repo, "web/x.ts")
    git(repo, "checkout", "-q", "work")
    assert scope(repo, "files") == ["README.md"]


def test_every_check_script_asks_the_scope_first_and_a_skip_stores_no_pass(repo):
    for part in ("daemon", "web", "android", "app", "site"):
        text = (REPO / part / "scripts" / "check.sh").read_text()
        assert f"gate_skip_unless_needed {part}" in text
        # before anything slow: before the done marker, the install and the toolchain
        assert text.index(f"gate_skip_unless_needed {part}") < text.index(f"gate_record_begin {part}")
    change(repo, "README.md")
    script = f'source "{repo}/scripts/gate-scope.sh"; gate_skip_unless_needed web; echo reached'
    r = subprocess.run(["bash", "-c", script], cwd=repo, capture_output=True, text=True)
    assert r.returncode == 0 and "not needed" in r.stdout and "reached" not in r.stdout, r.stdout + r.stderr
    assert (repo / ".git" / "gate-web.done").exists()
    assert not (repo / ".git" / "mesh-gates").exists()


def test_the_root_check_runs_only_the_parts_the_change_touches(repo):
    change(repo, "web/src/x.ts")
    assert scope(repo, "parts") == ["web"]
    text = (REPO / "scripts" / "check.sh").read_text()
    assert "gate-scope.sh" in text and "parts" in text and "--all" in text
