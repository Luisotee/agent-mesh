#!/usr/bin/env python3
"""Measures what the mesh's prompts cost in tokens on the OpenCode models we route to, per language.

The Claude Code study (docs/cost-research/README.md, "Language") chose concise English there and left one caveat: "It
may hold on Chinese-built tokenizers (Qwen, DeepSeek), which we don't run". This runs the same kind of test on the
models we do route to: DeepSeek V4.1 Flash on OpenCode Go and the same model's free route.

Method (deterministic, cheap): every run is a fresh session (`opencode run`), so its first model call carries the
model's whole starting context plus the prompt, and no cache reads. `input + cache.write + cache.read` of that first
call is the charged prompt; the baseline (a constant "reply with exactly: PONG" run) comes off it, leaving the
prompt's own tokens — compare the same mesh text in concise English, Chinese (identifiers and commands kept English,
as that study did) and terse English. A separate natural run of the task, per language, records whether the reply
still does the job and how much Chinese it writes unasked (the mesh's reports and plans are read by its parent).

Run by hand, never CI: it runs the real `opencode` headless on the real account (Go quota), in a temp folder, and reads
`opencode.db`. It starts nothing else and touches no live state.

    python3 daemon/scripts/opencode-language-test.py
"""
import json
import os
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import time

HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

TASK = {
    "concise_en": (
        "Task: add a --dry-run flag to cmd/import. Files: cmd/import/main.go and docs/import.md. Parse the flag, skip "
        "the write when it is set, add one test. Reply with exactly three lines: the files you would touch, the one "
        "risk, and the test you would add. No preamble."
    ),
    "zh": (
        "任务：给 cmd/import 增加 --dry-run 标志。文件：cmd/import/main.go 和 docs/import.md。解析该标志，设置时跳过写入，"
        "增加一个测试。只回复三行：你要改的文件、唯一的风险、你要加的测试。不要开场白。"
    ),
    "terse_en": (
        "cmd/import: add --dry-run (parse flag, skip write, one test). Reply 3 lines: files, risk, test. Nothing else."
    ),
}
FORCE = {
    "concise_en": "\n\nFinally reply with exactly: PONG",
    "zh": "\n\n最后只回复：PONG",
    "terse_en": "\n\nFinally reply exactly: PONG",
}
BASELINE = "Reply with exactly: PONG"


def db_path():
    return os.path.join(os.environ.get("HOME", ""), ".local", "share", "opencode", "opencode.db")


def session_calls(directory, since_ms, provider, model):
    """The assistant calls of the sessions in `directory` since since_ms: a list of (input, cache_rw, output)."""
    con = sqlite3.connect(f"file:{db_path()}?mode=ro", uri=True)
    try:
        rows = con.execute(
            "select m.data from message m join session s on s.id = m.session_id "
            "where s.directory = ? and m.time_created >= ? order by m.time_created",
            (directory, since_ms),
        ).fetchall()
    finally:
        con.close()
    out = []
    for (raw,) in rows:
        try:
            m = json.loads(raw)
        except ValueError:
            continue
        if m.get("role") != "assistant" or m.get("providerID") != provider or m.get("modelID") != model:
            continue
        tok = m.get("tokens") or {}
        cache = tok.get("cache") or {}
        out.append(
            (
                int(tok.get("input") or 0),
                int(cache.get("write") or 0) + int(cache.get("read") or 0),
                int(tok.get("output") or 0) + int(tok.get("reasoning") or 0),
            )
        )
    return out


def cjk_ratio(text):
    cjk = sum(1 for c in text if "\u4e00" <= c <= "\u9fff")
    letters = sum(1 for c in text if c.isalpha())
    return cjk / letters if letters else 0.0


def check_task(reply):
    low = reply.lower()
    lines = [ln for ln in reply.splitlines() if ln.strip()]
    # Both languages' word for it: the Chinese reply says 测试, not "test".
    return 2 <= len(lines) <= 6 and "--dry-run" in low and ("test" in low or "测试" in reply)


def run_one(work, model, prompt):
    provider, model_id = model.split("/", 1)
    start = int(time.time() * 1000)
    # OpenCode keys a session's directory off $PWD (checked live: a run with `cwd=` but the parent's PWD records the
    # parent's directory), and the tokens are read per directory, so PWD names the run's folder too.
    env = dict(os.environ, OPENCODE_DISABLE_AUTOUPDATE="1", PWD=work)
    try:
        proc = subprocess.run(
            ["opencode", "run", "-m", model, "--", prompt],
            cwd=work,
            env=env,
            capture_output=True,
            text=True,
            timeout=240,
        )
    except subprocess.TimeoutExpired:
        return None
    calls = []
    for _ in range(10):
        calls = session_calls(work, start, provider, model_id)
        if calls:
            break
        time.sleep(1)
    if not calls:
        return None
    first = calls[0]
    return {"first": sum(first), "input": first[0], "cache": first[1], "out": first[2], "reply": proc.stdout.strip()}


def go_key():
    """The OpenCode Go key from the CLI's own auth store, in memory only (never printed or copied)."""
    path = os.path.join(os.environ.get("HOME", ""), ".local", "share", "opencode", "auth.json")
    with open(path, encoding="utf-8") as f:
        store = json.load(f)
    entry = store.get("opencode-go") or {}
    key = entry.get("key") or ""
    if not key:
        raise SystemExit("no opencode-go key in the CLI's auth store")
    return key


def go_prompt_tokens(key, text):
    """The model's own count of the text's prompt tokens: one chat completion with max_tokens 1, and its usage."""
    import urllib.request

    body = json.dumps(
        {"model": "deepseek-v4.1-flash", "messages": [{"role": "user", "content": text}], "max_tokens": 1}
    ).encode()
    req = urllib.request.Request(
        "https://opencode.ai/inference/go/openai/v1/chat/completions",
        data=body,
        headers={
            "Authorization": "Bearer " + key,
            "Content-Type": "application/json",
            "x-opencode-session": "ses_language_test",
            # The gateway (Cloudflare) refuses a client that names no agent of its own (error 1010).
            "User-Agent": "agent-mesh-language-test/1.0",
        },
    )
    with urllib.request.urlopen(req, timeout=60) as res:
        usage = json.loads(res.read()).get("usage") or {}
    return int(usage.get("prompt_tokens") or 0)


def tokenizer_test():
    """The same mesh texts, counted by the model's tokenizer: the pick rests on these, not on a noisy CLI delta."""
    key = go_key()
    proto = ""
    with open(os.path.join(HERE, "share", "protocol", "PROTOCOL.md"), encoding="utf-8") as f:
        text = f.read()
    i = text.index("## Sending messages")
    proto = text[i : i + 1200]
    doorbell = {
        "concise_en": "\U0001F4EC [mesh] task from lead (m3x): run `mesh inbox`",
        "zh": "\U0001F4EC [mesh] 来自 lead 的任务 (m3x)：运行 `mesh inbox`",
        "terse_en": "\U0001F4EC [mesh] task lead m3x: `mesh inbox`",
    }
    protocol_prose = {
        "concise_en": "Summarise what a `wait` message is for, in exactly two lines.\n\n" + proto,
        "zh": "用恰好两行总结 `wait` 消息的用途。\n\n" + proto,
        "terse_en": "`wait` message: purpose. 2 lines.\n\n" + proto,
    }
    print("| text | concise_en | zh | terse_en |")
    print("|---|---|---|---|")
    for name, by_lang in (("task", TASK), ("doorbell", doorbell), ("protocol", protocol_prose)):
        counts = {lang: go_prompt_tokens(key, by_lang[lang]) for lang in ("concise_en", "zh", "terse_en")}
        print(f"| {name} | {counts['concise_en']} | {counts['zh']} | {counts['terse_en']} |")
        print(f"  {name}: zh vs concise_en {counts['zh'] / counts['concise_en'] - 1:+.0%}", file=sys.stderr)


def main():
    if len(sys.argv) > 1 and sys.argv[1] == "--tokenizer":
        tokenizer_test()
        return
    work = tempfile.mkdtemp(prefix="oc-language-", dir="/var/tmp")
    try:
        os.makedirs(os.path.join(work, "cmd", "import"), exist_ok=True)
        os.makedirs(os.path.join(work, "docs"), exist_ok=True)
        with open(os.path.join(work, "cmd", "import", "main.go"), "w") as f:
            f.write("package main\n\nfunc main() {}\n")
        with open(os.path.join(work, "docs", "import.md"), "w") as f:
            f.write("# import\n")
        subprocess.run(["git", "init", "-q", "."], cwd=work, check=True)
        subprocess.run(["git", "add", "-A"], cwd=work, check=True)
        subprocess.run(
            ["git", "-c", "user.email=a@b", "-c", "user.name=x", "commit", "-qm", "init"], cwd=work, check=True
        )
        models = sys.argv[1:] or ["opencode-go/deepseek-v4.1-flash", "opencode/deepseek-v4.1-flash-free"]
        rows = []
        for model in models:
            base = run_one(work, model, BASELINE)
            if base is None:
                print(f"{model}: the baseline run got no answer", file=sys.stderr)
                continue
            baseline = base["first"]
            print(f"{model}: baseline {baseline} tokens (its starting context)", file=sys.stderr)
            for lang in ("concise_en", "zh", "terse_en"):
                forced = run_one(work, model, TASK[lang] + FORCE[lang])
                if forced is None:
                    print(f"{model} {lang}: the forced run got no answer", file=sys.stderr)
                    continue
                natural = run_one(work, model, TASK[lang])
                if natural is None:
                    print(f"{model} {lang}: the natural run got no answer", file=sys.stderr)
                    continue
                rows.append(
                    {
                        "model": model,
                        "lang": lang,
                        "prompt_tokens": forced["first"] - baseline,
                        "out": forced["out"],
                        "reply_cjk": round(cjk_ratio(natural["reply"]), 2),
                        "ok": check_task(natural["reply"]),
                        "reply": natural["reply"][:200].replace("\n", " | "),
                    }
                )
                r = rows[-1]
                print(
                    f"{model}\t{lang}\tprompt {r['prompt_tokens']}\tout {r['out']}\tcjk {r['reply_cjk']}"
                    f"\tok {r['ok']}",
                    file=sys.stderr,
                )
        print("\n| model | language | prompt tokens | reply tokens | reply CJK | checker |")
        print("|---|---|---|---|---|---|")
        for r in rows:
            print(
                f"| {r['model']} | {r['lang']} | {r['prompt_tokens']} | {r['out']} | {r['reply_cjk']} | "
                f"{'pass' if r['ok'] else 'FAIL'} |"
            )
    finally:
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    main()
