# Languages

The interfaces (the desktop app, the browser client, the Android app, the landing page) speak the device's language when they carry it, and English otherwise. A text a catalog lacks shows in English.

Carried: English and Simplified Chinese, Traditional Chinese, Japanese, Korean, Vietnamese, Indonesian, Brazilian Portuguese, Spanish, French, German, Italian, Dutch, Swedish, Russian, Polish, Ukrainian, Czech, Slovak, Hungarian, Romanian, Bulgarian, Greek and Turkish. Right-to-left languages and Thai are not: our layouts do not mirror yet, and the desktop toolkit cannot wrap Thai.

## Writing a text

The English text is the key, so there is no file of ids to keep and no translation to write in a PR. A changed text is a new key: until it is translated it shows in English.

| | translate here | plural | mark only | draw a marked text |
|---|---|---|---|---|
| Rust (`agent_mesh_client`) | `t!("Settings")` | `tn!("{n} agent", "{n} agents", n)` | `en!("Quiet")` | `lang::tr(word)` |
| TypeScript (`@/lang`) | `t('Settings')` | `tn('{n} agent', '{n} agents', n)` | `en('Quiet')` | `tr(word)` |
| Kotlin (`…android.lang`) | `t("Settings")` | `tn("{n} agent", "{n} agents", n)` | `en("Quiet")` | `tr(word)` |
| Go (`internal/say`) | | `say.N(one, other, n)` | `say.Say("{agent} failed", name)` | |

- **Placeholders are named**: `t!("Held until {day}", day = day)`, `t('Held until {day}', { day })`, `t("Held until {day}", "day" to day)`.
- **A word with two meanings says which**, as a second text: `t!("Open", "state")`, `t('Open', 'state')`, `t("Open", "state")`; a marked one is drawn with it (`tr(word, 'state')`, Rust's `tr_in`). The English stays as it is. Short labels are where this matters ("Open", "Review", "Plan", "Stop", "Run").
- **A sentence is written whole.** Never join translated pieces: another language orders them differently.
- **A word that code compares stays English** (`en`), and is translated where it is drawn (`tr`).
- **What the daemon sends** (a notice's title and body, a setting's label and group) is drawn through `tr`. The daemon writes it with `say`, which gives the same English as before.
- `t` is called where the text is drawn, never stored in a constant made at start-up.
- Text on purpose in English (a command, a name, a key) takes a comment with `lang:ok` on its line or the line above; a file with no visible text at all, `lang:file-ok`.

**Release notes** (`daemon/share/notes/<version>.md`, parts above `<!-- GitHub only -->`) are texts of this catalogs: `scripts/notes.py` builds the newest ten into `shared/notes/notes.json`, which every app carries, and `scripts/lang.py texts` and `translate`/`missing` read them from those files (`notes_texts()` in `scripts/notes.py`). The apps draw each headline, section title and bullet through `tr`, so an untranslated one shows in English. They skip the translate-back comparison, which is for buttons.

**Stays in English:** a notice's body that lists things or is also what an agent is told; what agents read and write, refusals (the app's own sentence before them is translated), the CLI, the protocol, logs, and the daemon's docs. Model and CLI names, commands, settings keys and git's words are not translated in any language.

## What checks it

Each part's `check.sh` runs `scripts/notes.py --check` (the release notes built into the apps are current) and `scripts/lang.py check <part>`: a visible text outside these calls, a call whose text is not written out, a `t` stored once, or a translation that lost a placeholder or gained markup, fails. Files listed in `shared/lang/todo.txt` are only checked for the second and third; the list may only shrink. The check reads text, not meaning: it misses a short lower-case text such as `'checks failing'`, so whoever converts a file reads all of it.

`scripts/lang.py texts [<part>]` prints every marked text. `scripts/lang.py mark <file>…` wraps the plain cases of a web, app or Android file (JSX text and attributes, a `.child("…")`, a `Text("…")`), about one in five; run the part's check and read the rest of the file by hand.

## Catalogs

`shared/lang/<tag>.json`, one for all four: `texts` (English, or `English|context`, to its translation, or to a plural's forms by category, stored under the English plural, `{n} agents wait`) and `patterns` (the same for `en` and `say` templates, which an app matches back against the text it was given; a template with no placeholder goes in `texts`, and a text the daemon cut short matches nothing and shows in English).

Dates and numbers follow the app's language: `Intl` in the browser (`dateLocale`), and in the desktop app `lang::date`, whose table `node app/scripts/gen-dates.mjs` writes from Node's `Intl`.

## Filling them

Models translate; no step waits for a person to read the result. It needs a running agent-mesh (`mesh llm`).

```bash
scripts/lang.py translate all      # what the catalogs lack; --draft and --check pick the models, else the router's chain
scripts/lang.py missing            # what is still lacking; exit 1, and the shipping scripts then refuse
scripts/lang.py glossary <tag>     # the glossary's words for a language
```

`--parts web,site,daemon` (on `translate` and `missing`) limits the run to those parts, release notes included; a scoped `translate` never prunes the other parts' keys.

One model drafts each text from the English, the code around it and the glossary, and a model of another family corrects the draft; a label much longer than its English is asked for shorter. A text that deletes, approves, allows, pays or stops is also translated back and compared: one that still differs after a retry stays in English, listed under `english` in its catalog. `lang.py check`'s rules hold for every answer (placeholders, no markup or link).

With no `--draft`/`--check`, the models come from `mesh route --job understand` at light (draft) and strong (check) tiers, in rank order, keeping only each tier's rating (one of the two is always strong), with the checker's family known from its name before any call. A model that fails is left alone for ten minutes and the next one is tried, so a busy model delays a language, never the run; nothing unchecked is written. One call waits at most 5 minutes for a cloud model and 10 for a local one, and `--minutes` caps it further at the time left, so a hung model cannot outlive the run. `translate` saves each catalog after every batch and exits 0 when complete, 3 when a language is left (no usable pair or no usable translation), and 4 when `--minutes` runs out; on 3 or 4 it prints the incomplete tags in one line, and running it again translates only what is left. Run it as the release lead (a root) or on the host (a device): some one-shot CLIs are refused to workers, so a worker's run still works but with fewer models.

**When translations run.** A PR carries English only. Translations are filled only when something ships, and both shipping scripts refuse to ship while a text they publish is missing — no bypass, and nobody has to remember:

- preparing a release, in the release PR beside the version bump and the release notes (`docs/releases.md`): `scripts/lang.py translate all`, then commit; `scripts/release.sh` (a signed build) checks every part.
- before a standalone hosted deploy (`scripts/deploy-pages.sh`): `scripts/lang.py translate all --parts web,site,daemon`, then commit; the script checks those parts (release notes included), so an unreleased app or Android string cannot block a page fix.

Until the next release, a checkout installed from `main` shows a new text in English.

`shared/lang/glossary.json` holds the words that are never translated and one word a language for each of the mesh's own terms and states. A better wording of a text goes in `shared/lang/fixed/<tag>.json`, in a catalog's shape, and `scripts/lang.py fixed` copies it into the catalog (the check asks for it): it wins over the models, and no run overwrites it.

## The website

English is at `/`, every other language under its tag (`/de/`, `/pt-br/`), each with its own `privacy`; a translated privacy page says the English one counts. The English addresses send a visitor on to the browser's language, or to the one picked in the header's menu. `site/README.md` says how they are built.

## Choosing a language

A device speaks its system's language when the app carries it, else English; one that reads English before anything else stays in English. The user can pick another, **kept on the device, not on a host**: `LANGUAGES` and the chooser are in each loader (`chooseLanguage` in `web/src/lang.ts`, which reloads the page, and `lang/Lang.kt`, the system's per-app language on Android 13 and later; `lang::choose` in Rust).

