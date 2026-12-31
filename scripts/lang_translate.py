"""`lang.py translate`, `glossary` and `missing`: models fill the catalogs (docs/languages.md).

One model drafts, a model of another family corrects. A text that deletes, approves, allows, pays or stops is also
translated back and compared; one that still differs after a retry stays English, listed under `english` in its catalog.
"""

from __future__ import annotations

import json
import re
import shlex
import subprocess
from pathlib import Path

import lang

BATCH = 60
GLOSSARY = lang.LANG / "glossary.json"
# tag: (its English name, the plural categories a count can fall in)
TAGS = {
    "zh-Hans": ("Simplified Chinese", ("other",)),
    "zh-Hant": ("Traditional Chinese (Taiwan)", ("other",)),
    "ja": ("Japanese", ("other",)),
    "ko": ("Korean", ("other",)),
    "vi": ("Vietnamese", ("other",)),
    "id": ("Indonesian", ("other",)),
    "pt-BR": ("Brazilian Portuguese", ("one", "other")),
    "es": ("Spanish", ("one", "other")),
    "fr": ("French", ("one", "other")),
    "de": ("German", ("one", "other")),
    "it": ("Italian", ("one", "other")),
    "nl": ("Dutch", ("one", "other")),
    "sv": ("Swedish", ("one", "other")),
    "ru": ("Russian", ("one", "few", "many", "other")),
    "pl": ("Polish", ("one", "few", "many", "other")),
    "uk": ("Ukrainian", ("one", "few", "many", "other")),
    "cs": ("Czech", ("one", "few", "other")),
    "sk": ("Slovak", ("one", "few", "other")),
    "hu": ("Hungarian", ("one", "other")),
    "ro": ("Romanian", ("one", "few", "other")),
    "bg": ("Bulgarian", ("one", "other")),
    "el": ("Greek", ("one", "other")),
    "tr": ("Turkish", ("one", "other")),
}
# What a wrong word would cost something: these are translated back.
RISKY = re.compile(r"\b(delet|remov|approv|allow|deny|denied|reject|pay|paid|buy|purchas|stop|kill|discard|revert|revok|reset|eras|forget|unpair|overwrit)\w*", re.IGNORECASE)

ABOUT = """You translate the interface of agent-mesh, a developer tool: a background program (the host) runs AI coding agents in terminals.
A lead agent plans and supervises workers, each in its own git worktree; the user watches them, answers their questions, approves their
plans and tool calls, and merges their pull requests from a desktop app, a browser page and an Android app.

Rules:
- Translate the meaning the code shows, not the English word. Each text comes with the code around it and the texts near it.
- Keep every placeholder like {name} exactly, none added. No markup, links or quotes that the English does not have.
- Short, natural interface wording. A button or label stays as short as the English when the language allows it.
- A word listed as kept stays in English. A term of the glossary is always translated with its word there.
"""


# The tokens of this run, in and out, by the model that answered.
SPENT: dict[str, list[int]] = {}


def llm(pick: str, system: str, prompt: str, schema: dict) -> tuple[dict, str]:
    """One `mesh llm` call: the answer and the family of the model that gave it."""
    cmd = ["mesh", "llm", *shlex.split(pick), "--job", "understand", "--label", "lang:translate", "--format", "json",
           "--timeout-seconds", "900", "--system", system, "--schema", json.dumps(schema), "--prompt", "@-"]
    run = subprocess.run(cmd, input=prompt, capture_output=True, text=True, check=False)
    if run.returncode:
        raise SystemExit(f"lang.py: the call failed ({pick}): {run.stderr.strip()[-600:]}")
    reply = json.loads(run.stdout)
    used = int(reply.get("inputTokens", 0)), int(reply.get("outputTokens", 0))
    total = SPENT.setdefault(f"{reply['kind']}/{reply['model']}", [0, 0])
    total[:] = total[0] + used[0], total[1] + used[1]
    print(f"  {reply['kind']}/{reply['model']}: {used[0]} in, {used[1]} out", flush=True)
    return json.loads(reply["json"]), family(reply["model"])


def family(model: str) -> str:
    name = model.split("/")[-1].lower()
    if name.startswith(("claude", "haiku", "sonnet", "opus", "fable")):
        return "claude"
    if name.startswith(("gemini", "argon", "hydrogen", "helium", "neon", "carbon", "flash")):
        return "gemini"
    found = re.match(r"[a-z]+", name)
    return found.group(0) if found else name


def listing(name: str, **fields: dict) -> dict:
    return {"type": "object", "properties": {name: {"type": "array", "items": {"type": "object", "required": ["id"], "properties": {"id": {"type": "integer"}, **fields}}}},
            "required": [name]}


FORMS = {"type": "object", "properties": {c: {"type": "string"} for c in ("zero", "one", "two", "few", "many", "other")}}
TRANSLATIONS = listing("translations", text={"type": "string"}, forms=FORMS)
CORRECTIONS = listing("corrections", text={"type": "string"}, forms=FORMS, why={"type": "string"})


def other_family(check: str, drafter: str, system: str, prompt: str, schema: dict) -> tuple[dict, str]:
    """The answer of a model whose family is not the drafter's, and the pick that gave it. `check` empty tries each CLI."""
    failed = []
    for pick in [check] if check else ANY_STRONG:
        try:
            got, checker = llm(pick, system, prompt, schema)
        except SystemExit as e:
            failed.append(str(e))
            continue
        if checker != drafter:
            return got, pick
        failed.append(f"lang.py: {pick} answered with {checker}, the drafter's family: name another with --draft or --check")
    raise SystemExit("\n".join(failed))


def key_of(t: lang.Text) -> str:
    return f"{t.english}|{t.context}" if t.context else t.english


def sections_of(item: dict) -> list[tuple[str, str]]:
    """Every (section, key) a catalog must hold for `item`: direct uses need `texts`, `en`/`say` with placeholders need `patterns`, and a `say.N` plural needs its singular too."""
    out: list[tuple[str, str]] = []
    has_ph = bool(lang.PLACEHOLDER.search(item["english"]))
    if item["direct"] or not has_ph:
        out.append(("texts", item["key"]))
    if item["later"] and has_ph:
        out.append(("patterns", item["key"]))
        if item["one"] and item["one"] != item["english"] and lang.PLACEHOLDER.search(item["one"]):
            out.append(("patterns", item["one"]))
    return out


def items_of(texts: list[lang.Text]) -> list[dict]:
    """One item a catalog key, with the code round one place it is used and the texts near it: context is most of the cost."""
    by_file: dict[str, list[lang.Text]] = {}
    for t in texts:
        by_file.setdefault(t.path, []).append(t)
    lines: dict[str, list[str]] = {}
    items: dict[str, dict] = {}
    for t in texts:
        if t.path not in lines:
            lines[t.path] = (lang.ROOT / t.path).read_text(encoding="utf-8").splitlines()
        note = t.path.startswith("daemon/share/notes/")
        item = items.get(key_of(t))
        if not item:
            item = items[key_of(t)] = {
                "key": key_of(t), "english": t.english, "one": t.one, "context": t.context,
                "direct": not t.drawn_later, "later": t.drawn_later, "note_only": note,
                "plain": not t.drawn_later and t.one is None,
            }
            item["near"] = [o.english[:60] for o in by_file[t.path] if o is not t and abs(o.line - t.line) <= 8][:5]
            code = "\n".join(line.strip()[:100] for line in lines[t.path][max(0, t.line - 3):t.line + 1])
            item["place"] = f"{t.path}:{t.line}\n{code}"
        else:
            item["direct"] |= not t.drawn_later
            item["later"] |= t.drawn_later
            item["note_only"] &= note
            item["plain"] |= not t.drawn_later and t.one is None
            if t.one and not item["one"]:
                item["one"] = t.one
    return list(items.values())


def ask_of(items: list[dict], tag: str, extra: dict[str, dict] | None = None) -> str:
    out = []
    for i, item in enumerate(items):
        one = {"id": i, "english": item["english"]}
        if item["one"]:
            one["singular"] = item["one"]
            one["give_forms"] = list(TAGS[tag][1])
        if item["context"]:
            one["meaning"] = item["context"]
        if item["near"]:
            one["near"] = item["near"]
        one["code"] = item["place"]
        one.update((extra or {}).get(item["key"], {}))
        out.append(one)
    return json.dumps(out, ensure_ascii=False, separators=(",", ":"))


def system_of(tag: str, task: str) -> str:
    if not GLOSSARY.exists():
        raise SystemExit(f"lang.py: {GLOSSARY.name} is missing")
    g = json.loads(GLOSSARY.read_text(encoding="utf-8"))
    words = [f"- {term} ({t['means']}): {t[tag]}" for term, t in g["terms"].items() if tag in t]
    if not words:
        raise SystemExit(f"lang.py: the glossary has no words for {tag}: scripts/lang.py glossary {tag}")
    return "\n".join([ABOUT, f"Language: {TAGS[tag][0]} ({tag}). {g['styles'].get(tag, '')}", "Kept in English: " + ", ".join(g["keep"]) + ".",
                      "Glossary:", *words, "", task])


def value_of(answer: dict, item: dict, tag: str) -> tuple[str | dict | None, str | None]:
    """The catalog value an answer gives an item, or why it gives none."""
    english = item["english"]
    if not item["one"]:
        text = answer.get("text")
        if not isinstance(text, str):
            return None, "no text"
        why = lang.bad_translation(english, text)
        return (None, why) if why else (text, None)
    forms = {k: v for k, v in (answer.get("forms") or {}).items() if isinstance(v, str)}
    if absent := [c for c in TAGS[tag][1] if c not in forms]:
        return None, f"no form for {', '.join(absent)}"
    for form in forms.values():
        why = lang.bad_translation(english, form)
        if why and why.startswith("lost"):
            why = lang.bad_translation(english.replace("{n}", ""), form.replace("{n}", ""))
        if why:
            return None, why
    return forms, None


def by_id(answers: list[dict], items: list[dict], tag: str) -> tuple[dict[str, object], dict[str, str]]:
    values, faults = {}, {}
    for a in answers:
        if isinstance(a.get("id"), int) and 0 <= a["id"] < len(items):
            item = items[a["id"]]
            value, why = value_of(a, item, tag)
            if why:
                faults[item["key"]] = why
            else:
                values[item["key"]] = value
    return values, faults


# With no `--check`, the strong tier's own pick is often the drafter's family: then each CLI's strong tier is tried.
ANY_STRONG = ["--tier strong", *(f"--kind {kind} --tier strong" for kind in ("opencode", "claude", "codex", "agy", "cursor"))]


class Run:
    def __init__(self, tag: str, draft: str, check: str):
        self.tag, self.draft, self.check = tag, draft, check
        self.drafter = ""

    def write(self, items: list[dict], extra: dict[str, dict] | None = None) -> dict[str, object]:
        """Draft the items, once more for those that came back unusable."""
        task = "Translate every item. An item with a singular is a plural: give one form for each category in give_forms."
        values: dict[str, object] = {}
        todo, notes = items, dict(extra or {})
        for _ in range(2):
            if not todo:
                break
            got, self.drafter = llm(self.draft, system_of(self.tag, task), ask_of(todo, self.tag, notes), TRANSLATIONS)
            new, faults = by_id(got["translations"], todo, self.tag)
            values.update(new)
            todo = [i for i in todo if i["key"] not in values]
            for i in todo:
                notes[i["key"]] = {**notes.get(i["key"], {}), "last_answer_was_refused": faults.get(i["key"], "no answer")}
        return values

    def checked(self, system: str, prompt: str, schema: dict) -> dict:
        got, self.check = other_family(self.check, self.drafter, system, prompt, schema)
        return got

    def correct(self, items: list[dict], values: dict[str, object]) -> int:
        task = ("Another model drafted the translations (`draft`). Return ONLY the items you would change: a wrong meaning, a glossary word not used, "
                "bad grammar or unnatural wording. Say why in a few English words. An item with nothing wrong is left out.")
        have = [i for i in items if i["key"] in values]
        got = self.checked(system_of(self.tag, task), ask_of(have, self.tag, {i["key"]: {"draft": values[i["key"]]} for i in have}), CORRECTIONS)
        new, _ = by_id(got["corrections"], have, self.tag)
        changed = {k: v for k, v in new.items() if v != values[k]}
        values.update(changed)
        return len(changed)

    def shorten(self, items: list[dict], values: dict[str, object]) -> None:
        long = [i for i in items if isinstance(v := values.get(i["key"]), str) and len(i["english"]) <= 30
                and len(v) > max(1.5 * len(i["english"]), len(i["english"]) + 4)]
        if not long:
            return
        task = "These labels are too long for their place. Give a shorter wording that keeps the meaning; if none does, give the same one."
        got = self.checked(system_of(self.tag, task), ask_of(long, self.tag, {i["key"]: {"now": values[i["key"]]} for i in long}), TRANSLATIONS)
        new, _ = by_id(got["translations"], long, self.tag)
        values.update({k: v for k, v in new.items() if len(str(v)) < len(str(values[k]))})

    def differing(self, items: list[dict], values: dict[str, object]) -> dict[str, str]:
        """Translate back without the English, and return the items whose meaning came out different."""
        if not items:
            return {}
        back, _ = llm(self.draft, f"Translate these interface texts of a developer tool from {TAGS[self.tag][0]} into English, literally. Keep placeholders.",
                      json.dumps([{"id": n, "text": values[i["key"]]} for n, i in enumerate(items)], ensure_ascii=False), listing("translations", text={"type": "string"}))
        english = {a["id"]: a.get("text", "") for a in back["translations"]}
        pairs = [{"id": n, "original": i["english"], "translated_back": english.get(n, ""), "code": i["place"]} for n, i in enumerate(items)]
        got = self.checked(system_of(self.tag, "Each pair is an interface text and its translation translated back to English. A press on a wrong one can delete, approve, pay or stop. "
                           "Return ONLY the pairs whose meaning differs (another action, another object, a lost `not`), not mere wording. A glossary term that came back as a synonym is the same object."),
                           json.dumps(pairs, ensure_ascii=False, separators=(",", ":")), listing("differs", why={"type": "string"}))
        return {items[a["id"]]["key"]: f"translated back it said: {english.get(a['id'], '')!r}" for a in got["differs"]
                if isinstance(a.get("id"), int) and 0 <= a["id"] < len(items)}

    def batch(self, items: list[dict]) -> tuple[dict[str, object], list[str]]:
        values = self.write(items)
        if not values:
            return {}, []
        print(f"  {self.correct(items, values)} corrected", flush=True)
        self.shorten(items, values)
        # A button or a question before one, not a paragraph that mentions such a thing (nor release notes).
        risky = [i for i in items if i["key"] in values and len(i["english"]) <= 200 and RISKY.search(i["english"]) and not i.get("note_only")]
        doubts = self.differing(risky, values)
        english: list[str] = []
        if doubts:
            again = [i for i in risky if i["key"] in doubts]
            retried = self.write(again, {k: {"a_first_translation_was_wrong": why} for k, why in doubts.items()})
            values.update(retried)
            english = list(self.differing([i for i in again if i["key"] in retried], values)) + [i["key"] for i in again if i["key"] not in retried]
            for key in english:
                values.pop(key, None)
        return values, english


def load(path: Path) -> dict:
    return json.loads(path.read_text(encoding="utf-8")) if path.exists() else {}


def have(catalog: dict) -> set[str]:
    return set(catalog.get("texts", {})) | set(catalog.get("patterns", {})) | set(catalog.get("english", []))


def save(path: Path, catalog: dict) -> None:
    out = {s: dict(sorted(catalog.get(s, {}).items())) for s in ("texts", "patterns")}
    if catalog.get("english"):
        out["english"] = sorted(catalog["english"])
    path.write_text(json.dumps(out, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")


def apply_fixed(catalog: dict, tag: str) -> None:
    """A person's wording (`fixed/<tag>.json`) takes the model's place: the apps read the catalog alone."""
    fixed = load(lang.LANG / "fixed" / f"{tag}.json")
    for section in ("texts", "patterns"):
        for key, value in fixed.get(section, {}).items():
            catalog.setdefault(section, {})[key] = value
            if key in catalog.get("english", []):
                catalog["english"].remove(key)


def fixed(tags: list[str]) -> int:
    """Copy the corrections into the catalogs; no model is asked."""
    for tag in tags:
        catalog = load(lang.LANG / f"{tag}.json")
        apply_fixed(catalog, tag)
        save(lang.LANG / f"{tag}.json", catalog)
    return 0


def has_item(catalog: dict, item: dict) -> bool:
    """Whether `catalog` holds a matching translation (or an intentional English entry) for every section `item` needs."""
    if item["key"] in catalog.get("english", []):
        return True
    want_dict = bool(item["one"])
    for section, key in sections_of(item):
        val = catalog.get(section, {}).get(key)
        if val is None or isinstance(val, dict) != want_dict:
            return False
    return True


def existing_value(catalog: dict, item: dict) -> object | None:
    """An already-translated value of `item` in any of its sections, if its shape matches (`dict` for plural, `str` otherwise)."""
    want_dict = bool(item["one"])
    for section, key in sections_of(item):
        val = catalog.get(section, {}).get(key)
        if val is not None and isinstance(val, dict) == want_dict:
            return val
    return None


def translate(tags: list[str], texts: list[lang.Text], out: Path, draft: str, check: str, prune: bool) -> int:
    items = items_of(texts)
    keep = {s: set() for s in ("texts", "patterns")}
    for item in items:
        for section, key in sections_of(item):
            keep[section].add(key)
    keys = {i["key"] for i in items}
    out.mkdir(parents=True, exist_ok=True)
    for tag in tags:
        path = out / f"{tag}.json"
        catalog = load(path)
        # Mirror any dual-use or say.N singular value already translated in one section into its other required section(s).
        for item in items:
            if not has_item(catalog, item) and (val := existing_value(catalog, item)) is not None:
                for section, key in sections_of(item):
                    catalog.setdefault(section, {})[key] = val
        if prune:
            # What no code uses any more.
            for section in ("texts", "patterns"):
                catalog[section] = {k: v for k, v in catalog.get(section, {}).items() if k in keep[section]}
            catalog["english"] = [k for k in catalog.get("english", []) if k in keys]
        apply_fixed(catalog, tag)
        todo = [i for i in items if not has_item(catalog, i)]
        print(f"{tag}: {len(todo)} to translate", flush=True)
        run = Run(tag, draft, check)
        for at in range(0, len(todo), BATCH):
            part = todo[at:at + BATCH]
            values, english = run.batch(part)
            for i in part:
                if i["key"] in values:
                    for section, key in sections_of(i):
                        catalog.setdefault(section, {})[key] = values[i["key"]]
            catalog.setdefault("english", []).extend(english)
            save(path, catalog)
        save(path, catalog)
        for model, (sent, got) in SPENT.items():
            print(f"{tag}: the run so far: {model} {sent} in, {got} out")
        if left := [i["key"] for i in items if not has_item(catalog, i)]:
            print(f"{tag}: {len(left)} got no usable translation; run again")
    return 0


def missing(tags: list[str], texts: list[lang.Text]) -> int:
    items = items_of(texts)
    bad = 0
    for item in items:
        if item["one"] and item["plain"]:
            bad = 1
            print(f"code: {item['key']!r} is used both as plural (tn) and plain (t): use tn everywhere")
    for tag in tags:
        catalog = load(lang.LANG / f"{tag}.json")
        gaps: list[str] = []
        for item in items:
            if item["key"] in catalog.get("english", []):
                continue
            want_dict = bool(item["one"])
            for section, key in sections_of(item):
                val = catalog.get(section, {}).get(key)
                if val is None or isinstance(val, dict) != want_dict:
                    gaps.append(f"{section}:{key}")
        for key in catalog.get("english", []):
            print(f"{tag}: stays English: {key!r}")
        if gaps:
            bad = 1
            print(f"{tag}: {len(gaps)} missing, such as {min(gaps)!r}")
    return bad


def glossary(tags: list[str], draft: str, check: str) -> int:
    """Fill the glossary's words for a language: one model proposes, another family checks."""
    g = json.loads(GLOSSARY.read_text(encoding="utf-8"))
    words = listing("words", word={"type": "string"}, why={"type": "string"})
    terms = list(g["terms"])
    for tag in tags:
        ask = [{"id": n, "term": t, "means": g["terms"][t]["means"]} for n, t in enumerate(terms)]
        system = "\n".join([ABOUT, f"You fix the words for {TAGS[tag][0]} ({tag}). {g['styles'].get(tag, '')}", "Kept in English: " + ", ".join(g["keep"]) + ".",
                            "Each term gets ONE word or short phrase, the one developer tools in this language use. Two different states never get the same word."])
        got, first = llm(draft, system, json.dumps(ask, ensure_ascii=False, indent=1), words)
        chosen = {a["id"]: a["word"] for a in got["words"] if a.get("word")}
        got, check = other_family(check, first, system + "\nAnother model proposed `word`. Return ONLY the ids you would change, with your word and why in English.",
                                  json.dumps([{**a, "word": chosen.get(a["id"], "")} for a in ask], ensure_ascii=False, indent=1), words)
        for a in got["words"]:
            if a.get("word") and a["word"] != chosen.get(a["id"]):
                print(f"  {terms[a['id']]}: {chosen.get(a['id'])!r} → {a['word']!r} ({a.get('why', '')})")
                chosen[a["id"]] = a["word"]
        for n, term in enumerate(terms):
            if n in chosen:
                g["terms"][term][tag] = chosen[n]
        GLOSSARY.write_text(json.dumps(g, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")
        same: dict[str, list[str]] = {}
        for term in terms:
            same.setdefault(g["terms"][term].get(tag, "").lower(), []).append(term)
        for word, group in same.items():
            if word and len(group) > 1:
                print(f"  {tag}: {', '.join(group)} share {word!r}: give each its own word in {GLOSSARY.name}")
    return 0
