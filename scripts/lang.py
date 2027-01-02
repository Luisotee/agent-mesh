#!/usr/bin/env python3
"""The texts of the four interfaces and the daemon, and what keeps them translatable (docs/languages.md).

    scripts/lang.py check <part> [--file <path>]   # the part's check.sh: web, site, app, android, daemon
    scripts/lang.py texts [<part>]                  # every marked text, as JSON
    scripts/lang.py mark <file>...                  # wrap the plain cases in web, app and android files; the rest is left
    scripts/lang.py todo                            # rewrite shared/lang/todo.txt: the files not converted yet
    scripts/lang.py translate <tag>...|all          # models fill the catalogs: [--texts <texts.json>] [--out <dir>] [--minutes N] [--parts <p1,p2,...>]
    scripts/lang.py glossary <tag>...               # models propose the glossary's words for a language
    scripts/lang.py missing [<tag>...]              # what a catalog lacks; exit 1 when anything does; [--parts <p1,p2,...>] limits it to those parts (release notes included)
    scripts/lang.py fixed [<tag>...]                # copy the corrections of shared/lang/fixed/ into the catalogs
  `translate` and `glossary` take --draft and --check: what `mesh llm` picks each with ("--kind claude --tier strong").

A text is marked where it is written: `t!("…")` (Rust), `t('…')` / `t("…")` (TypeScript, Kotlin); `tn` for plurals;
`en` for a text that code compares or hands on, which stays English and is translated where it is drawn (`tr`); in the
daemon, `say.Say` / `say.N` and the settings' `Label:` and `Group:`. A line that holds a text on purpose outside `t`
says `lang:ok` in a comment; a whole file, `lang:file-ok`.
"""

from __future__ import annotations

import json
import re
import subprocess
import sys
import unicodedata
from dataclasses import dataclass
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
LANG = ROOT / "shared" / "lang"
TODO = LANG / "todo.txt"

PARTS = {
    "web": ("web/src", (".ts", ".tsx")),
    "site": ("site/src", (".ts", ".tsx")),
    "app": ("app/crates", (".rs",)),
    "android": ("android/app/src/main/kotlin", (".kt",)),
    "daemon": ("daemon/internal", (".go",)),
}
SKIP = re.compile(r"(^|/)(gen|codegen|target|node_modules)/|\.test\.tsx?$|_test\.go$|test-setup\.ts$|\.d\.ts$")
# The modules that hold the mechanism name the functions they define.
MODULES = {"web/src/lang.ts", "site/src/lang.tsx", "app/crates/client/src/lang.rs", "android/app/src/main/kotlin/dev/agentmesh/android/lang/Lang.kt", "daemon/internal/say/say.go"}


@dataclass
class Lit:
    value: str
    line: int
    start: int
    plain: bool  # written out whole: no interpolation


ESCAPES = {"n": "\n", "t": "\t", "r": "\r", "0": "\0"}
REGEX_AFTER = set("(=:,[!&|?{};+-*%^~<\n")


def unescape(raw: str) -> str:
    def sub(m: re.Match) -> str:
        e = str(m.group(1))
        if e[0] == "u":
            return chr(int(e.strip("u{}"), 16))
        return ESCAPES.get(e, e)

    return re.sub(r"\\(u\{[0-9a-fA-F]+\}|u[0-9a-fA-F]{4}|\r?\n\s*|.)", lambda m: "" if m.group(1)[0] in "\r\n" else sub(m), raw)


class Source:
    """A file with its string literals taken out (`§<n>§` in `code`) and its comments blanked."""

    def __init__(self, text: str, suffix: str):
        self.text = text
        self.rust = suffix == ".rs"
        self.ts = suffix in (".ts", ".tsx")
        self.kotlin = suffix == ".kt"
        self.go = suffix == ".go"
        self.lits: list[Lit] = []
        self.ok: set[int] = set()
        out: list[str] = []
        self._code(0, out, closing=None)
        self.code = "".join(out)

    def line_of(self, i: int) -> int:
        return self.text.count("\n", 0, i) + 1

    def _comment(self, start: int, end: int, out: list[str]) -> None:
        body = self.text[start:end]
        if "lang:ok" in body:
            first, last = self.line_of(start), self.line_of(end)
            # A comment alone on its line speaks of the line under it.
            self.ok.update(range(first, last + 2))
        out.append(re.sub(r"[^\n]", " ", body))

    def _code(self, i: int, out: list[str], closing: str | None) -> int:
        text, n, depth = self.text, len(self.text), 0
        while i < n:
            c = text[i]
            if closing and c == "}" and depth == 0:
                return i
            if c == "{":
                depth += 1
            elif c == "}":
                depth -= 1
            if text.startswith("//", i):
                end = text.find("\n", i)
                end = n if end < 0 else end
                self._comment(i, end, out)
                i = end
                continue
            if text.startswith("/*", i):
                end = text.find("*/", i + 2)
                end = n if end < 0 else end + 2
                self._comment(i, end, out)
                i = end
                continue
            prev = text[i - 1] if i else "\n"
            if self.rust and c in "rb" and not (prev.isalnum() or prev == "_"):
                m = re.compile(r'b?r(#*)"').match(text, i)
                if m:
                    end = text.find('"' + m.group(1), m.end())
                    end = n if end < 0 else end
                    self._lit(text[m.end():end], i, True, out)
                    i = end + 1 + len(m.group(1))
                    continue
            if self.kotlin and text.startswith('"""', i):
                end = text.find('"""', i + 3)
                end = n if end < 0 else end
                raw = text[i + 3:end]
                self._lit(raw, i, "$" not in raw, out)
                i = end + 3
                continue
            if c == '"' or (c == "'" and self.ts) or (c == "`" and (self.ts or self.go)):
                # `Don't` in the text of a JSX element opens no string.
                if not (self.ts and c != "`" and prev.isalpha()):
                    end = self._string(i, out)
                    if end is not None:
                        i = end
                        continue
            if c == "'" and (self.rust or self.kotlin or self.go):
                m = re.compile(r"'(\\[^']+|\\'|[^'\\\n])'").match(text, i)
                if m:
                    out.append(" " * (m.end() - i))
                    i = m.end()
                    continue
            if c == "/" and self.ts:
                before = text[:i].rstrip(" \t")
                if (not before or before[-1] in REGEX_AFTER or before.endswith("return")) and not before.endswith("<"):
                    m = re.compile(r"/(\\.|\[(\\.|[^\]\\\n])*\]|[^/\\\n\[])+/[a-z]*").match(text, i)
                    if m:
                        out.append(" " * (m.end() - i))
                        i = m.end()
                        continue
            out.append(c)
            i += 1
        return i

    def _lit(self, raw: str, start: int, plain: bool, out: list[str], at: int | None = None) -> None:
        lit = Lit(raw, self.line_of(start), start, plain)
        if at is None:
            out.append(f"§{len(self.lits)}§")
            self.lits.append(lit)
        else:
            out[at] = f"§{len(self.lits)}§"
            self.lits.append(lit)
        out.append("\n" * self.text.count("\n", start, start + len(raw)))

    def _string(self, i: int, out: list[str]) -> int | None:
        text, quote, n = self.text, self.text[i], len(self.text)
        multi = quote == "`" or self.rust
        interpolates = (quote == "`" and self.ts) or (self.kotlin and quote == '"')
        j, raw, plain, inner = i + 1, [], True, []
        while j < n:
            c = text[j]
            if c == "\\" and not (self.go and quote == "`"):
                raw.append(text[j:j + 2])
                j += 2
                continue
            if c == quote:
                break
            if c == "\n" and not multi:
                return None
            if interpolates and text.startswith("${", j):
                sub: list[str] = []
                end = self._code(j + 2, sub, closing="}")
                inner.append("".join(sub))
                raw.append("{}")
                plain, j = False, end + 1
                continue
            if self.kotlin and quote == '"' and c == "$" and j + 1 < n and (text[j + 1].isalpha() or text[j + 1] == "_"):
                raw.append("{}")
                plain, j = False, j + 2
                while j < n and (text[j].isalnum() or text[j] == "_"):
                    j += 1
                continue
            raw.append(c)
            j += 1
        else:
            return None
        value = "".join(raw)
        if not (self.go and quote == "`"):
            value = unescape(value)
        at = len(out)
        out.append("")
        self._lit(value, i, plain, out, at=at)
        # What an interpolation holds is code like any other: its strings are read with it.
        out.extend(f" {{{code}}} " for code in inner)
        return j + 1


# A marked call and the literals it starts with.
MARK = {
    ".rs": re.compile(r"(?<![\w.])(t|tn|en)!\(\s*(?=(.?))"),
    ".ts": re.compile(r"(?<![\w.$])(t|tn|en)\(\s*(?=(.?))"),
    ".tsx": re.compile(r"(?<![\w.$])(t|tn|tx|en)\(\s*(?=(.?))"),
    ".kt": re.compile(r"(?<![\w.])(?<!fun )(t|tn|en)\(\s*(?=(.?))"),
    ".go": re.compile(r"(?<![\w.])say\.(Say|N)\(\s*(?=(.?))"),
}
LITREF = re.compile(r"\s*§(\d+)§")
# A literal that is a whole argument of its own: not the name in Kotlin's `"day" to day`.
WHOLE_ARG = re.compile(r"\s*§(\d+)§\s*(?=[,)])")


@dataclass
class Text:
    english: str
    one: str | None  # the singular of a plural
    drawn_later: bool  # `en` / `say`: matched back to this template where it is shown
    path: str
    line: int
    context: str | None = None  # which meaning, for a word with two


def marked(src: Source, suffix: str, path: str) -> tuple[list[Text], set[int], list[str]]:
    """The texts a file marks, the literals they cover and what is wrong with the marks."""
    texts, covered, wrong = [], set(), []
    for m in MARK[suffix].finditer(src.code):
        name = m.group(1)
        line = src.code.count("\n", 0, m.start()) + 1
        want = 2 if name in ("tn", "N") else 1
        pos, lits = m.end(), []
        while len(lits) < want:
            found = LITREF.match(src.code, pos)
            if not found:
                break
            lit = src.lits[int(found.group(1))]
            covered.add(int(found.group(1)))
            lits.append(lit)
            pos = found.end()
            comma = re.compile(r"\s*,").match(src.code, pos)
            if not comma:
                break
            pos = comma.end()
        if len(lits) < want or not all(x.plain for x in lits):
            wrong.append(f"{path}:{line}: `{name}` takes its text written out, with placeholders like {{name}}")
            continue
        context = None
        if name in ("t", "en") and (found := WHOLE_ARG.match(src.code, pos)):
            context = src.lits[int(found.group(1))].value
            covered.add(int(found.group(1)))
        if line not in src.ok and (missing := unfilled(src, name, lits, pos)):
            wrong.append(f"{path}:{line}: `{name}` gives no value for {missing}")
        later = name in ("en", "Say", "N")
        if later and line not in src.ok and any(ADJACENT.search(x.value) for x in lits):
            wrong.append(f"{path}:{line}: `{name}` is matched back where it is shown: put text between two placeholders")
        texts.append(Text(lits[-1].value, lits[0].value if want == 2 else None, later, path, line, context))
    return texts, covered, wrong


def call_rest(code: str, pos: int) -> list[str]:
    """The arguments of a call after `pos`, split at its own commas."""
    depth, parts, start = 0, [], pos
    for i in range(pos, len(code)):
        c = code[i]
        if c in "([{":
            depth += 1
        elif c in ")]}" and depth:
            depth -= 1
        elif c == ")" or (c == "," and not depth):
            parts.append(code[start:i])
            if c == ")":
                break
            start = i + 1
    return [p for p in parts if p.strip()]


def unfilled(src: Source, name: str, lits: list[Lit], pos: int) -> str:
    """The placeholders a call leaves in its text."""
    wanted = list(dict.fromkeys(PLACEHOLDER.findall(" ".join(x.value for x in lits))))
    if name in ("tn", "N"):
        wanted = [w for w in wanted if w != "{n}"]
    if not wanted:
        return ""
    args = call_rest(src.code, pos)
    if name in ("Say", "N"):
        # `say` fills them in order; `say.N` takes its count first.
        given = len(args) - (name == "N")
        return "" if given == len(wanted) else ", ".join(wanted[max(given, 0):]) or "more values than it has placeholders"
    # The others name each value: `day = day`, `{ day }`, `"day" to day`.
    text = LITREF.sub(lambda m: f" {src.lits[int(m.group(1))].value} ", " ".join(args))
    return ", ".join(w for w in wanted if not re.search(rf"\b{w[1:-1]}\b", text))


def settings_names(src: Source, path: str) -> list[Text]:
    """The labels and group names of the daemon's settings, which the apps show."""
    out = []
    for m in re.finditer(r"\b(?:Label|Group):\s*§(\d+)§", src.code):
        lit = src.lits[int(m.group(1))]
        out.append(Text(lit.value, None, True, path, lit.line))
    return out


# What a literal stands after when it is no text of the interface.
NOT_TEXT_CALLEES = re.compile(
    r"(^|\.|::)(cn|clsx|cva|matches!|assert\w*!?|debug_assert\w*!|eprintln!|println!|eprint!|print!|writeln!|panic!|unreachable!|expect|bail!|anyhow!|ensure!"
    r"|debug!|info!|warn!|error!|trace!|log|d|w|e|i|require|check|Error|RegExp|querySelector\w*|getElementById|addEventListener|getItem|setItem"
    r"|includes|startsWith|endsWith|starts_with|ends_with|startsWith|endsWith|contains|strip_prefix|strip_suffix|split|replace|env|var)$"
)
NOT_TEXT_ATTRS = re.compile(
    r"(?<![\w-])(className|class|id|key|type|role|d|viewBox|fill|stroke|href|src|rel|target|name|autoComplete|inputMode|htmlFor|transform|points|media|data-[\w-]+)\s*=\s*\{?\s*$"
)
WORD = re.compile(r"^[\"'“‘(\[]*[^\W\d_][^\W\d_'’]*(['’][^\W\d_]+)?[\"'”’)\]]*[,.:;?!…]*$")
ONE_WORD = re.compile(r"^[^A-Za-z]*[A-Z][a-z]+(['’][a-z]+)?[….?!:]?$")
# `{n} merged`: a single word a text is built round.
PART_WORD = re.compile(r"^[a-z]{4,}$")


def looks_like_text(value: str) -> bool:
    bare = re.sub(r"\$?\{[^{}]*\}", " ", value)
    if not re.search(r"[A-Za-z]{2}", bare):
        return False
    words = bare.split()
    if len(words) == 1:
        return bool(ONE_WORD.match(words[0]) or (PART_WORD.match(words[0]) and value != words[0]))
    return sum(bool(WORD.match(w)) for w in words) >= 2


def enclosing_call(code: str, pos: int) -> str:
    depth, i = 0, pos - 1
    while i >= 0 and pos - i < 600:
        c = code[i]
        if c in ")]}":
            depth += 1
        elif c in "([{":
            if depth == 0:
                if c != "(":
                    return ""
                m = re.search(r"([\w.:]+!?)$", code[max(0, i - 80):i])
                return m.group(1) if m else ""
            depth -= 1
        i -= 1
    return ""


def is_text(src: Source, index: int, at: int) -> bool:
    lit = src.lits[index]
    if not looks_like_text(lit.value) or lit.line in src.ok:
        return False
    before = src.code[max(0, at - 200):at]
    after = src.code[at + len(f"§{index}§"):at + len(f"§{index}§") + 40]
    if re.search(r"(==|!=|\bimport|\bfrom|\bpackage)\s*$", before) or re.match(r"\s*(==|!=)", after):
        return False
    # A pattern or a key, not a value: `"x" =>`, `"x" | "y" =>`, Kotlin's `"x" ->`, TypeScript's `'x': …`.
    if re.match(r"\s*(=>|->|\|(?!\|))", after) or re.search(r"\bcase\s*$", before):
        return False
    if src.ts and re.match(r"\s*:", after) and re.search(r"[{,]\s*$", before):
        return False
    if NOT_TEXT_ATTRS.search(before) or re.search(r"(#!?\[[^\]\n]*|@\w+\([^)\n]*)$", before):
        return False
    return not NOT_TEXT_CALLEES.search(enclosing_call(src.code, at))


def jsx_texts(src: Source) -> list[tuple[int, str]]:
    """Words written between the tags of JSX."""
    out = []
    for m in re.finditer(r"(?<![=\-\s])>([^<>{}§;=]*)(?=<[/A-Za-z>]|\{)|\}([^<>{}§;=()\[\]]*)(?=</)", src.code):
        body = m.group(1) if m.group(1) is not None else m.group(2)
        if not re.search(r"[A-Za-z]{2}", body) or re.search(r"[|&]{2}|\?\s*$|^\s*([):]|(if|return|const|let|else|for|switch|export|function)\b)", body):
            continue
        line = src.code.count("\n", 0, m.start() + 1 + len(body) - len(body.lstrip())) + 1
        if line not in src.ok:
            out.append((line, " ".join(body.split())))
    return out


def at_start(src: Source) -> list[int]:
    """Lines of a `t` whose result is stored once, so it would keep the language the program started in."""
    if not (src.ts or src.kotlin):
        return []
    head = r"(?:export\s+)?(?:const|let)\s" if src.ts else r"(?:(?:private|internal)\s+)?(?:const\s+)?val\s"
    lines = []
    for m in re.finditer(rf"^{head}(?s:.*?)(?=^[^\s\]\}})]|\Z)", src.code, re.M):
        body = m.group(0)
        call = re.search(r"(?<![\w.$])t[nx]?\(", body)
        if call and not re.search(r"=>|\bfunction\b|\bget\(\)|\bby lazy\b", body[:call.start()]):
            lines.append(src.code.count("\n", 0, m.start() + call.start()) + 1)
    return lines


def files(part: str) -> list[Path]:
    base, suffixes = PARTS[part]
    return sorted(
        p for p in (ROOT / base).rglob("*")
        if p.suffix in suffixes and p.is_file() and not SKIP.search(p.relative_to(ROOT).as_posix()) and p.relative_to(ROOT).as_posix() not in MODULES
    )


def read(path: Path) -> Source:
    text = path.read_text(encoding="utf-8")
    if path.suffix == ".rs":
        cut = re.search(r"^#\[cfg\(test\)\]\s*\n(pub(\(\w+\))? )?mod \w+ \{", text, re.M)
        text = text[:cut.start()] if cut else text
    return Source(text, path.suffix)


def check_file(part: str, path: Path) -> tuple[list[str], list[str]]:
    """(what is wrong with the marks, the texts left outside them)."""
    rel = path.relative_to(ROOT).as_posix()
    src = read(path)
    if "lang:file-ok" in src.text:
        return [], []
    _, covered, wrong = marked(src, path.suffix, rel)
    wrong += [f"{rel}:{line}: this `t` runs once and keeps that language: call it where the text is drawn" for line in at_start(src)]
    loose = []
    if part == "daemon":
        # What the daemon sends an app as a notice goes through `say`; its other words are for agents and the CLI.
        for block in re.finditer(r"notice\.Notice\{(?:[^{}]|\{[^{}]*\})*\}", src.code):
            for m in re.finditer(r"\b(Title|Body):\s*§(\d+)§", block.group(0)):
                lit = src.lits[int(m.group(2))]
                if looks_like_text(lit.value) and lit.line not in src.ok:
                    loose.append(f"{rel}:{lit.line}: a notice's {m.group(1)} goes through say.Say: {lit.value!r}")
        return wrong, loose
    for m in re.finditer(r"§(\d+)§", src.code):
        index = int(m.group(1))
        if index not in covered and is_text(src, index, m.start()):
            loose.append(f"{rel}:{src.lits[index].line}: {src.lits[index].value!r}")
    if path.suffix == ".tsx":
        loose += [f"{rel}:{line}: {body!r}" for line, body in jsx_texts(src)]
    return wrong, loose


# Where a literal is drawn as it is written, so that wrapping it changes nothing else.
PLAIN_PLACE = {
    ".tsx": re.compile(r"(?<![\w-])(title|placeholder|aria-label|label|alt|about|heading)=$"),
    ".rs": re.compile(r"\.(child|label|tooltip|tip|placeholder|title|description|accessibility_label)\($"),
    ".kt": re.compile(r"(\bText\(|\b(contentDescription|label|title|placeholder|text)\s*=\s*)$"),
}
JSX_PLAIN = re.compile(r"(?<![=\-\s])>\s*([^<>{}]*[A-Za-z]{2}[^<>{}]*?)\s*(?=</)")


def quoted(text: str) -> str:
    return f'"{text}"' if "'" in text else f"'{text}'"


def import_line(path: Path) -> str:
    if path.suffix == ".tsx":
        return "import { t } from '@/lang'"
    if path.suffix == ".kt":
        return "import dev.agentmesh.android.lang.t"
    return "use crate::t;" if path.relative_to(ROOT).as_posix().startswith("app/crates/client/") else "use agent_mesh_client::t;"


def with_import(text: str, line: str) -> str:
    if re.search(rf"^{re.escape(line)}$", text, re.M):
        return text
    imports = list(re.finditer(r"^(import|use) [^\n{]*(\{[^}]*\})?[^\n]*\n", text, re.M))
    at = imports[-1].end() if imports else 0
    return text[:at] + line + "\n" + text[at:]


def mark(path: Path) -> int:
    """Wrap the plain cases of a file; the number wrapped. The site has no `t` yet."""
    place = PLAIN_PLACE.get(path.suffix)
    text = path.read_text(encoding="utf-8")
    if not place or path.relative_to(ROOT).parts[0] == "site" or "lang:file-ok" in text:
        return 0
    src = read(path)
    covered = marked(src, path.suffix, "")[1]
    edits = []
    for index, lit in enumerate(src.lits):
        quote = text[lit.start:lit.start + 1]
        if index in covered or not lit.plain or lit.line in src.ok or quote not in ('"', "'") or not looks_like_text(lit.value):
            continue
        literal = re.compile(rf"{quote}(\\.|[^{quote}\\\n])*{quote}").match(text, lit.start)
        if not literal or not place.search(text[max(0, lit.start - 60):lit.start]):
            continue
        new = {".rs": "t!({})", ".kt": "t({})", ".tsx": "{{t({})}}"}[path.suffix].format(literal.group(0))
        edits.append((lit.start, literal.end(), new))
    if path.suffix == ".tsx":
        for m in JSX_PLAIN.finditer(text):
            words = " ".join(m.group(1).split())
            if looks_like_text(words) and src.line_of(m.start(1)) not in src.ok and not re.search(r"[&;=\\]", words):
                edits.append((m.start(1), m.end(1), f"{{t({quoted(words)})}}"))
    for start, end, new in sorted(edits, reverse=True):
        text = text[:start] + new + text[end:]
    if edits:
        path.write_text(with_import(text, import_line(path)), encoding="utf-8")
    return len(edits)


def listed() -> set[str]:
    if not TODO.exists():
        return set()
    return {line.strip() for line in TODO.read_text(encoding="utf-8").splitlines() if line.strip() and not line.startswith("#")}


def grown() -> list[str]:
    """Entries of the to-do list that the branch added: it may only shrink."""
    rel = TODO.relative_to(ROOT).as_posix()
    base = subprocess.run(["git", "-C", str(ROOT), "merge-base", "HEAD", "origin/main"], capture_output=True, text=True).stdout.strip()
    if not base:
        return []
    old = subprocess.run(["git", "-C", str(ROOT), "show", f"{base}:{rel}"], capture_output=True, text=True)
    if old.returncode:
        return []  # the list is new on this branch
    return sorted(listed() - set(old.stdout.splitlines()))


PLACEHOLDER = re.compile(r"\{\w+\}")
# A Markdown link's target, a bare address and a `code` span: a translation carries each as the English has it.
# ASCII-only URL chars so a CJK/Korean particle or full-width stop right after a URL or `https://` is not eaten into it.
TARGETS = re.compile(r"\]\(([^)]*)\)|(https?://[A-Za-z0-9._~:/?#\[\]@!$&'*+,;=%-]*[A-Za-z0-9_~/#@&=+%-])|`([^`]+)`")
ADJACENT = re.compile(r"\{\w+\}\{\w+\}")


def bad_translation(english: str, translated: str) -> str | None:
    if not translated.strip():
        return "is empty"
    if sorted(PLACEHOLDER.findall(english)) != sorted(PLACEHOLDER.findall(translated)):
        return "lost or added a placeholder"
    if sorted(TARGETS.findall(english)) != sorted(TARGETS.findall(translated)):
        return "changed a link or a piece of code"
    for mark in ("<", ">", "http", "www.", "]("):
        if mark in translated and mark not in english:
            return f"has markup or a link ({mark!r})"
    if any(unicodedata.category(c) in ("Cc", "Cf") and c != "\n" for c in translated if c not in english):
        return "has an invisible character"
    return None


def catalog_faults() -> list[str]:
    faults = []
    for path in sorted(LANG.glob("*.json")) + sorted(LANG.glob("fixed/*.json")):
        if path.name == "glossary.json":
            continue
        data = json.loads(path.read_text(encoding="utf-8"))
        for section in ("texts", "patterns"):
            for english, value in data.get(section, {}).items():
                # A plural's forms: the singular of a language may leave the number out.
                forms = value.values() if isinstance(value, dict) else [value]
                for form in forms:
                    if not isinstance(form, str):
                        faults.append(f"{path.relative_to(ROOT).as_posix()}: {english!r} is not a text")
                        continue
                    why = bad_translation(english, form)
                    # A plural's form may say "one agent" for `{n}`.
                    if why and why.startswith("lost") and isinstance(value, dict):
                        why = bad_translation(english.replace("{n}", ""), form.replace("{n}", ""))
                    if why:
                        faults.append(f"{path.relative_to(ROOT).as_posix()}: {english!r} {why}")
        if path.parent.name == "fixed":
            used = json.loads((LANG / path.name).read_text(encoding="utf-8")) if (LANG / path.name).exists() else {}
            faults += [f"{path.relative_to(ROOT).as_posix()}: {key!r} is not in the catalog yet: run scripts/lang.py fixed"
                       for section in ("texts", "patterns") for key, value in data.get(section, {}).items() if used.get(section, {}).get(key) != value]
    return faults


def check(part: str, one: str | None) -> int:
    skip = set() if one else listed()
    faults, converted = [], []
    for path in [ROOT / one] if one else files(part):
        rel = path.relative_to(ROOT).as_posix()
        wrong, loose = check_file(part, path)
        faults += wrong
        if rel not in skip:
            faults += loose
        elif not loose:
            converted.append(rel)
    if not one:
        faults += catalog_faults()
        faults += [f"{TODO.relative_to(ROOT).as_posix()}: {p} was added: the list only shrinks" for p in grown()]
        faults += [f"{TODO.relative_to(ROOT).as_posix()}: {p} is converted or gone: take it off the list" for p in converted]
        base = PARTS[part][0] + "/"
        faults += [f"{TODO.relative_to(ROOT).as_posix()}: {p} is gone: take it off the list" for p in sorted(skip) if p.startswith(base) and not (ROOT / p).exists()]
    for f in faults:
        print(f)
    if faults:
        print(f"lang.py: {len(faults)} to fix in {part}. A text of the interface is marked with t / tn / en (docs/languages.md); "
              "`lang:ok` in a comment keeps one in English on purpose.", file=sys.stderr)
    return 1 if faults else 0


def privacy_texts() -> list[Text]:
    """The paragraphs under the line of docs/privacy.md, as site/src/page/privacy.tsx splits them."""
    rel = "docs/privacy.md"
    text = (ROOT / rel).read_text(encoding="utf-8")
    body = text.split("\n---\n")[1].strip()
    return [Text(p, None, False, rel, text[: text.index(p)].count("\n") + 1) for p in re.split(r"\n{2,}", body)]


def all_texts(parts: list[str], with_notes: bool = True) -> list[Text]:
    out = []
    for part in parts:
        if part == "site":
            out += privacy_texts()
        for path in files(part):
            rel = path.relative_to(ROOT).as_posix()
            src = read(path)
            out += marked(src, path.suffix, rel)[0]
            if rel.startswith("daemon/internal/settings/"):
                out += settings_names(src, rel)
    if with_notes:
        sys.path.insert(0, str(Path(__file__).resolve().parent))
        import notes
        out += [Text(text, None, True, path, line) for text, path, line in notes.notes_texts(ROOT)]
    return out


def write_todo() -> None:
    left = []
    for part in PARTS:
        left += [p.relative_to(ROOT).as_posix() for p in files(part) if check_file(part, p)[1]]
    TODO.parent.mkdir(parents=True, exist_ok=True)
    TODO.write_text("# Files whose texts are not marked yet (scripts/lang.py). The list only shrinks.\n" + "".join(f"{p}\n" for p in left), encoding="utf-8")
    print(f"{len(left)} files")


def main(argv: list[str]) -> int:
    # No `match` statement: macOS still ships a Python without it.
    command, rest = (argv[0], argv[1:]) if argv else ("", [])
    if command == "check" and rest and rest[0] in PARTS:
        if len(rest) == 1:
            return check(rest[0], None)
        if len(rest) == 3 and rest[1] == "--file":
            return check(rest[0], rest[2])
    elif command == "texts" and all(p in PARTS for p in rest):
        print(json.dumps([t.__dict__ for t in all_texts(rest or list(PARTS), with_notes=not rest)], ensure_ascii=False, indent=1))
        return 0
    elif command == "mark" and rest:
        for path in rest:
            print(f"{path}: {mark((ROOT / path).resolve())} wrapped")
        return 0
    elif command == "todo" and not rest:
        write_todo()
        return 0
    elif command in ("translate", "glossary", "missing", "fixed"):
        return models(command, rest)
    print(__doc__, file=sys.stderr)
    return 2


def models(command: str, rest: list[str]) -> int:
    sys.modules.setdefault("lang", sys.modules[__name__])
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    import lang_translate

    opts: dict[str, str | None] = {"--draft": "", "--check": "", "--texts": "", "--out": "", "--minutes": "", "--parts": None}
    tags: list[str] = []
    args = iter(rest)
    for a in args:
        if a in opts:
            opts[a] = next(args, "")
        else:
            tags.append(a)
    # None means the flag was not given; an empty value names no part and is refused rather than read as every part.
    chosen = list(PARTS)
    if opts["--parts"] is not None:
        chosen = opts["--parts"].split(",")
        if not opts["--parts"] or any(p not in PARTS for p in chosen):
            print(f"lang.py: --parts needs parts among {', '.join(PARTS)}", file=sys.stderr)
            return 2
    if tags == ["all"] or (command in ("missing", "fixed") and not tags):
        tags = list(lang_translate.TAGS)
    if not tags or any(t not in lang_translate.TAGS for t in tags):
        print(f"lang.py: name languages among {', '.join(lang_translate.TAGS)}", file=sys.stderr)
        return 2
    if command == "glossary":
        return lang_translate.glossary(tags, opts["--draft"], opts["--check"])
    if command == "fixed":
        return lang_translate.fixed(tags)
    texts = [Text(**t) for t in json.loads(Path(opts["--texts"]).read_text(encoding="utf-8"))] if opts["--texts"] else all_texts(chosen, with_notes=True)
    if command == "missing":
        return lang_translate.missing(tags, texts)
    out = Path(opts["--out"]) if opts["--out"] else LANG
    minutes = float(opts["--minutes"]) if opts["--minutes"] else None
    # A scoped translate never prunes: keys of the parts it did not name stay in the catalogs.
    return lang_translate.translate(tags, texts, out, opts["--draft"], opts["--check"],
                                    prune=not opts["--texts"] and not opts["--parts"] and not listed(), minutes=minutes)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
