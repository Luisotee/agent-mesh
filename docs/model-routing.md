# Models and effort

As of: 2026-12-18

How agent-mesh picks a model and effort for each job, and the quota rules behind it. This replaces the 2026-12-11 routing research note and the 2026-12-11 effort note.

Two kinds of content, marked where it matters:
- **Shipped** — what the daemon does now. The source of truth is the signed feed `daemon/internal/settings/defaults/chains.json` (serial 27, 2026-12-17) and the daemon code.
- **Design direction** — from Neon's 2026-12-15 research (the user's Gemini session). The working-note copies used here are local to this host/run (`~/.local/state/agent-mesh-daemon/runs/rfkmp46/tasks/docs-src/`, not in the repo). It informs defaults and future work; it is not all implemented as described.

When this page and Neon disagree, the feed and the user's decisions win.

## How picks work (shipped)

The daemon ranks models from a catalog; it does not rely on hand-written per-role chains.

- **Catalog engine** (serial 15). `daemon/internal/settings/defaults/chains.json` carries a `models` catalog (per model: family, `fit` cells with `rating` and `effort` per job, `as_of: 2026-12-15`) and `settings` that drive selection. Chain defaults are empty (`tiers.*.model`, `roles.*.model`, `roles.*.kinds`, `leads.chain`, `review.reviewers.*`, `review.relay`, `review.security.chain`) so they are computed from the catalog; the exception is Copilot, which keeps its generic `["auto"]` model pins (serial 16, no Copilot route to rank). A value a user sets on a host is a pin and always wins. `models.efforts` is empty in favour of the catalog cells (a host pin still wins). `min_version` is raised so a daemon that cannot compute an emptied chain never takes this feed.
- **Order and filters.** After fit, a pool in its final hours, and free-first (`routing.free_first`: `build`, `build_ui`, `review`, `lookup`, `understand`, `judge_classify`, `judge_rubric`), candidates rank by **cost** (serial 31, "Cost" below). `routing.narrow_first` is empty since serial 31 (breadth is a host's pin), and `routing.order` ranks equal costs per job and size (`build.light`, `build.mid`, `build.strong`, `plan`, `review.*`, `research.*`, `lookup`, `understand.*`, `lead`, `build_ui.*`).
- **Pace.** A second axis beside the mode (`mesh mode --pace patient|frugal|normal|urgent`, `pace`, `pace.projects`): `urgent` sorts paid models by their measured time to finish this kind of job (busy time of past tasks, scaled by how fast the model runs now; `pace.urgent.families` orders a model with too little data) ahead of every other key at the same fit, and local and free models after every paid one; `patient` ranks a local model first and then a free one on every kind (where the catalog rates them fit for the job; after any pool in its final hours, which ranks first at every pace) and, in the pick walk, waits for a busy local slot or a free reset (`pace.patient.max_wait` caps the reset wait) instead of going paid; `frugal` ranks the same way and never waits: a busy local engine or a free quota at its limit is skipped and the pick goes on (`pace.patient.max_wait` does not apply); `normal` takes the catalog's cost ranking as it comes, except that a free OpenCode model is passed over while a patient or frugal run is active on the same OpenCode account. None lowers a job's level. When runs of different paces want the same local slot, the patient run gets it first: a patient spawn refused for a busy local engine (or a patient agent waiting to move) keeps that slot reserved for 30 minutes, a frugal or normal pick passes over the local entry meanwhile (the spawn note and `mesh route` say so), an idle agent of another pace does not hold a slot against a patient run and is moved to the next entry of its chain when the engine is over its slots, and a working agent is never moved. With no patient run waiting, nothing is held back.
- **Acceptance.** A pick must pass `models.avoid` / `models.training` (against `models.facts`) and the repo's free-model rule; a named model that fails is refused with the reason, a default pick skips it. A missing CLI is skipped with a notice, never a hard block (the user must never be locked out for lacking a CLI, plan or login).
- **A lead.** `leads.chain` is empty in the feed, so a new run's lead is the catalog-ranked pick for the `lead` job (strong, at its entry's effort in every mode; budget never shapes a lead). A named chain, when set, is walked in order and a stamped lead auto-moves to the next usable entry at its pool's limit or reserve (under `limits.auto` `switch`), never mid-turn, never back automatically.

## Cost (shipped, serial 31)

The user's rule (2026-12-18): every job goes to the cheapest model good enough for it, counted in the money of the plan the model runs on; among models of similar cost, the better one. One rule for every CLI and plan.

`cost = plan money × (1 + days of the plan the task eats ÷ routing.bite_days) × expiry discount`

- **One task** is 0.25M input, 0.03M output and 10M cache-read tokens (`tokens-2026-12.md`, rounded), at the route's list price (`price` in the feed, with its source and date; OpenCode Go's live catalog for Go models).
- **Plan money.** OpenCode Go: fee × list ÷ the model's monthly limit for the host's tier (read live). A subscription: list ÷ its worth in multiples of its fee (`plans.<cli>.covers`, else the variant's pool or plan figure, else 30, shown as "assumed": no vendor publishes one, and the figures found, 20-45×, and this host's own measurement are consistent with it). Pay per use (no plan, a variant's `pay_per_use` such as Fable on Claude Pro or the Claude API, a route's `pay_per_use`, OpenCode Zen): list price. Free and local: 0.
- **Which plan.** `plans.<cli>.id`, else (Grok Build) the variant named by its meter's plan (`Free` → `free`), else the feed variant marked `fallback` when the CLI's meter has a reading, else pay per use.
- **Free plan with a metered pool (serial 32).** A variant with `free: true` (Grok Build Free, agy's free plan) has no fee: a route it covers, not pay per use, costs 0 and ranks as free (free-first kinds, patient and frugal paces). Its pool is still read: the reserve (`quota_stop_weekly`) and the holds still stop a spent pool, which a plain free model (`planFree`) never is.
- **Bite.** Days eaten = 30 × plan money ÷ fee: a task that eats a day of the plan counts double at the default `routing.bite_days` of one day (0: off). Pay per use and free eat none. So a dear model on a small plan can cost more than paying cash for it (GLM-5.4 on Go, $14.70 against $3.08 on a key): spending $3 to keep a fifth of a month is the trade.
- **Expiry discount.** Per long window (never a five-hour one), min(1, share of time left ÷ share of quota left)²; the route takes the largest, so quota counts as expiring only when no other window (Go's week inside its month, Claude's per-model weeks) stops it being spent. A reading older than `usage.fresh_for` (6 hours) gives 1, and the meter is refreshed in the background. Never above 1.
- **Final hours.** A long window within the later of `usage.reset_soon_window` (2 h) and `usage.reset_soon_share` (5%) of its reset, with `usage.reset_soon_unused` (25%) unused, a fresh reading and no other long window ahead of its pace, ranks first at every pace (ahead of free and local), the strongest fitting model first, then the larger loss.
- **Order.** Balanced: cost ÷ `routing.level_worth` (150 = 1.5) per rating level above the job. Economy: cost, then the exact level. Quality and strength jobs: the stronger rating, then cost. The lead: its curated order, never cost. `Tight` is gone: the reserve and the holds stop a spent pool.
- **Held entries.** The CLI choice and the executor's walk skip a model held on every account, so one CLI's weak fallback never comes before another CLI's top model; a review slot (also security and relay) whose `kind:model` entry is held tries that CLI's next entry at least as strong for review before the next CLI.
- **Not yet:** a measured worth per plan (a `mesh usage --plans` report the user applies), Fable's own half-week cap on Max and Ultra (it costs as the rest of the week), and per-CLI task shapes (one shape understates OpenCode, about 3×).

## Current per-work defaults (shipped order, serial 33)

The ranked order below is `routing.order` from the feed. Effort comes from the catalog `fit` cell for that model and job (per-size where the cell gives a size map). Five feed decisions apply on top of the catalog:

- Serial 20 (2026-12-16): Muse Ember 1.1's free Go entry ended (Meta's free window closed 2026-12-15 PT). The Go-route facts entry was dropped and the security-chain fallback names the Console free id; the Console free entry (`opencode/muse-ember-1.1-free`) remains in the catalog and in `routing.order`. Seaglass Alpha left the Console's free models, so `routing.order` dropped it.
- Serial 21 (2026-12-16, user's decision): **Opus runs at `high`, not `xhigh`, for plan, build, build_ui and research.** xhigh costs about 70% more for about 2 points; it is kept only for a retry after high fails. The catalog's Opus cells reflect this for build/build_ui/research/review (`high`) and for plan per size (`light`/`strong` `high`, `mid` `medium`); lead/lookup/understand are `medium`.
- Serial 22 (2026-12-16, user's rule: token efficiency first, "not 2% better PRs for 50% higher pricing"): **no catalog cell above `high`**, except Fable review at `max`. Every other `xhigh`/`max` cell is now `high` ("Effort rules" below has the per-model table).
- Serial 23 (2026-12-17): **narrow models first for askers.** `routing.narrow_first` first listed `lookup` and `understand`: the model fitting the fewest other kinds ranked first among otherwise-equal fitting models, so narrow free models (iceman) were askers' first pick and broad models (DeepSeek free and Go, Hydrogen) kept their quota for work only they can do. `routing.order`'s lookup and understand rows were reordered to match. (Serial 24 extends the default to every kind.)
- Serial 24 (2026-12-17, lead's scope decision): **narrow models first for every job.** `routing.narrow_first` now lists all eight catalog kinds, so every job ranks the fewest-kinds fitting model first after fit, pool state, free-first and the mode's band. No kind is excepted: the fitting rating still gates, and strength jobs consider only their top-rated models, so for an Anthropic author strong review picks GPT-6.2 Sol (breadth 21, another family) then Sonnet (20) before the breadth-24 models (with no author family named, Sonnet then Sol), and plan, strong build and strong research pick GPT-6.2 Sol before the breadth-24 models; mid jobs prefer their narrowest fitting mid/strong models (for example review mid's narrow free picks, then GLM-5.3 Flash, before Sonnet). Lead is unchanged today because no strong lead model is narrower than breadth 24. If a narrow model proves weak at a kind, lower its catalog rating rather than except the kind. Cost is deliberately not a per-model price key: a model's cost is its plan/pool (free cap, Go cheap line, Claude Max quota, API billing), `poolRank` already ranks surplus, local, free-first-free and tight pools before breadth, and cross-vendor prices would mix subscriptions, credits and allowances. The residual trade-off is real: inside equal Normal paid pools, a narrower model can rank ahead of a broader one that is cheaper per token; a host that wants price or `routing.order` to win pins `routing.narrow_first` (drop that kind, or `[]` for every kind), because `routing.order` alone sits after breadth. Iceman's note now says "narrow free model (breadth 3): first where it fits (lookup, light build/understand); fallback elsewhere." The serial-24 note wording was corrected for the strong-review ordering and re-signed as serial 25; no defaults changed.
- Serial 33 (2026-12-19): **Gemini Helium** (Hydrogen's successor, same list price, ahead on Google's own benchmarks) is in the catalog with Hydrogen's ratings (vendor/inference evidence; re-rate from `mesh ratings`), in every agy plan's Gemini pool and ahead of Hydrogen in every `routing.order` list that names it, so it wins the ties; Hydrogen stays as the fallback.
- Serial 32 (2026-12-19): **Grok Build Free and the other fee-less plans are free to the ranking.** `plans.cursor.free` and `plans.agy.free` carry `free: true` (a covered route costs 0 and ranks as free; its pool's reserve and holds still stop it); `plans.cursor.free` and `plans.opencode.free` may build (the catalog's fit decides); Grok's pay-per-use third-party routes stay named only, and their skip reason says pay-as-you-go is off on the account. Grok's plan comes from its meter when the host names none.
- Serial 27 (2026-12-17): **four judge kinds** (`judge_classify`, `judge_rubric`, `judge_ui`, `judge_app`), rated for every model (see "Judge kinds"); `routing.free_first` gains `judge_classify` and `judge_rubric`, `routing.narrow_first` all four; breadth counts the eight kinds of work only, so no build or review pick changes.
- Serial 26 (2026-12-17): **Qwen4-35B-A3B is in the signed catalog** (`qwen4-35b-a3b`, family `qwen`) as a local model. Its `routes.local.id` is the id its engine serves, which expands to `local/qwen4-35b-a3b` on OpenCode, Claude Code and Codex; its fit cells are the 2026-12-16 host pin's, with `plan` at `high` per serial 22 (the pin's `xhigh` stays a named retry). The feed carries no address or server details: each host's `local.engines` entry holds those and must serve exactly that id; an engine serving another id stays host config or a pin, and a host with no engine serving it skips the model with a note.

| Work | Order (first → fallback) | Effort note |
|---|---|---|
| lead | opus → neon → sonnet | opus medium, neon high, sonnet high |
| plan (mid) | neon → opus → sonnet | neon medium; opus medium (serial 21); sonnet high |
| plan (strong) | opus → neon → fable | opus high (serial 21); neon high; fable high |
| build (light) | deepseek-v4.1-flash-free → muse-ember-1.1-free → big-pickle → hy4-flash-free → iceman | free-first; catalog cell effort per model |
| build (mid) | deepseek-v4.1-flash-free → muse-ember-1.1-free → deepseek-v4.1-flash → helium → hydrogen → iceman | free-first, then paid DeepSeek Flash, then Helium and Hydrogen |
| build (strong) | opus → neon → fable | opus high (serial 21) |
| build_ui (mid) | deepseek-v4.1-flash-free → helium → hydrogen → sonnet → iceman | free-first; `models.prefer` breaks exact ties toward anthropic |
| build_ui (strong) | opus → sonnet → neon | opus high (serial 21); sonnet high (serial 22) |
| review (light) | deepseek-v4.1-flash-free → muse-ember-1.1-free → hy4-flash-free → helium → hydrogen → iceman | free-first |
| review (mid) | deepseek-v4.1-flash-free → neon → sonnet → iceman | free-first |
| review (strong) | neon → opus → carbon | neon/opus high |
| research (mid) | helium → hydrogen → deepseek-v4.1-flash → sonnet | helium/hydrogen/deepseek per catalog |
| research (strong) | neon → opus → carbon | opus high (serial 21) |
| lookup | iceman → mimo-v2.6-flash-free → hy4-flash-free → deepseek-v4.1-flash-free → helium → hydrogen | free-first; routing.order from serial 23; narrow-first (serial 24) ranks fitting narrow models first |
| understand (mid) | iceman → hy4-flash-free → deepseek-v4.1-flash-free → helium → hydrogen | free-first; routing.order from serial 23; narrow-first (serial 24) ranks fitting narrow models first |

This table is `routing.order`, not the complete ranked result: since serial 31 cost ranks before it ("Cost"), and from serial 24 to 30 breadth (`routing.narrow_first`) did, so a narrower fitting model not in a row can come ahead of its listed models (for example GPT-6.2 Sol before the breadth-24 models on plan, strong build and strong research, and on strong review Sol as another family then Sonnet before them). For the exact, current numbers, read `chains.json` and run `mesh route --job <kind>`.

## Judge kinds (shipped, serial 27)

A judge is a fresh read-only agent asked for a verdict on material it is given: `mesh ask --repo <path> --question judge_<kind> [--author <agent|cli:model>] --body "…"`. It runs on the catalog's pick for its kind (`mesh route --job judge_<kind>` previews it), and a model of another family than `--author`'s (default: the caller) comes first among the models that fit as well. Nothing else in the mesh calls a judge: PR class and stuck detection are rules, and the lead settles a review dispute.

| Kind | Judges | Default size |
|---|---|---|
| `judge_classify` | a fast label from explicit rules (is this allowed, which project is this about) | light; the recording's project pick ranks on it, unless a `roles.asker.<cli>.model` is pinned |
| `judge_rubric` | rubric scores per dimension, or a pairwise A/B (judged in both orders) | mid |
| `judge_ui` | given screenshots or a short video (it does not run the app) | mid |
| `judge_app` | one agent that uses the app or site itself and judges as it goes | mid |

The ratings are Neon's 2026-12-17 grading (published ratings are the baseline; our own runs may move one by a level), with the local Qwen4-35B-A3B set from the user's own runs: mid on `judge_classify` and `judge_rubric` (low effort, no score offset: against an Opus judge it scored within a point 97% of the time, and the lenient one was Gemini 3 Flash) and `judge_app`, light on `judge_ui`. Cells follow the effort rule below: none above `high`. `judge_verify` (is a review finding real) was graded too and is not a kind: the lead settles review disputes. `models.efforts` may name the four kinds like any job.

## Effort rules (shipped)

- Effort is per (model, job), carried by the catalog `fit` cell (and per size where the cell is a map). A host `models.efforts` pin wins over the catalog; the feed ships it empty.
- **Opus (serial 21, user's decision):** `high` for build, build_ui and research; for plan `high` on light/strong and `medium` on mid (see the table); `medium` for lead/lookup/understand. `xhigh` is not a default — only for a retry after high fails.
- **Nothing above `high` by default (serial 22, user's rule).** An effort above `high` stays only where the extra quality is large next to the extra tokens and time; `xhigh`/`max` are a named retry after `high` fails, never a default. The one cell kept above `high` is **Fable review at `max`**: Bug Hunt Bench 58/105 at `max` against 49 at `xhigh` (+18%), on the job where a missed bug costs most. Claude `max` is otherwise never a default (weekly pool).
- **OpenCode Go models:** Claude Code sends `--effort` as `output_config.effort` and Go accepts low/medium/high/xhigh/max, but the visible effect is only low versus medium and above, and xhigh has produced 400 errors (#68551). DeepSeek's paper reports effort 60–80 recovers most accuracy at under half the tokens. So `high` is the ceiling for every Go model; `medium` and `high` cost the same there, which is why `high` cells for lookup/understand on Go models are left as they are.

What serial 22 lowered (old → `high`; evidence in one line):

| Model | Jobs | Old | Evidence |
|---|---|---|---|
| DeepSeek V4.1 Flash (Go) | build, build_ui, plan, research, lead | `max` | User's decision; Go shows no gain above medium; DeepSeek's paper: most accuracy at under half the tokens |
| DeepSeek V4.1 Flash free | build/build_ui (mid, strong), plan, research, lead | `max` | User's decision; the free route only offers low/high (`models.facts`), so `max` already ran as `high` |
| Fable | build, build_ui | `xhigh` | User's decision; FrontierCode 2.0: Fable high 45.3% ($6.72) vs xhigh 49.1% ($14.19), +8% for 2.1x cost |
| Sonnet | research, build_ui (light, strong) | `xhigh` | User's decision; medium→high is Sonnet's big step (+10 AA); above high its verbosity explodes (max ~200K output tokens/task) |
| Neon | build_ui | `xhigh` | high→xhigh +1–2 AA points (60→62) for 2.3x output tokens and 1.7x cost |
| Grok 4.7 | build, build_ui, plan | `xhigh` | Grok 4.6 in Grok Build: high 89.9% → xhigh 92.8% on VulcanBench (+3%); no Grok 4.7 sweep; default is high |
| GPT-6.2 Sol | build, build_ui, research, review | `max` | AA: medium 52 ($0.41) → max 57 ($1.01), +10% for 2.5x; Qodo review flat medium→xhigh (48.7→48.4 F1) on GPT-6 Sol |
| GPT-6.3 Astra | build_ui | `max` | Medium already scores 57 AA; the max WebDev #1 is an AutoEval label; OpenAI advises low/medium first |
| GPT-6.1 Terra | build_ui | `max` | Terra max (51 AA, $0.96) is beaten by Sol medium (52, $0.41): escalate the model, not the effort |
| GPT-6 Luna | build, build_ui, plan, research, lead | `max` | Rated light even at max; a larger model at lower effort beats a small one at max |
| Haiku | build | `xhigh` | No effort sweep; rated mid; same larger-model-at-lower-effort rule |
| Kimi K3.1 Pro (Go, named only) | every job but lookup | `max` | Go route: no gain above medium, xhigh 400-errors; its strong review rating needs no `max` on Go |
| GLM-5.3, GLM-5.3 Flash, GLM-5.4, MiniMax M4 (Go) | build, build_ui, plan, research, lead (no lead cell for GLM-5.3 Flash) | `max` | Go route: no gain above medium; no effort sweep published |
| Qwen4 Max (Go) | build, build_ui, plan, research | `xhigh` | Go route: no gain above medium, xhigh 400-errors |
| Muse Ember 1.1 free | build (mid, strong), build_ui, plan, research, review | `max` | No effort sweep; already lowered off max in `models.efforts` (serial 9) for wasting tokens |

Unchanged: tiers, roles, `review.level.*`, `review.self_level.*`, `review.effort.relay` and the mode effort steps are all at or below `high` already. A local model is catalogued in the feed by its `routes.local` served id and fit, with no address (host `local.engines` holds the server and its metadata); a host may add or override a local model in `models.pins` with its own fit efforts, and hosts without an engine serving that id skip it with a note.
- **Budget mode:** shapes worker picks (band and effort), never a lead. A lead runs at its entry's own effort in every mode.

## Quota mechanics (shipped facts)

- **Claude Max (weekly pool).** Output and thinking tokens count about 4-7x an input token against the plan quota; cache reads count about 0; Opus counts about 0.6x the quota of the same tokens on Sonnet [Measured]. The weekly window is the binding limit on a heavy week, not the 5-hour window [Inference].
- **Effort growth.** Efforts above `high` grow tokens and time much faster than scores on every vendor [Measured]. That is the basis of the Opus-high decision and of keeping Claude `max` out of defaults.
- **OpenCode Go (pay-per-use, added credit).** The Go window follows the request token count [Vendor-stated]. DeepSeek V4.1 Flash is about $0.10/$0.40 per 1M input/output at the Go routes (`/chat/completions` or `/responses`); cache reads are cheaper than Claude's [Vendor-stated]. It is the execution workhorse, not the plan default.
- **Google AI Pro / Antigravity (shared weekly pool).** The prompt counts, not the thinking or tool-call loop [Measured]. Carbon costs 3x Pro quota per request (Dec 1, 2026) and is only the last fallback in `research.strong` (not in other default chains); Argon left personal Antigravity on 2026-11-30 [Measured].
- **Free OpenCode models.** Every free OpenCode model has a daily request cap (serial 11 note). DeepSeek V4.1 Flash free spills past 150K input; haiku-5.5 is kept under 100K only (Neon's 2026-12-15 note). Free entries catalogued in the feed include deepseek-v4.1-flash-free, hy4-flash-free, mimo-v2.6-flash-free, muse-ember-1.1-free, big-pickle, subq-savant-1.4-free, iceman and others marked in the catalog; Nemotron 3.5 is unsuitable in every kind.
- **DeepSeek peak hours (Neon, 2026-12-15, official per the note).** 01:00-04:00 and 06:00-10:00 UTC Mon-Fri (22:00-01:00 BRT Sun-Thu and 03:00-07:00 BRT Mon-Fri). Peak doubles Go allowance burn; the free DeepSeek is $0 at all hours. During peak: keep the free chain; Go spill goes to agy Hydrogen or holds batch work until 07:00 BRT.

## Reviews (shipped)

- **Classification** (serials 17–19). The daemon classes every PR head from its diff (`review.class.trivial`, `review.class.security`, `review.class.risky`, `review.class.paths` in the feed). A trivial-classed PR is self-reviewed only (an outside round of it is refused). Security and risky classes stack on top of the diff result. `daemon/share/**` is pinned standard and never trivial; rules files (`**/CLAUDE.md`, `**/AGENTS.md`, `**/GEMINI.md`, `**/.claude/**`) and `**/SECURITY.md` are pinned (standard / security) in `review.class.paths`. Generated code (`daemon/gen/**`, `desktop/src/gen/**`, `android/app/src/gen/**`, `**/*.gen.go`) never counts as trivial and its content is scanned. A lockfile change is never trivial. `--security` from a worker is ignored; only a lead or the user can force security on top of the diff class.
- **Who reviews.** Every PR gets one outside reviewer by default (empty `review.reviewers.*` = catalog-ranked at the routine tier). Another family than the author's wins only at equal or greater review strength, capped at the job's band (the catalog's review rating: strong for the security pass and strong-tier rounds, mid for routine rounds; a model the catalog does not rate counts as the band it sits in, so a missing rating never lets a later entry jump an earlier one): a weaker cross-family pick never displaces a stronger author-family pick on a fresh session, and in a slot a weaker other-family entry never displaces a deferred author-family one. The round's own rule (`taken`: one reviewer per family) stays hard, and the security pass prefers a family neither the author's nor the round's, at the first usable entry's strength or above. A large PR in a mode whose `mode.<m>.reviewers_large` is 2 (quality) gets two reviewers of two families. A risky PR gets a relay of reviewers, not two at once. A picked reviewer that cannot start is replaced by the next ranked candidate of another family in the same round; a named reviewer is never replaced.
  - **Evidence (Neon deep research, 2026-12).** In a single pass, another family's reviewer helps only when it is near parity — roughly 5–12 pp of recall (Greptile, GitHub ReviewBench), and a weaker cross-family reviewer hurts (Xiang 2026: −8.6 pp at a 19.8 pp gap); a fresh session of the same strong model recovers most of the same-family benefit.
  - **Second pass.** Another family adds +5–14 pp as a verified second pass atop a fresh same-family pass (Song 2026, GitHub); a third family adds about +1 pp.
- **Opus review effort.** `high` (catalog cell), not `xhigh` by default (serial 21).

## Checking ratings (shipped)

Since cost decides among fitting models, a rating that is wrong sends work to the wrong model. `mesh ratings` (`daemon/internal/daemon/ratings.go`) shows, per CLI, model, job and level over 30 days, how each model's work went here: its PRs' review results (agreed blocking findings per PR, fix rounds) credited to the model the worker ran when the round started, its own reviews' agreed share, and incidents (a lead or the user moved it to a higher-rated model, a `failed` report that is not a limit, login, CLI, tool or network failure, a PR closed unmerged, an overruled decline). Each cell is compared with the same job and level's other models (median, shrunk toward by size), and gets an advisory call: `look`, `worse than peers`, `better than peers`, `too few` (under 10 PRs or reviews) or `keep`.

- **What it can't see.** A model rated too low gets no work, so it never shows; reviewer recall (bugs missed) is not measured; most verdicts are the PR author's own; levels stand in for task difficulty only roughly. A disputed rating is settled by a **paired calibration** (the same merged tasks on both models, judged blind with `judge_rubric`), run only on the user's go (ORCHESTRATE.md, "Ratings").
- **Who acts.** The lead (weekly, or when work looks off): a host `models.pins` cell with evidence `mesh` at once, a `mesh decision`, an info line to the user. For everyone, the maintainers' host folds pins into the feed with `mesh defaults propose`; a feed cell with evidence `mesh` needs a `min_version` that knows the tag.
- **Shared evidence (on by default).** One host sees too little for most cells. While `ratings.share` is on (the default; install and the setup agent say so, and `false` or `DO_NOT_TRACK` turns it off), the daemon sends the last 30 days' counts per signed-catalog model, CLI, job and level, with the signed rating of each cell and nothing else, anonymously to the maintainers' collector once a week (`ratings_share.go`, `daemon/packaging/ratings-collector`); `mesh ratings share` shows the exact payload, `--send` sends it now within the same weekly budget. A host's first share waits a day after a one-time notice tells the user. The collector is unauthenticated, so its data is untrusted: the maintainers weigh it against their own hosts' `mesh ratings` and the catalog's evidence, and never change a rating on shared evidence alone.
- **No automatic re-rating.** Samples are thin and confounded (routing picks who gets which job), so the calls are advice; a bandit or trial engine was considered and rejected (the compaction trials were retired in 9 days, and none of the peer orchestrators grades models from outcomes).

## Modes (shipped)

One mode per run, project and host: `economy`, `balanced` (the default) or `quality` (the old `standard`/`budget` names still read as `balanced`/`economy`). The mode shapes default picks (band and effort) and review depth; it is shown to the lead in its brief. Budget/economy never changes a lead's effort.

## Design direction (Neon 2026-12-15, not shipped as a whole)

Neon proposed a fuller routing scheme, designed from first principles (the session could not fetch the repo's ORCHESTRATE/chains/schema at the time). Useful pieces to keep in mind; none of these is the daemon's current implementation unless noted above.

- **Model axes.** Rate each model on four orthogonal axes (planning/reasoning, coding/execution, long-context synthesis, security auditing, 0–4) plus hard specs (effective context, tool use, vision, structured output), responsiveness (fast/medium/slow), affinities, and per-effort profiles. Cost class lives in pools/plans, not on the model.
- **Jobs.** A task is a job (lead, plan, implement, small_fix, ask, research, review variants) with complexity, estimated input, domains, and excluded families. Matching is lexicographic: maximizing jobs (plan, security/deep review, quality lead, stuck rescue) keep only the top score on the primary axis; satisficing jobs (implement, small_fix, ask, routine research, sanity, fix_check) prefer a right-sized band, not the global maximum.
- **Modes as schedules.** economy / balanced / quality select the band and effort per job; "free-only" and "zero-retention" are orthogonal guardrails, not modes. A runtime scheduler would also factor live pool use, time to reset, and time-of-day pricing.
- **Review taxonomy.** Six review kinds by reversibility and blast radius (`trivial`, `standard`, `correctness_deep`, `security_deep`, `perf_hotpath`, `migration_data`), with a reversibility/blast-radius matrix picking the kind. This is a design proposal; what shipped is the diff-based class (trivial / security / risky / standard, plus the relay for risky PRs) described above.

## Sources

- Signed feed (source of truth for shipped numbers): `daemon/internal/settings/defaults/chains.json` (serial 26, 2026-12-17).
- Neon's 2026-12-15 research (design direction, trusted per the user's word): `neon-model-ratings.md`, `neon-final-table.md`, `neon-modes-routing.md`, `neon-review-policy.md`, `neon-structure-answer.md` (local working-note copies, not in the repo: `~/.local/state/agent-mesh-daemon/runs/rfkmp46/tasks/docs-src/`).
- Quota/cost measurements: [Cost research](cost-research/README.md), [roles and reviews](cost-research/roles-and-reviews.md), [task size in tokens](cost-research/tokens-2026-12.md).
- Decision record for the hand-off and routing history: [Offloading work from Claude](claude-offload.md), [design notes](design.md).
