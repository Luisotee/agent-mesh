"""scripts/gate-scope.sh: which parts and Go packages a change needs, from its paths; and the check scripts that read it."""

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
    """A repo with the scope scripts and a tiny Go module (daemon/internal/{a,b,c}: b imports a, c is alone), on a branch off main."""
    r = tmp_path / "repo"
    (r / "scripts").mkdir(parents=True)
    for f in (SCOPE, RECORD):
        (r / "scripts" / f.name).write_text(f.read_text())
        (r / "scripts" / f.name).chmod(0o755)
    write(r, "daemon/go.mod", "module example.com/m\n\ngo 1.21\n")
    write(r, "daemon/internal/a/a.go", "package a\n\nfunc A() int { return 1 }\n")
    write(r, "daemon/internal/b/b.go", 'package b\n\nimport "example.com/m/internal/a"\n\nfunc B() int { return a.A() }\n')
    write(r, "daemon/internal/c/c.go", "package c\n")
    write(r, "daemon/internal/d/d.go", 'package d\n\nimport "os"\n\nfunc D() ([]byte, error) { return os.ReadFile("../../share/protocol/PROTOCOL.md") }\n')
    write(r, "daemon/internal/t/t.go", "package t\n")
    write(r, "daemon/internal/t/t_test.go", 'package t\n\nimport (\n\t"testing"\n\n\t_ "example.com/m/internal/c"\n)\n\nfunc TestT(t *testing.T) {}\n')
    write(r, "daemon/internal/z/z.go", "package z\n")
    write(r, "daemon/cmd/meshd/main.go", 'package main\n\nimport _ "example.com/m/internal/z"\n\nfunc main() {}\n')
    write(r, "daemon/e2e/e2e_test.go", 'package e2e\n\nimport "testing"\n\nfunc TestE(t *testing.T) {}\n')
    write(r, "daemon/share/protocol/PROTOCOL.md", "p\n")
    for d in ("desktop", "android", "proto", "shared", "tests", "docs"):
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
        ("README.md", ["daemon"]),
        ("docs/design.md", ["daemon"]),
        ("tests/test_x.py", ["daemon"]),
        ("daemon/internal/a/a.go", ["daemon"]),
        ("daemon/share/protocol/PROTOCOL.md", ["daemon"]),
        ("install.sh", ["daemon"]),
        ("desktop/src/x.ts", ["desktop"]),
        ("android/app/x.kt", ["android"]),
        ("proto/mesh.proto", ["daemon", "desktop", "android"]),
        ("shared/themes/x.json", ["desktop", "android"]),
        ("scripts/gate-slot.sh", ["daemon", "desktop", "android"]),
    ],
)
def test_the_parts_a_path_needs(repo, path, parts):
    change(repo, path)
    assert scope(repo, "parts") == parts


def test_a_readme_only_branch_needs_no_go_package_and_only_pytest(repo):
    change(repo, "README.md")
    assert scope(repo, "go-packages") == []
    r = subprocess.run([str(repo / "scripts" / "gate-scope.sh"), "pytest"], cwd=repo)
    assert r.returncode == 0


def test_a_go_only_change_needs_no_pytest_except_the_go_files_it_reads(repo):
    change(repo, "daemon/internal/c/c.go")
    r = subprocess.run([str(repo / "scripts" / "gate-scope.sh"), "pytest"], cwd=repo)
    assert r.returncode == 1
    change(repo, "daemon/internal/settings/schema.go")  # tests/test_docs.py reads it
    r = subprocess.run([str(repo / "scripts" / "gate-scope.sh"), "pytest"], cwd=repo)
    assert r.returncode == 0


def test_a_changed_package_and_its_importers_are_selected(repo):
    change(repo, "daemon/internal/a/a.go")
    assert sorted(scope(repo, "go-packages")) == ["example.com/m/internal/a", "example.com/m/internal/b"]


def test_a_leaf_package_selects_only_itself(repo):
    change(repo, "daemon/internal/t/t.go")
    assert scope(repo, "go-packages") == ["example.com/m/internal/t"]


def test_a_package_a_test_imports_selects_the_package_whose_test_imports_it(repo):
    change(repo, "daemon/internal/c/c.go")
    assert sorted(scope(repo, "go-packages")) == ["example.com/m/internal/c", "example.com/m/internal/t"]


def test_the_e2e_package_depends_on_the_binaries_its_test_builds(repo):
    change(repo, "daemon/internal/z/z.go")
    assert sorted(scope(repo, "go-packages")) == ["example.com/m/cmd/meshd", "example.com/m/e2e", "example.com/m/internal/z"]


def test_a_testdata_file_belongs_to_the_package_that_holds_it(repo):
    change(repo, "daemon/internal/t/testdata/x.json")
    assert scope(repo, "go-packages") == ["example.com/m/internal/t"]


def test_a_share_file_selects_the_packages_that_read_the_share_folder(repo):
    change(repo, "daemon/share/protocol/PROTOCOL.md")
    assert scope(repo, "go-packages") == ["example.com/m/internal/d"]


@pytest.mark.parametrize("path", ["daemon/go.mod", "daemon/go.sum", "daemon/gen/x/x.go"])
def test_a_module_or_generated_change_is_every_package(repo, path):
    change(repo, path)
    assert scope(repo, "go-packages") == ["./..."]


def test_gates_scope_full_widens_to_everything(repo):
    change(repo, "README.md")
    assert scope(repo, "parts", full=True) == ["daemon", "desktop", "android"]
    assert scope(repo, "go-packages", full=True) == ["./..."]
    assert scope(repo, "parts", "--full") == ["daemon", "desktop", "android"]


def test_a_branch_with_nothing_against_main_is_not_narrowed(repo):
    assert scope(repo, "parts") == ["daemon", "desktop", "android"]
    assert scope(repo, "go-packages") == ["./..."]


def test_uncommitted_and_untracked_files_count(repo):
    write(repo, "desktop/new.ts")
    assert scope(repo, "parts") == ["desktop"]
    write(repo, "android/new.kt")
    assert scope(repo, "files") == ["android/new.kt", "desktop/new.ts"]


def test_main_moving_is_not_this_changes_work(repo):
    change(repo, "README.md")
    git(repo, "checkout", "-q", "main")
    change(repo, "desktop/x.ts")
    git(repo, "checkout", "-q", "work")
    assert scope(repo, "files") == ["README.md"]


def test_every_check_script_asks_the_scope_first_and_a_skip_stores_no_pass(repo):
    for part in ("daemon", "desktop", "android"):
        text = (REPO / part / "scripts" / "check.sh").read_text()
        assert f"gate_skip_unless_needed {part}" in text
        # before anything slow: before the slot, the install and the toolchain
        assert text.index(f"gate_skip_unless_needed {part}") < text.index(f"gate_slot {part}")
    change(repo, "README.md")
    script = f'source "{repo}/scripts/gate-scope.sh"; gate_skip_unless_needed desktop; echo reached'
    r = subprocess.run(["bash", "-c", script], cwd=repo, capture_output=True, text=True)
    assert r.returncode == 0 and "not needed" in r.stdout and "reached" not in r.stdout, r.stdout + r.stderr
    assert (repo / ".git" / "gate-desktop.done").exists()
    assert not (repo / ".git" / "mesh-gates").exists()
