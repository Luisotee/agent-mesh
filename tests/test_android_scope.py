"""android/scripts/scope.py: what the Android gate runs for a list of changed files (paths on stdin, no git; it reads the real tree)."""
import re
import subprocess
import sys
from pathlib import Path

import pytest

ANDROID = Path(__file__).resolve().parent.parent / "android"
MAIN = "android/app/src/main/kotlin/dev/agentmesh/android"
TEST = "android/app/src/test/kotlin/dev/agentmesh/android"


def scope(*files, full=False):
    cmd = [sys.executable, str(ANDROID / "scripts/scope.py"), "--files-from", "-"] + (["--full"] if full else [])
    out = subprocess.run(cmd, input="\n".join(files), capture_output=True, text=True, check=True).stdout
    return dict(line.split("=", 1) for line in out.splitlines())


def test_a_changed_test_class_runs_itself_and_the_smoke_with_no_lint_or_apk():
    s = scope(f"{TEST}/StoreTest.kt")
    assert s["tests"].split() == ["ActivityTest", "StoreTest"]
    assert (s["lint"], s["release"]) == ("0", "0")


def test_a_changed_source_runs_the_tests_that_name_it_and_lints():
    s = scope(f"{MAIN}/ui/RunHeld.kt")
    assert s["lint"] == "1" and s["release"] == "0"
    classes = s["tests"].split()
    assert "ActivityTest" in classes and "SidebarTest" in classes
    assert "ShotsTest" not in classes  # pictures only with SHOTS=1
    assert "KeyEncoderTest" not in classes


@pytest.mark.parametrize("path,release", [
    ("android/app/build.gradle.kts", "1"), ("android/gradle/libs.versions.toml", "1"), ("android/gradle.properties", "1"),
    ("android/app/proguard-rules.pro", "1"), ("android/app/src/main/AndroidManifest.xml", "1"),
    (f"{TEST}/Fakes.kt", "0"), (f"{TEST}/DaemonHarness.kt", "0"), ("shared/themes/x.json", "0"), ("android/scripts/gen.sh", "0"),
    ("android/app/src/main/res/values/strings.xml", "0"),
])
def test_the_build_shared_code_and_helpers_run_every_test(path, release):
    s = scope(path)
    assert s["tests"] == "full" and s["release"] == release


def test_only_build_config_builds_the_release_apk():
    assert scope(f"{MAIN}/ui/RunHeld.kt")["release"] == "0"
    assert scope(f"{MAIN}/ui/RunHeld.kt", full=True) == {**scope("x", full=True), "why": "full requested"}
    assert scope("x", full=True)["release"] == "1"


def test_other_parts_and_docs_run_nothing():
    assert scope("daemon/x.go")["tests"] == "none"
    s = scope("android/CLAUDE.md")
    assert (s["tests"], s["lint"], s["release"]) == ("none", "0", "0")


def test_the_shots_test_is_off_unless_asked():
    gradle = (ANDROID / "app/build.gradle.kts").read_text()
    assert re.search(r'environmentVariable\("SHOTS"\)', gradle) and 'exclude("**/ShotsTest*")' in gradle
