"""scripts/install-release.sh: verify, extract, run the inner installer; refuse a bad checksum, an unsafe path,
a signature without a pinned key, or an unverified archive."""
import hashlib
import io
import os
import shutil
import subprocess
import tarfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
BASH = shutil.which("bash") or "bash"
INSTALL = ROOT / "scripts" / "install-release.sh"

INNER = '#!/bin/sh\nmkdir -p "$HOME"\nprintf "%s\\n" "$@" > "$HOME/installed"\n'


def make_archive(tmp: Path, name="agent-mesh_v0.0.0-test_linux_amd64") -> Path:
    top = tmp / name
    (top / "bin").mkdir(parents=True)
    (top / "install.sh").write_text(INNER)
    (top / "install.sh").chmod(0o755)
    (top / "bin" / "mesh").write_text("#!/bin/sh\necho 'mesh v0.0.0-test'\n")
    archive = tmp / f"{name}.tar.gz"
    with tarfile.open(archive, "w:gz") as tf:
        tf.add(top, arcname=name)
    shutil.rmtree(top)
    return archive


def sums_for(archive: Path) -> Path:
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    sums = archive.parent / "SHA256SUMS"
    sums.write_text(f"{digest}  {archive.name}\n")
    return sums


def run(tmp: Path, *args: str, env=None) -> subprocess.CompletedProcess:
    e = dict(os.environ)
    e["HOME"] = str(tmp / "home")
    (tmp / "home").mkdir(exist_ok=True)
    e["PATH"] = e.get("PATH", "/usr/bin:/bin")
    if env:
        e.update(env)
    return subprocess.run([BASH, str(INSTALL), *args], capture_output=True, text=True, env=e, timeout=60)


def test_a_verified_archive_runs_the_installer_it_holds(tmp_path):
    archive = make_archive(tmp_path)
    sums_for(archive)
    done = run(tmp_path, str(archive), "--yes")
    assert done.returncode == 0, done.stderr
    assert "checksum: ok" in done.stdout
    assert (tmp_path / "home" / "installed").read_text().strip() == ""


def test_installer_flags_after_a_double_dash_are_forwarded(tmp_path):
    archive = make_archive(tmp_path)
    sums_for(archive)
    done = run(tmp_path, str(archive), "--yes", "--", "--plugin")
    assert done.returncode == 0, done.stderr
    assert (tmp_path / "home" / "installed").read_text().strip() == "--plugin"


def test_a_corrupted_checksum_is_refused(tmp_path):
    archive = make_archive(tmp_path)
    (tmp_path / "SHA256SUMS").write_text("0" * 64 + f"  {archive.name}\n")
    done = run(tmp_path, str(archive), "--yes")
    assert done.returncode == 1 and "checksum" in done.stderr
    assert not (tmp_path / "home" / "installed").exists()


def test_an_unsigned_archive_needs_yes_and_one_without_sums_too(tmp_path):
    archive = make_archive(tmp_path)
    refused = run(tmp_path, str(archive))
    assert refused.returncode == 1 and "no signature" in refused.stderr
    sums_for(archive)
    refused = run(tmp_path, str(archive))
    assert refused.returncode == 1 and "no signature" in refused.stderr
    accepted = run(tmp_path, str(archive), "--yes")
    assert accepted.returncode == 0, accepted.stderr
    assert "checksum: ok" in accepted.stdout and "no signature" in accepted.stderr


def test_sums_that_do_not_name_the_archive_are_refused(tmp_path):
    archive = make_archive(tmp_path)
    other = make_archive(tmp_path, name="agent-mesh_v0.0.0-test_linux_arm64")
    sums_for(other)
    done = run(tmp_path, str(archive), "--yes")
    assert done.returncode == 1 and "does not vouch" in done.stderr


def test_a_signature_is_verified_against_a_pinned_key_before_the_checksum(tmp_path):
    archive = make_archive(tmp_path)
    sums_for(archive)
    (tmp_path / "SHA256SUMS.minisig").write_text("fake signature")
    pub = tmp_path / "minisign.pub"
    pub.write_text("RWQfakekey")
    stubs = tmp_path / "stub-bin"
    stubs.mkdir()
    log = tmp_path / "minisign.log"

    def stub(code: int) -> None:
        (stubs / "minisign").write_text(f'#!/bin/sh\necho "$@" >> {log}\nexit {code}\n')
        (stubs / "minisign").chmod(0o755)

    env = {"PATH": f"{stubs}:{os.environ.get('PATH', '/usr/bin:/bin')}"}

    unpinned = run(tmp_path, str(archive), env=env)
    assert unpinned.returncode == 1 and "pinned public key" in unpinned.stderr

    stub(1)
    bad = run(tmp_path, str(archive), "--pubkey", str(pub), env=env)
    assert bad.returncode == 1 and "does not verify" in bad.stderr

    stub(0)
    good = run(tmp_path, str(archive), "--pubkey", str(pub), env=env)
    assert good.returncode == 0, good.stderr
    called = log.read_text()
    assert "-Vm" in called and f"-p {pub}" in called and "-x" in called


def test_an_archive_with_an_unsafe_path_is_refused(tmp_path):
    archive = tmp_path / "evil.tar.gz"
    with tarfile.open(archive, "w:gz") as tf:
        info = tarfile.TarInfo("../escaped")
        info.size = 1
        tf.addfile(info, io.BytesIO(b"x"))
    sums_for(archive)
    done = run(tmp_path, str(archive), "--yes")
    assert done.returncode == 1 and "unsafe path" in done.stderr
