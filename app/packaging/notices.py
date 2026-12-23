"""Prints the licences of every crate in the app for one target, from the sources cargo downloaded: they ask to go with the
program. `notices.py TARGET < metadata.json` (the output of `cargo metadata --filter-platform TARGET`)."""
import json
import pathlib
import re
import sys

metadata = json.load(sys.stdin)
packages = {p["id"]: p for p in metadata["packages"]}
nodes = {n["id"]: n for n in metadata["resolve"]["nodes"]}
app = next(p["id"] for p in metadata["packages"] if p["name"] == "agent-mesh-app")

# What is linked into the program: normal dependencies only.
linked, todo = set(), [app]
while todo:
    here = todo.pop()
    if here not in linked:
        linked.add(here)
        todo += [d["pkg"] for d in nodes[here]["deps"] if any(k["kind"] is None for k in d["dep_kinds"])]

texts = {}
for package in sorted((packages[i] for i in linked if packages[i]["source"]), key=lambda p: p["name"]):
    name = f"{package['name']} {package['version']} ({package['license'] or 'see its files'})"
    folder = pathlib.Path(package["manifest_path"]).parent
    files = sorted(f for f in folder.rglob("*") if f.is_file() and re.match(r"(licen[cs]e|copying|notice|unlicense|copyright)", f.name, re.I) and f.suffix not in (".rs", ".py"))
    found = {f.read_text(errors="replace").strip() for f in files} or {f"{package.get('repository') or ''}".strip()}
    for text in found:
        texts.setdefault(text, []).append(name)

print("agent-mesh Next contains these works. Its terminal is libghostty-vt, of Ghostty (MIT, https://ghostty.org).\n")
for text, names in texts.items():
    print("=" * 80, *names, "", text, "", sep="\n")
