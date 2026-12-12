"""The server-audit skill's collector reads a host and changes nothing, and prints no secret.

Nothing here reaches a server or this machine's own state: the script runs with a PATH of symlinks to a few plain
tools plus recording stubs (so `ss`, `docker`, `apt-get`, ... are the stubs, never the real ones) and COLLECT_ROOT
pointing at a fixture tree.
"""

import os
import re
import shutil
import subprocess
from pathlib import Path

import pytest

SKILL = Path(__file__).resolve().parent.parent / "daemon" / "share" / "skills" / "server-audit"
COLLECT = SKILL / "collect.sh"
SECRET_HASH = "$6$salt$SUPERSECRETHASHVALUE"
SECRET_KEY_BODY = "AAAAC3NzaC1lZDI1NTE5AAAAIKEYBODYMUSTNEVERAPPEAR"
PEM = "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----"

# plain tools the collector needs, linked from the real PATH
PLAIN = ["awk", "sed", "grep", "cat", "date", "id", "uname", "sort", "uniq", "head", "tr", "stat", "basename",
         "dirname", "find", "ls", "sh", "env", "timeout", "wc", "cut", "tail", "df", "hostname", "uptime", "mktemp",
         "rm", "chmod", "readlink"]

# commands that would change a host: no stub may be called with one of them
# curl/wget are not here: fetch() downloading the pinned tools into the temp dir is the collector's one network
# use since v2 (and it runs only as root, past have_work); the static test below pins that fetch verifies sha256.
WRITES = re.compile(
    r"^(rm|mv|cp|chmod|chown|useradd|userdel|usermod|passwd|kill|reboot|shutdown|nc|scp|ssh(?![-\w]))\b"
    r"|systemctl (start|stop|restart|reload|enable|disable|mask|edit)"
    r"|apt(-get)? (install|upgrade|remove|purge|update|autoremove)|apt-get dist-upgrade(?!.*-s)"
    r"|docker (run|exec|rm|stop|kill|pull|rmi|start|restart)|ufw (enable|disable|allow|deny|delete)"
    r"|iptables -[ADIFXP]|nft (add|delete|flush)|sysctl -w|sshd -[^T]"
)


def stub(bin_dir: Path, name: str, output: str = "") -> None:
    """A command that records its argv in calls.log and prints `output`."""
    path = bin_dir / name
    path.write_text(f'#!/bin/sh\necho "{name} $*" >> "$CALLS"\ncat <<\'EOF\'\n{output}\nEOF\n')
    path.chmod(0o755)


@pytest.fixture()
def host(tmp_path):
    root = tmp_path / "root"
    (root / "etc/sudoers.d").mkdir(parents=True)
    (root / "etc/ssh").mkdir(parents=True)
    (root / "root/.ssh").mkdir(parents=True)
    (root / "home/deploy/.ssh").mkdir(parents=True)
    (root / "etc/os-release").write_text('PRETTY_NAME="Ubuntu 22.04.5 LTS"\nVERSION_ID="22.04"\n')
    (root / "etc/passwd").write_text(
        "root:x:0:0:root:/root:/bin/bash\ndeploy:x:1000:1000::/home/deploy:/bin/bash\n"
        "toor:x:0:0::/root:/bin/sh\nwww-data:x:33:33::/var/www:/usr/sbin/nologin\nsvc:x:1001:1001::/home/svc:\n"
    )
    (root / "etc/shadow").write_text(f"root:{SECRET_HASH}:19000:0:99999:7:::\nnobody:!:19000::::::\nbare::19000::::::\n")
    (root / "etc/group").write_text("sudo:x:27:deploy\ndocker:x:998:deploy\n")
    (root / "etc/sudoers").write_text("root ALL=(ALL:ALL) ALL\n")
    (root / "etc/sudoers.d/ops").write_text("deploy ALL=(ALL) NOPASSWD: ALL\n")
    (root / "etc/sudoers.d/mesh-audit").write_text("audit ALL=(root) NOPASSWD: /usr/local/sbin/mesh-collect, /bin/bash\n")
    for f in (root / "root/.ssh/authorized_keys", root / "home/deploy/.ssh/authorized_keys"):
        f.write_text(f"ssh-ed25519 {SECRET_KEY_BODY} laptop\n")
    (root / "run").mkdir()
    (root / "run/reboot-required").write_text("")
    (root / "home/deploy/app").mkdir()
    env_file = root / "home/deploy/app/.env"
    env_file.write_text(f"DB_PASSWORD=hunter2hunter2\nAPI_TOKEN={SECRET_KEY_BODY}\n")
    env_file.chmod(0o644)

    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    for tool in PLAIN:
        real = shutil.which(tool)
        if real:
            (bin_dir / tool).symlink_to(real)
    stub(bin_dir, "ss", "tcp LISTEN 0 128 0.0.0.0:5432 0.0.0.0:* users:((\"postgres\",pid=1,fd=3))\n"
         f"debug password=hunter2 postgres://admin:s3cretpw@db/x\n"
         "DB_PASSWORD=UPPERPW1 API_KEY=UPPERKEY2 AUTH_TOKEN=UPPERTOK3 MY_SECRET=UPPERSEC4 SECRET_KEY=UPPERSK5\n"
         f"{PEM}")
    stub(bin_dir, "ssh-keygen", "256 SHA256:FINGERPRINTONLY laptop (ED25519)")
    stub(bin_dir, "sshd", "port 22\npermitrootlogin yes\npasswordauthentication yes\nhostkey /etc/ssh/ssh_host_ed25519_key")
    stub(bin_dir, "systemctl", "ssh.service loaded active running OpenBSD Secure Shell server\n* broken.service loaded failed failed Broken")
    stub(bin_dir, "docker", "web\tnginx:1.0\t0.0.0.0:80->80/tcp\tUp 2 days")
    stub(bin_dir, "apt-get", "Inst openssl [3.0.1] (3.0.2 Ubuntu:22.04/jammy-security [amd64])\nInst vim [1] (2 jammy-updates)")
    stub(bin_dir, "ufw", "Status: inactive")
    stub(bin_dir, "last", "deploy pts/0 1.2.3.4 Mon Nov 30 10:00 still logged in")

    calls = tmp_path / "calls.log"
    calls.write_text("")
    env = {"PATH": str(bin_dir), "COLLECT_ROOT": str(root), "CALLS": str(calls), "HOME": str(tmp_path / "home")}

    def run(extra_env=None):
        return subprocess.run(
            ["/bin/sh", str(COLLECT)], env={**env, **(extra_env or {})}, capture_output=True, text=True, timeout=120
        )

    return run, calls


def test_script_is_posix_sh_and_executable():
    assert os.access(COLLECT, os.X_OK)
    assert COLLECT.read_text().startswith("#!/bin/sh\n")
    if shutil.which("dash"):
        assert subprocess.run(["dash", "-n", str(COLLECT)]).returncode == 0


def test_collects_every_section_and_finishes(host):
    run, _ = host
    out = run()
    assert out.returncode == 0, out.stderr
    for section in ("meta", "workdir", "listening-sockets", "firewall", "sshd", "sudoers", "authorized-keys",
                    "services", "cron-and-timers", "automatic-updates", "containers", "service-configs", "lynis",
                    "trivy", "docker-bench-security", "cleanup", "end"):
        assert f"== {section} ==" in out.stdout, section
    assert "collector finished" in out.stdout
    assert re.search(r"reboot-required: (yes|no)", out.stdout)
    assert "PRETTY_NAME" in out.stdout


def test_reports_the_findings_an_audit_needs(host):
    run, _ = host
    out = run().stdout
    assert "0.0.0.0:5432" in out  # a database on all interfaces
    assert "permitrootlogin yes" in out
    # v2 has no accounts section and never reads a .env (only service configs named through AUDIT_CONFIGS, and
    # never_read refuses .env paths); what a run must still show:
    if os.getuid() != 0:
        # /etc/sudoers is mode 0440: an unreadable sudoers is said, not shown as "(none found)"
        assert "needs root: /etc/sudoers is mode 0440" in out
    assert "openssl" in out and "security" in out
    assert "as of the last apt update" in out  # a stale list is said to be


def test_prints_no_secret(host):
    run, _ = host
    out = run()
    text = out.stdout + out.stderr
    for secret in (SECRET_HASH, "SUPERSECRETHASHVALUE", SECRET_KEY_BODY, "hunter2", "s3cretpw", "b3BlbnNzaC1rZXktdjEAAAAA", "UPPERPW1", "UPPERKEY2", "UPPERTOK3", "UPPERSEC4", "UPPERSK5",
                   "hostkey"):
        assert secret not in text, secret
    assert "[redacted]" in text or "[pem block redacted]" in text


def test_changes_nothing_and_calls_no_write_command(host):
    run, calls = host
    assert run().returncode == 0
    recorded = calls.read_text().splitlines()
    assert recorded, "the stubs were never reached: the PATH is not what the test set"
    for line in recorded:
        assert not WRITES.search(line), line
    # the package check is a simulation
    assert any(line.startswith("apt-get -s ") for line in recorded)


def test_a_failed_nft_is_not_checked_not_empty(tmp_path, host):
    """A command that fails (no root) says so: an empty section must never read as 'no rules'."""
    run, _ = host
    failing = tmp_path / "failing"
    failing.mkdir()
    for tool in PLAIN:
        real = shutil.which(tool)
        if real:
            (failing / tool).symlink_to(real)
    (failing / "nft").write_text("#!/bin/sh\nexit 1\n")
    (failing / "nft").chmod(0o755)
    out = run({"PATH": str(failing)}).stdout
    assert re.search(r"-- nft\n\(needs root\)", out)


def test_sbin_is_searched_for_commands():
    """A non-root ssh session lacks /usr/sbin in PATH: the script adds it, so sshd or ufw there are found."""
    assert re.search(r'^PATH="\$PATH:/usr/local/sbin:/usr/sbin:/sbin"', COLLECT.read_text(), re.M)


def test_non_root_run_names_the_sections_it_could_not_read(host):
    run, _ = host
    if os.getuid() == 0:
        pytest.skip("this test needs a non-root user")
    out = run().stdout
    assert out.count("needs root") >= 4  # keys, logins, tls, filesystem at least


def test_skips_what_it_cannot_run_and_says_so(tmp_path, host):
    """With none of the optional tools installed, every section still prints and names what is missing."""
    run, calls = host
    bare = tmp_path / "bare"
    bare.mkdir()
    for tool in PLAIN:
        real = shutil.which(tool)
        if real:
            (bare / tool).symlink_to(real)
    out = run({"PATH": str(bare)})
    assert out.returncode == 0, out.stderr
    assert "neither ss nor netstat is installed" in out.stdout
    # no "no firewall tool found": the script appends /usr/sbin, where iptables lives on a stock Ubuntu host,
    # so the bare PATH still finds it (and runs the real one, unrecorded in calls.log)
    assert "sshd not installed" in out.stdout
    assert "no container runtime found" in out.stdout
    assert "no known package manager" in out.stdout
    assert "collector finished" in out.stdout
    assert calls.read_text() == ""


def test_script_has_no_write_or_network_commands():
    """A static check on the script itself, beside the run: no command that changes a host or reaches out.

    Since v2 the collector downloads its pinned tools (Lynis, Trivy, docker-bench-security) into its own temp
    dir: fetch() is the one network use, guarded by `have curl`/`have wget` and kept only when the sha256
    matches the pinned one; rm/chmod touch only "$TMP". Everything that would change the host stays banned.
    """
    text = "\n".join(l for l in COLLECT.read_text().splitlines() if not l.lstrip().startswith("#"))
    for banned in (r"\bnc\b", r"\bscp\b", r"(?m)(^\s*|[;|&]\s*)ssh\s", r"\bchown\b",
                   r"systemctl\s+(start|stop|restart|enable|disable)", r"apt-get\s+(install|upgrade|remove)",
                   r"docker\s+(run|exec|rm|stop|kill)", r"sysctl\s+-w", r"\btee\b", r"-delete\b", r"-exec\b", r"sed\s+-i"):
        assert not re.search(banned, text), banned
    # the only network use is fetch(), and a download is kept only when its sha256 is the pinned one
    for line in text.splitlines():
        if re.search(r"\bcurl\b|\bwget\b", line):
            assert "have curl" in line or "have wget" in line or "curl -fsSL" in line or "wget -q" in line, line
        if re.search(r"\brm\s", line) or re.search(r"\bchmod\b", line):
            assert '"$TMP"' in line, line
    assert "sha256sum" in text
    # the only apt-get is the simulated dist-upgrade
    assert all(" -s " in l for l in text.splitlines() if "apt-get" in l and "have apt-get" not in l)


def test_skill_documents_the_rules():
    text = (SKILL / "SKILL.md").read_text()
    assert text.startswith("---\nname: server-audit\n")
    # v2 dropped the restricted forced-command key (mesh-collect, IdentitiesOnly): inside.sh runs collect.sh
    # over ssh + sudo -n instead, and the skill says a restricted key cannot give that sudo.
    for needed in ("StrictHostKeyChecking=yes", "with-host", "sudo -n", "one at a time", "not approved",
                   "Never print a secret", "not checked", "approved: C1, C3", "a bare `approved`", "approved: all"):
        assert needed.lower() in text.lower(), needed
    # no real address, key or user in the shipped skill
    assert not re.search(r"\b(?!0\.0\.0\.0)\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b", text)
    assert "AAAAC3" not in text


def test_a_failing_tool_is_not_checked_not_empty(tmp_path, host):
    """firewall-cmd, apt-get, dnf and podman that fail say so: never an empty section or `total: 0`."""
    run, _ = host
    failing = tmp_path / "failing2"
    failing.mkdir()
    for tool in PLAIN:
        real = shutil.which(tool)
        if real:
            (failing / tool).symlink_to(real)
    for tool in ("firewall-cmd", "apt-get", "podman"):
        (failing / tool).write_text("#!/bin/sh\nexit 1\n")
        (failing / tool).chmod(0o755)
    out = run({"PATH": str(failing)}).stdout
    assert re.search(r"-- firewalld\n\(firewalld not running, or needs root\)", out)
    assert "pending upgrades not checked" in out and "total: 0" not in out
    assert "(podman is installed but not readable by this user)" in out
    (failing / "apt-get").unlink()
    (failing / "dnf").write_text("#!/bin/sh\nexit 1\n")
    (failing / "dnf").chmod(0o755)
    assert "advisories not checked" in run({"PATH": str(failing)}).stdout


def test_a_long_nft_ruleset_says_it_was_cut(tmp_path, host):
    run, _ = host
    many = tmp_path / "many"
    many.mkdir()
    for tool in PLAIN:
        real = shutil.which(tool)
        if real:
            (many / tool).symlink_to(real)
    stub(many, "nft", "\n".join(f"rule {i}" for i in range(130)))
    assert "(truncated at 120 lines)" in run({"PATH": str(many)}).stdout


def test_failed_units_are_named_and_an_unreadable_sudoers_is_said(host):
    run, calls = host
    out = run().stdout
    assert "systemctl list-units --state=failed --no-legend --no-pager --plain --full" in calls.read_text()
    # v2 reads the real /etc/sudoers (the COLLECT_ROOT fixture is gone): as a non-root user it is mode 0440,
    # so the sudoers section says so instead of showing rules or "(none found)"
    if os.getuid() != 0:
        assert "needs root: /etc/sudoers is mode 0440" in out


def test_an_unreadable_sudoers_is_not_none_found(host):
    run, _ = host
    if os.getuid() == 0:
        pytest.skip("as root the real /etc/sudoers is readable, so there is nothing unreadable to name")
    out = run().stdout
    assert "needs root: /etc/sudoers is mode 0440" in out and "(none found)" not in out


def _bare(tmp_path, name):
    """A PATH of plain tools only, to add one stub to."""
    d = tmp_path / name
    d.mkdir()
    for tool in PLAIN:
        real = shutil.which(tool)
        if real:
            (d / tool).symlink_to(real)
    return d


def test_a_bind_mount_path_is_not_redacted_but_a_secret_is(tmp_path, host):
    run, _ = host
    d = _bare(tmp_path, "docker-bin")
    stub(d, "docker", "web binds=[/etc/passwd:/etc/passwd:ro /srv/secrets:/run/secrets:ro /var/run/docker.sock:/var/run/docker.sock]\n"
         "note token: TOKVAL1 secret:SECVAL2")
    out = run({"PATH": str(d)}).stdout
    assert "/etc/passwd:/etc/passwd" in out and "/var/run/docker.sock:/var/run/docker.sock" in out and "/srv/secrets:/run/secrets" in out
    assert "TOKVAL1" not in out and "SECVAL2" not in out


def test_a_private_key_block_without_an_end_is_said_not_swallowed_silently(tmp_path, host):
    run, _ = host
    d = _bare(tmp_path, "pem-bin")
    stub(d, "ss", "tcp LISTEN\n-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA")
    out = run({"PATH": str(d)}).stdout
    assert "b3BlbnNzaC1rZXktdjEAAAAA" not in out
    assert "a private-key block had no end line" in out


def test_a_failing_ss_is_not_checked(tmp_path, host):
    run, _ = host
    d = _bare(tmp_path, "ss-bin")
    (d / "ss").write_text("#!/bin/sh\nexit 2\n")
    (d / "ss").chmod(0o755)
    stub(d, "ssh-keygen", "256 SHA256:KEYTWO k2 (ED25519)")  # present, so the section runs past its have-check
    out = run({"PATH": str(d)}).stdout
    assert "listening sockets not checked" in out
    # the authorized-keys section names its own blind spot (homes outside /home) whether or not any key file
    # was readable; the fixture key files and !authenticate sudoers legs went with the COLLECT_ROOT fixture
    assert "not covered: homes outside /home" in out
