#!/usr/bin/env python3
"""The release notes the apps carry (`shared/notes/notes.json`), built from `daemon/share/notes/<version>.md`.

    scripts/notes.py            # write shared/notes/notes.json from the newest 10 notes files
    scripts/notes.py --check    # exit 1 when shared/notes/notes.json is not up to date (check.sh, release.sh)

A notes file is the GitHub release's body. Everything before the line `<!-- GitHub only -->` is shown in the apps
(headline, then the sections New, Better, Fixed); the whole file goes to `gh release create --notes-file`. PR numbers
are dropped from the app's copy. The texts are marked for translation through notes_texts() in scripts/lang.py.
"""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SOURCE = ROOT / "daemon" / "share" / "notes"
OUT = ROOT / "shared" / "notes" / "notes.json"
SEPARATOR = "<!-- GitHub only -->"
PAGES = "https://github.com/Luisotee/agent-mesh/releases/tag"
FILES = 10
VERSION = re.compile(r"^v?\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$")
PR = re.compile(r"\s*\(#\d+(?:[,\s]+#\d+)*\)")


def version_key(version: str) -> tuple:
    """Sort key like crates/client/src/release.rs Version: numbers, then a pre-release below the release."""
    text = version.strip().lstrip("v").split("+", 1)[0]
    core, _, pre = text.partition("-")
    numbers = tuple(int(n) for n in core.split("."))
    parts = tuple((0, int(p), "") if p.isdigit() else (1, 0, p) for p in pre.split(".")) if pre else ()
    return numbers, 0 if pre else 1, parts


def files(root: Path = ROOT) -> list[Path]:
    source = root / "daemon" / "share" / "notes"
    if not source.is_dir():
        return []
    found = []
    for path in sorted(source.glob("*.md")):
        if not VERSION.match(path.stem):
            raise ValueError(f"{path.relative_to(root)}: the name is a version like 0.11.2.md")
        found.append(path)
    return sorted(found, key=lambda p: version_key(p.stem), reverse=True)


def parse(path: Path) -> dict:
    """One notes file: the app's part, with the line each text came from."""
    stem = path.stem
    version = stem.lstrip("v")
    title = ""
    blocks: list[tuple[int, str]] = []
    for number, raw in enumerate(path.read_text(encoding="utf-8").splitlines(), start=1):
        if raw.strip() == SEPARATOR:
            break
        blocks.append((number, raw))

    headline: tuple[int, str] | None = None
    sections: list[dict] = []
    current: dict | None = None
    i = 0
    while i < len(blocks):
        number, raw = blocks[i]
        text = raw.strip()
        if not text:
            i += 1
            continue
        if not title and text.startswith("## "):
            title = text[3:].strip()
            i += 1
            continue
        if text.startswith("### "):
            current = {"title": text[4:].strip(), "items": [], "line": number}
            sections.append(current)
            i += 1
            continue
        if text.startswith("#"):
            raise ValueError(f"{path.name}:{number}: unexpected heading (### for New/Better/Fixed, one ## title): {text!r}")
        if text.startswith("- "):
            if current is None:
                raise ValueError(f"{path.name}:{number}: a bullet before any section")
            body = [text[2:].strip()]
            line = number
            i += 1
            while i < len(blocks):
                nxt = blocks[i][1].strip()
                if not nxt or nxt.startswith(("- ", "### ", "## ")):
                    break
                body.append(nxt)
                i += 1
            current["items"].append({"text": PR.sub("", " ".join(body)).strip(), "line": line})
            continue
        if headline is None and not sections and current is None:
            body = [text]
            line = number
            i += 1
            while i < len(blocks):
                nxt = blocks[i][1].strip()
                if not nxt or nxt.startswith(("- ", "### ", "## ")):
                    break
                body.append(nxt)
                i += 1
            phrase = PR.sub("", " ".join(body)).strip()
            if phrase.startswith("**") and phrase.endswith("**") and len(phrase) > 4:
                phrase = phrase[2:-2]
            headline = (line, phrase)
            continue
        raise ValueError(f"{path.name}:{number}: not a heading, bullet or the headline: {text!r}")

    if headline is None:
        raise ValueError(f"{path.name}: no headline paragraph")
    kept = []
    for section in sections:
        if not section["items"]:
            continue
        kept.append({"title": section["title"], "items": [x["text"] for x in section["items"]], "line": section["line"], "lines": [x["line"] for x in section["items"]]})
    return {
        "version": version,
        "url": f"{PAGES}/v{version}",
        "headline": headline[1],
        "headline_line": headline[0],
        "sections": kept,
        "path": path,
    }


def build(root: Path = ROOT) -> str:
    releases = []
    for path in files(root)[:FILES]:
        parsed = parse(path)
        releases.append({
            "version": parsed["version"],
            "url": parsed["url"],
            "headline": parsed["headline"],
            "sections": [{"title": s["title"], "items": s["items"]} for s in parsed["sections"]],
        })
    return json.dumps({"releases": releases}, ensure_ascii=False, indent=1) + "\n"


def notes_texts(root: Path = ROOT) -> list[tuple[str, str, int]]:
    """Every line the apps draw from the notes, as (English text, path, source line) for scripts/lang.py."""
    out: list[tuple[str, str, int]] = []
    for path in files(root)[:FILES]:
        try:
            rel = path.relative_to(root).as_posix()
        except ValueError:
            rel = str(path)
        parsed = parse(path)
        out.append((parsed["headline"], rel, parsed["headline_line"]))
        for section in parsed["sections"]:
            out.append((section["title"], rel, section["line"]))
            for text, line in zip(section["items"], section["lines"]):
                out.append((text, rel, line))
    return out


def main(argv: list[str]) -> int:
    check = False
    for arg in argv:
        if arg == "--check":
            check = True
        else:
            print(__doc__, file=sys.stderr)
            return 2
    try:
        text = build()
    except (OSError, ValueError) as e:
        print(f"notes.py: {e}", file=sys.stderr)
        return 1
    if check:
        try:
            current = OUT.read_text(encoding="utf-8")
        except OSError:
            current = ""
        if current != text:
            print(f"notes.py: {OUT.relative_to(ROOT)} is out of date: run scripts/notes.py and commit", file=sys.stderr)
            return 1
        return 0
    OUT.parent.mkdir(parents=True, exist_ok=True)
    OUT.write_text(text, encoding="utf-8")
    releases = json.loads(text)["releases"]
    print(f"notes.py: wrote {OUT.relative_to(ROOT)} with {len(releases)} release(s)")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
