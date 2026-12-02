"""desktop/scripts/scope.mjs: what the desktop gate runs for a list of changed files (paths on stdin, no git)."""
import json
import re
import shutil
import subprocess
from pathlib import Path

import pytest

DESKTOP = Path(__file__).resolve().parent.parent / "desktop"
pytestmark = pytest.mark.skipif(shutil.which("node") is None, reason="node is not installed")


def scope(*files, full=False):
    cmd = ["node", str(DESKTOP / "scripts/scope.mjs"), "--files-from", "-"] + (["--full"] if full else [])
    out = subprocess.run(cmd, input="\n".join(files), capture_output=True, text=True, check=True).stdout
    return dict(line.split("=", 1) for line in out.splitlines())


def test_a_screen_runs_the_smoke_and_its_own_e2e_files():
    s = scope("desktop/src/components/qr-code.tsx")
    assert s["unit"] == "changed"
    assert s["e2e"].split() == ["app.e2e.ts", "gaps-b.e2e.ts", "pairing.e2e.ts"]


def test_a_file_imported_by_an_unmapped_or_core_file_runs_every_e2e_file():
    # pair-panel.tsx is imported by agent-work.tsx (in no entry); dock.tsx by hooks.ts (core)
    assert scope("desktop/src/components/pair-panel.tsx")["e2e"] == "full"
    assert scope("desktop/src/components/dock.tsx")["e2e"] == "full"


def test_the_e2e_files_of_the_importers_run_too():
    assert scope("desktop/src/shortcuts.ts")["e2e"].split() == ["app.e2e.ts", "workspace.e2e.ts"]


def test_a_unit_test_only_runs_no_e2e():
    s = scope("desktop/src/sidebar.test.ts")
    assert (s["unit"], s["e2e"]) == ("changed", "none")


def test_an_e2e_test_runs_itself():
    assert scope("desktop/e2e/layout.e2e.ts")["e2e"] == "layout.e2e.ts"


@pytest.mark.parametrize("path", [
    "proto/agentmesh/v1/types.proto", "shared/themes/x.json", "desktop/package.json", "desktop/pnpm-lock.yaml",
    "desktop/vite.config.ts", "desktop/src/gen/agentmesh/v1/types_pb.ts", "desktop/e2e/scope.json",
    "desktop/scripts/check.sh", "desktop/src/test-setup.ts", "desktop/something-new.cjs",
])
def test_build_config_generated_and_shared_code_run_everything(path):
    s = scope(path)
    assert (s["unit"], s["e2e"]) == ("full", "full")


@pytest.mark.parametrize("path", ["desktop/e2e/harness.ts", "desktop/e2e/electron.ts", "desktop/e2e/global-setup.ts", "desktop/e2e/helper-new.ts"])
def test_an_e2e_helper_runs_every_e2e_file_but_not_every_unit_test(path):
    s = scope(path)
    assert (s["unit"], s["e2e"]) == ("changed", "full")


def test_the_pictures_script_is_no_gate_test():
    assert scope("desktop/e2e/readme.shots.ts")["e2e"] == "none"


def test_core_and_unmapped_source_run_every_e2e_file():
    assert scope("desktop/src/store.ts")["e2e"] == "full"
    assert scope("desktop/src/a-file-no-entry-names.ts")["e2e"] == "full"


def test_other_parts_and_docs_run_nothing():
    assert (scope("daemon/internal/x.go", "android/app/x.kt")["unit"]) == "none"
    s = scope("desktop/CLAUDE.md", "desktop/README.md")
    assert (s["unit"], s["e2e"]) == ("none", "none")


def test_full_flag_widens():
    assert scope("desktop/src/sidebar.test.ts", full=True)["e2e"] == "full"


def test_every_e2e_file_has_an_entry_and_every_entry_a_file():
    table = json.loads((DESKTOP / "e2e/scope.json").read_text())
    files = {p.name for p in (DESKTOP / "e2e").glob("*.e2e.ts")}
    assert files == set(table["files"])
    assert table["smoke"] in files


def test_every_entry_glob_matches_a_real_source_file():
    table = json.loads((DESKTOP / "e2e/scope.json").read_text())
    sources = [str(p.relative_to(DESKTOP)) for d in ("src", "electron") for p in (DESKTOP / d).rglob("*") if p.is_file()]
    for name, globs in table["files"].items():
        for g in globs:
            # a brace group lists names: each must exist
            m = re.match(r"^(.*)\{(.*)\}(.*)$", g)
            for alt in (m.group(1) + a + m.group(3) for a in m.group(2).split(",")) if m else [g]:
                if "*" in alt:
                    assert any(re.fullmatch(re.escape(alt).replace(r"\*\*", ".*").replace(r"\*", "[^/]*"), f) for f in sources), (name, alt)
                else:
                    assert alt in sources, (name, alt)


def test_a_unit_test_fixture_is_no_importer_and_no_app_source():
    assert scope("desktop/src/ui-fixture.tsx")["e2e"] == "none"
    assert scope("desktop/src/shortcuts.ts")["e2e"].split() == ["app.e2e.ts", "workspace.e2e.ts"]
