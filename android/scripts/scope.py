#!/usr/bin/env python3
"""What the Android gate has to run for the files a branch changed (decided here, never by the worker).

    python3 scripts/scope.py [--full] [--base REF] [--files-from -]

Prints `key=value` lines: `tests=full|none|<ClassName> <ClassName>…`, `lint=0|1`, `release=0|1`, `base=<sha>`, `why=…`.
The changed files are those of the branch since its merge-base with origin/main (committed, uncommitted, untracked), or the
paths on stdin with `--files-from -` (the tests). Compile always runs (check.sh).

Tests: a changed test class runs itself. A changed main file (the app, the generated code, the terminal emulator) runs the test
classes that name what it declares, or the files that use them or use those (a name-based graph, two hops: a file mentions a name -> it depends on it), and `ActivityTest`. A change to the build (`*.gradle.kts`, `gradle/`, `gradle.properties`,
the manifest, proguard rules), `shared/`, resources or assets, `scripts/` or a shared test helper (`DaemonHarness`, `Fakes`,
`TestData`), `--full` or GATES_SCOPE=full, runs every test. Lint and the debug APK run when a main file, resource or the build
changed. The release APK (R8) only when the build, the manifest or the proguard rules changed, or with --full.
"""
import os
import re
import subprocess
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent.parent  # android/
REPO = HERE.parent
MAIN_ROOTS = ["app/src/main/kotlin", "app/src/main/java", "app/src/gen/kotlin", "app/src/gen/java", "terminal-emulator/src/main"]
TEST_ROOT = "app/src/test/kotlin"
HOPS = 2
SMOKE = {"ActivityTest"}  # the whole app on Robolectric: runs with any scoped source change
HELPERS = {"DaemonHarness", "Fakes", "TestData"}  # test files that are not tests: a change reaches every test
BUILD = re.compile(r"(^|/)(build\.gradle\.kts|settings\.gradle\.kts|[\w.-]+\.gradle\.kts|gradle\.properties|libs\.versions\.toml|proguard-rules\.pro|AndroidManifest\.xml)$|^android/gradle/")
WIDE = re.compile(r"^(shared/|android/scripts/|android/app/src/main/res/|android/app/src/main/assets/|android/licenses/)")
TOKEN = re.compile(r"\b[A-Za-z_]\w{2,}\b")
TOP = re.compile(r"^(?:(?:public|private|internal|data|sealed|enum|abstract|open|inline|value|annotation|const|suspend|actual|expect|fun|override)\s+)*"
                 r"(?:class|object|interface|typealias|fun|val|var)\s+(?:<[^>]+>\s*)?(?:[\w<>?,. ]+\.)?(\w+)", re.M)
JAVA_TOP = re.compile(r"^(?:public\s+|final\s+|abstract\s+)*(?:class|interface|enum)\s+(\w+)", re.M)
TEST_CLASS = re.compile(r"^(?:internal\s+|private\s+|open\s+)?class\s+(\w+)", re.M)


def git(*a):
    return subprocess.run(["git", "-C", str(REPO), *a], capture_output=True, text=True, check=True).stdout


def changed_files(base):
    lines = lambda s: [l for l in s.splitlines() if l]
    return sorted({*(lines(git("diff", "--name-only", base)) if base else []),
                   *lines(git("ls-files", "--others", "--exclude-standard", "--full-name", "--", ":/"))})


def sources(roots):
    for r in roots:
        for p in (HERE / r).rglob("*"):
            if p.suffix in (".kt", ".java") and p.is_file():
                yield p


def names_of(path, text):
    found = {path.stem}
    found |= set(JAVA_TOP.findall(text)) if path.suffix == ".java" else set(TOP.findall(text))
    # A generic name (`get`, `key`, `order`) would tie every file together: keep types, Composables and camelCase helpers.
    return {n for n in found if len(n) >= 3 and (n[0].isupper() or (len(n) >= 5 and any(c.isupper() for c in n[1:])))}


def scope(files, full=False):
    rel = [f[len("android/"):] for f in files if f.startswith("android/")]
    outside = [f for f in files if f.startswith("shared/")]
    if full:
        return dict(tests="full", lint="1", release="1", why="full requested")
    if not rel and not outside:
        return dict(tests="none", lint="0", release="0", why="no file of android/ or shared/ changed")
    release = any(BUILD.search("android/" + f) for f in rel)
    wide = next((f for f in files if (f.startswith("android/") and BUILD.search(f)) or WIDE.match(f)), None)
    wide = wide or next((f for f in rel if f.startswith("app/src/test/") and Path(f).stem in HELPERS), None)
    unknown = next((f for f in rel if not f.endswith((".md", ".kt", ".java", ".kts", ".toml", ".pro", ".xml", ".sh", ".py"))
                    and not f.startswith(("maestro/", "gradle/"))), None)
    if wide or unknown:
        return dict(tests="full", lint="1", release="1" if release else "0", why=f"{wide or unknown} changes the build, resources or shared code")
    changed_main = [f for f in rel if f.endswith((".kt", ".java")) and any(f.startswith(r) for r in MAIN_ROOTS)]
    changed_test = [f for f in rel if f.endswith(".kt") and f.startswith(TEST_ROOT)]
    lint = "1" if changed_main else "0"
    if not changed_main and not changed_test:
        return dict(tests="none", lint=lint, release="0", why="no source or test changed")

    main_names = {}
    for p in sources(MAIN_ROOTS):
        text = p.read_text(errors="ignore")
        main_names[str(p.relative_to(HERE))] = (names_of(p, text), set(TOKEN.findall(text)))
    reach = set()
    for f in changed_main:
        if f in main_names:
            reach |= main_names[f][0]
    # Two hops: the files that use a changed name, and the files that use theirs. Closing it over the whole app reaches every
    # test through MeshApp and the stores (a file's declared names are coarser than what it really uses), so it stops here;
    # SMOKE covers the rest of the way.
    for _ in range(HOPS):
        reach |= set().union(*(decl for decl, tokens in main_names.values() if tokens & reach))
    classes = set(SMOKE)
    total = set()
    for p in sources([TEST_ROOT]):
        text = p.read_text(errors="ignore")
        declared = set(TEST_CLASS.findall(text)) if p.stem not in HELPERS else set()
        if p.stem not in HELPERS and not declared:
            declared = {p.stem}
        total |= declared
        rel_p = str(p.relative_to(HERE))
        if rel_p in changed_test or (set(TOKEN.findall(text)) & reach and p.stem not in HELPERS):
            classes |= declared
    classes = {c for c in classes if c.endswith("Test") and c != "ShotsTest"}  # (ShotsTest runs only with SHOTS=1) a helper class declared in a test file is no test
    if not classes:
        return dict(tests="none", lint=lint, release="0", why="no test names what the changed files declare")
    if classes >= {c for c in total if c.endswith("Test") and c != "ShotsTest"}:
        return dict(tests="full", lint=lint, release="0", why="the changed files reach every test")
    return dict(tests=" ".join(sorted(classes)), lint=lint, release="0", why="by the files changed")


def main(argv):
    full = "--full" in argv or os.environ.get("GATES_SCOPE") == "full"
    base = ""
    if "--files-from" in argv:
        files = [l.strip() for l in sys.stdin.read().splitlines() if l.strip()]
    else:
        base = argv[argv.index("--base") + 1] if "--base" in argv else ""
        for ref in ([] if base else ["origin/main", "main"]):
            try:
                base = git("merge-base", "HEAD", ref).strip()
                break
            except subprocess.CalledProcessError:
                pass
        files = changed_files(base)
    r = scope(files, full) if (base or files or full) else dict(tests="full", lint="1", release="1", why="no base to compare with")
    print(f"base={base}\ntests={r['tests']}\nlint={r['lint']}\nrelease={r['release']}\nwhy={r['why']}")


if __name__ == "__main__":
    main(sys.argv[1:])
