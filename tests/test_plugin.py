"""The Claude Code plugins are the daemon's share folder and its bundled plugin folders: they ship the skills
`mesh cli-files` installs, and the marketplace lists each of them."""
import json
import re
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SHARE = ROOT / "daemon" / "share"


def install_list(name: str) -> list[str]:
    source = ROOT / "daemon" / "internal" / "clifiles" / "clifiles.go"
    match = re.search(rf"^var {name} = \[\]string{{([^}}]*)}}", source.read_text(), re.M)
    assert match, f"{source} has no {name}"
    return re.findall(r'"([^"]+)"', match.group(1))


def bundled_plugins() -> list[Path]:
    return sorted(p for p in (SHARE / "plugins").iterdir() if (p / "plugin.json").is_file())


def ships_skills(folder: Path) -> set[str]:
    return {p.parent.name for p in (folder / "skills").glob("*/SKILL.md")}


def test_plugins_ship_install_skills():
    """Every skills/<name>/SKILL.md the plugins load must be one `mesh cli-files` installs, and each one install.sh
    links must be shipped by the share or one of its bundled plugins."""
    shipped = ships_skills(SHARE) | {s for p in bundled_plugins() for s in ships_skills(p)}
    assert shipped == set(install_list("Skills"))
    assert not shipped & set(install_list("RetiredSkills"))


def test_each_plugin_folder_is_a_declarative_plugin():
    """The share is the built-in `agent-mesh` plugin; each folder under share/plugins/ is a bundled one. Each
    carries a matching manifest whose declared content exists, and Claude Code's own manifest to load."""
    for folder in [SHARE, *bundled_plugins()]:
        manifest = json.loads((folder / "plugin.json").read_text())
        assert manifest["name"] == ("agent-mesh" if folder == SHARE else folder.name)
        assert manifest["api"] == 1 and manifest["kind"] == "declarative"
        assert "skills" in manifest["content"] and (folder / "skills").is_dir()
        claude = json.loads((folder / ".claude-plugin" / "plugin.json").read_text())
        assert claude["name"] == manifest["name"]
        assert "skills" not in claude  # the default skills/ folder is the one the daemon loads


def test_marketplace_lists_each_plugin_folder():
    market = json.loads((ROOT / ".claude-plugin" / "marketplace.json").read_text())
    entries = {p["name"]: p for p in market["plugins"]}
    assert entries["agent-mesh"]["source"] == "./daemon/share"
    for folder in bundled_plugins():
        assert entries[folder.name]["source"] == f"./daemon/share/plugins/{folder.name}"
    assert all("version" not in p for p in market["plugins"])  # users track commits, like the CLI
    named: set[str] = set()
    for p in market["plugins"]:
        named |= set(re.findall(r"[\w-]+", p["description"]))
    assert set(install_list("Skills")) <= named
    assert not (ROOT / ".claude-plugin" / "plugin.json").exists()  # one manifest per plugin folder, not at the root
