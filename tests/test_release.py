"""scripts/release.sh under a stubbed `go` and `pnpm`: the two archives, their layout, SHA256SUMS, --verify and the refusals."""
import os
import shutil
import stat
import subprocess
import tarfile
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parent.parent
BASH = shutil.which("bash") or "bash"
RELEASE = ROOT / "scripts" / "release.sh"

# A go that writes a shell stand-in for each ./cmd/<name> into the -o folder, printing `mesh <version>` from the
# -ldflags the release passes (as a real stamped binary would, with the commit and its time after the version).
GO_STUB = r'''#!/bin/sh
out=""; prev=""; ld=""
for a in "$@"; do
  if [ "$prev" = "-o" ]; then out="$a"; fi
  if [ "$prev" = "-ldflags" ]; then ld="$a"; fi
  case "$a" in
    ./cmd/*)
      name="${a#./cmd/}"
      v="${ld##*version.Version=}"; v="${v%% *}"
      printf '#!/bin/sh\necho "mesh %s (abc123def456, 2026-12-01T10:00:00-03:00)"\n' "$v" > "$out/$name"
      chmod +x "$out/$name"
      ;;
  esac
  prev="$a"
done
'''

# A pnpm that installs nothing and, for `build:web`, leaves a minimal dist-web/index.html (only when none is built):
# release.sh runs desktop/scripts/build-web.sh, which needs pnpm on PATH and that file present.
PNPM_STUB = r'''#!/bin/sh
if [ "$1" = "build:web" ] && [ ! -f dist-web/index.html ]; then
  mkdir -p dist-web
  printf '<!doctype html><title>agent-mesh</title>\n' > dist-web/index.html
fi
exit 0
'''


def env_with_go(tmp: Path) -> dict:
    stubs = tmp / "stub-bin"
    stubs.mkdir(exist_ok=True)
    go = stubs / "go"
    go.write_text(GO_STUB)
    go.chmod(0o755)
    pnpm = stubs / "pnpm"
    pnpm.write_text(PNPM_STUB)
    pnpm.chmod(0o755)
    env = dict(os.environ)
    env["HOME"] = str(tmp / "home")
    (tmp / "home").mkdir(exist_ok=True)
    env["PATH"] = f"{stubs}:/usr/bin:/bin"
    return env


def run(tmp: Path, *args: str, env=None) -> subprocess.CompletedProcess:
    fake_web = ROOT / "desktop" / "dist-web" / "index.html"
    had_web = fake_web.exists()
    try:
        return subprocess.run([BASH, str(RELEASE), *args], capture_output=True, text=True,
                              env=env or env_with_go(tmp), timeout=120)
    finally:
        # the pnpm stub's dist-web/index.html lands in the real tree (build-web.sh cds into desktop/);
        # remove only what the stub created, so a real web build is never touched
        if not had_web and fake_web.exists():
            fake_web.unlink()
            fake_web.parent.rmdir() if not any(fake_web.parent.iterdir()) else None


def test_a_release_builds_archives_with_the_installer_tree(tmp_path):
    out = tmp_path / "dist"
    done = run(tmp_path, "--version", "v0.0.0-test", "--no-sign", "--allow-dirty", "--out", str(out))
    assert done.returncode == 0, done.stderr
    assert "not published" in done.stderr
    sums = (out / "SHA256SUMS").read_text().splitlines()
    # linux and darwin tarballs plus the two Windows zips.
    assert len(sums) == 6 and all(line.split()[-1].endswith((".tar.gz", ".zip")) for line in sums)
    for arch in ("amd64", "arm64"):
        archive = out / f"agent-mesh_v0.0.0-test_linux_{arch}.tar.gz"
        assert archive.is_file()
        with tarfile.open(archive) as tf:
            names = set(tf.getnames())
            top = f"agent-mesh_v0.0.0-test_linux_{arch}"
            for path in ("bin/meshd", "bin/mesh", "bin/mesh-term", "bin/mesh-relay", "share/plugin.json",
                         "share/plugins/agent-mesh-root/skills/delegate/SKILL.md", "packaging/systemd/agent-mesh.service",
                         "packaging/systemd/agent-mesh-term.service", "rules/global-snippet.md", "install.sh",
                         "install-release.sh", "README.md", "LICENSE"):
                assert f"{top}/{path}" in names, path


def test_verify_accepts_a_good_release_and_refuses_a_tampered_one(tmp_path):
    out = tmp_path / "dist"
    assert run(tmp_path, "--version", "v0.0.0-test", "--no-sign", "--allow-dirty", "--out", str(out)).returncode == 0
    ok = run(tmp_path, "--verify", str(out))
    assert ok.returncode == 0, ok.stderr
    assert "verified" in ok.stdout
    archive = next(out.glob("*_linux_amd64.tar.gz"))
    with open(archive, "ab") as f:
        f.write(b"tampered")
    bad = run(tmp_path, "--verify", str(out))
    assert bad.returncode == 1 and "checksum" in bad.stderr


def test_verify_passes_the_pinned_key_file_to_minisign(tmp_path):
    out = tmp_path / "dist"
    assert run(tmp_path, "--version", "v0.0.0-test", "--no-sign", "--allow-dirty", "--out", str(out)).returncode == 0
    (out / "SHA256SUMS.minisig").write_text("fake")
    pub = tmp_path / "minisign.pub"
    pub.write_text("RWQfakekey")
    stubs = tmp_path / "stub-bin"
    log = tmp_path / "minisign.log"
    (stubs / "minisign").write_text(f'#!/bin/sh\necho "$@" >> {log}\nexit 0\n')
    (stubs / "minisign").chmod(0o755)
    env = env_with_go(tmp_path)
    env["PATH"] = f"{stubs}:{env['PATH']}"
    done = run(tmp_path, "--verify", str(out), "--pubkey", str(pub), env=env)
    assert done.returncode == 0, done.stderr
    called = log.read_text()
    assert "-Vm" in called and f"-p {pub}" in called and "-P" not in called


def test_a_release_refuses_a_missing_version_and_unsigned_build_without_no_sign(tmp_path):
    assert run(tmp_path, "--out", str(tmp_path / "dist")).returncode == 2
    unsigned = run(tmp_path, "--version", "v0.0.0-test", "--allow-dirty", "--out", str(tmp_path / "dist"))
    assert unsigned.returncode == 1 and "--sign-key" in unsigned.stderr


def test_a_dirty_tree_is_refused_without_allow_dirty(tmp_path):
    clean = subprocess.run(["git", "-C", str(ROOT), "status", "--porcelain"], capture_output=True, text=True)
    if clean.stdout.strip() or not os.access(ROOT, os.W_OK):
        pytest.skip("the checkout is dirty or read-only")
    marker = ROOT / "release-dirty-marker.tmp"
    marker.write_text("x")
    try:
        done = run(tmp_path, "--version", "v0.0.0-test", "--no-sign", "--out", str(tmp_path / "dist"))
        assert done.returncode == 1 and "dirty" in done.stderr
    finally:
        marker.unlink()
