# Models and effort

As of: 2026-12-16

How agent-mesh picks a model and effort for each job, and the quota rules behind it. This replaces the 2026-12-11 routing research note and the 2026-12-11 effort note.

Two kinds of content, marked where it matters:
- **Shipped** — what the daemon does now. The source of truth is the signed feed `daemon/internal/settings/defaults/chains.json` (serial 21, 2026-12-16) and the daemon code.
- **Design direction** — from Neon's 2026-12-15 research (the user's Gemini session). The working-note copies used here are local to this host/run (`~/.local/state/agent-mesh-daemon/runs/rfkmp46/tasks/docs-src/`, not in the repo). It informs defaults and future work; it is not all implemented as described.

When this page and Neon disagree, the feed and the user's decisions win.

## How picks work (shipped)

The daemon ranks models from a catalog; it does not rely on hand-written per-role chains.

- **Catalog engine** (serial 15). `daemon/internal/settings/defaults/chains.json` carries a `models` catalog (per model: family, `fit` cells with `rating` and `effort` per job, `as_of: 2026-12-15`) and `settings` that drive selection. Chain defaults are empty (`tiers.*.model`, `roles.*.model`, `roles.*.kinds`, `leads.chain`, `review.reviewers.*`, `review.relay`, `review.security.chain`) so they are computed from the catalog; the exception is Copilot, which keeps its generic `["auto"]` model pins (serial 16, no Copilot route to rank). A value a user sets on a host is a pin and always wins. `models.efforts` is empty in favour of the catalog cells (a host pin still wins). `min_version` is raised so a daemon that cannot compute an emptied chain never takes this feed.
- **Order and filters.** `routing.order` ranks candidates per job and size (`build.light`, `build.mid`, `build.strong`, `plan`, `review.*`, `research.*`, `lookup`, `understand.*`, `lead`, `build_ui.*`). `routing.free_first` lists jobs where a free model is tried first: `build`, `build_ui`, `review`, `lookup`, `understand`. `models.prefer` biases a job toward a family (`build_ui` prefers `anthropic`). `opencode.go_models` is `["*"]` (every priced Go model at or below the cheap line; never a dearer Go model) and `opencode.go_cheap` is `opencode-go/deepseek-v4.1-flash`, `opencode-go/muse-spark-1.3-contributor`.
- **Acceptance.** A pick must pass `models.avoid` / `models.training` (against `models.facts`) and the repo's free-model rule; a named model that fails is refused with the reason, a default pick skips it. A missing CLI is skipped with a notice, never a hard block (the user must never be locked out for lacking a CLI, plan or login).
- **A lead.** `leads.chain` is empty in the feed, so a new run's lead is the catalog-ranked pick for the `lead` job (strong, at its entry's effort in every mode; budget never shapes a lead). A named chain, when set, is walked in order and a stamped lead auto-moves to the next usable entry at its pool's limit or reserve (under `limits.auto` `switch`), never mid-turn, never back automatically.

## Current per-work defaults (shipped order, serial 21)

The ranked order below is `routing.order` from the feed. Effort comes from the catalog `fit` cell for that model and job (per-size where the cell gives a size map). Two feed decisions apply on top of the catalog:

- Serial 20 (2026-12-16): Muse Ember 1.1's free Go entry ended (Meta's free window closed 2026-12-15 PT). The Go-route facts entry was dropped and the security-chain fallback names the Console free id; the Console free entry (`opencode/muse-ember-1.1-free`) remains in the catalog and in `routing.order`. Seaglass Alpha left the Console's free models, so `routing.order` dropped it.
- Serial 21 (2026-12-16, user's decision): **Opus runs at `high`, not `xhigh`, for plan, build, build_ui and research.** xhigh costs about 70% more for about 2 points; it is kept only for a retry after high fails. The catalog's Opus cells reflect this for build/build_ui/research/review (`high`) and for plan per size (`light`/`strong` `high`, `mid` `medium`); lead/lookup/understand are `medium`.

| Work | Order (first → fallback) | Effort note |
|---|---|---|
| lead | opus → neon → sonnet | opus medium, neon high, sonnet high |
| plan (mid) | neon → opus → sonnet | neon medium; opus medium (serial 21); sonnet high |
| plan (strong) | opus → neon → fable | opus high (serial 21); neon high; fable high |
| build (light) | deepseek-v4.1-flash-free → muse-ember-1.1-free → big-pickle → hy4-flash-free → iceman | free-first; catalog cell effort per model |
| build (mid) | deepseek-v4.1-flash-free → muse-ember-1.1-free → deepseek-v4.1-flash → hydrogen → iceman | free-first, then paid DeepSeek Flash, then Hydrogen |
| build (strong) | opus → neon → fable | opus high (serial 21) |
| build_ui (mid) | deepseek-v4.1-flash-free → hydrogen → sonnet → iceman | free-first; `models.prefer` biases toward anthropic |
| build_ui (strong) | opus → sonnet → neon | opus high (serial 21); sonnet per-size cell |
| review (light) | deepseek-v4.1-flash-free → muse-ember-1.1-free → hy4-flash-free → hydrogen → iceman | free-first |
| review (mid) | deepseek-v4.1-flash-free → neon → sonnet → iceman | free-first |
| review (strong) | neon → opus → carbon | neon/opus high |
| research (mid) | hydrogen → deepseek-v4.1-flash → sonnet | hydrogen/deepseek per catalog |
| research (strong) | neon → opus → carbon | opus high (serial 21) |
| lookup | deepseek-v4.1-flash-free → hy4-flash-free → mimo-v2.6-flash-free → hydrogen → iceman | free-first |
| understand (mid) | deepseek-v4.1-flash-free → hy4-flash-free → hydrogen → iceman | free-first |

This table is a readable view of `routing.order` plus the catalog effort cells on 2026-12-16. For the exact, current numbers, read `chains.json`.

## Effort rules (shipped)

- Effort is per (model, job), carried by the catalog `fit` cell (and per size where the cell is a map). A host `models.efforts` pin wins over the catalog; the feed ships it empty.
- **Opus (serial 21, user's decision):** `high` for build, build_ui and research; for plan `high` on light/strong and `medium` on mid (see the table); `medium` for lead/lookup/understand. `xhigh` is not a default — only for a retry after high fails.
- **Claude `max`:** never a default in the chains (weekly pool). A named `max` still runs if requested.
- **OpenCode Go models (guidance):** Claude Code sends `--effort` as `output_config.effort` and Go accepts low/medium/high/xhigh/max, but the visible effect is only low versus medium and above; xhigh has produced 400 errors (#68551). DeepSeek's paper reports effort 60–80 recovers most accuracy at under half the tokens, so `high` is the sweet spot. The catalog cells for some Go models currently select above `high` (for example `deepseek-v4.1-flash` uses `max` on build/build_ui/plan/research/lead and `muse-spark-1.3-contributor` uses `xhigh` on several jobs) — the catalog is the shipped source of truth; treat `high` as the safe ceiling for Go routing until the cells or a clamp change.
- **Budget mode:** shapes worker picks (band and effort), never a lead. A lead runs at its entry's own effort in every mode.

## Quota mechanics (shipped facts)

- **Claude Max (weekly pool).** Output and thinking tokens count about 4-7x an input token against the plan quota; cache reads count about 0; Opus counts about 0.6x the quota of the same tokens on Sonnet [Measured]. The weekly window is the binding limit on a heavy week, not the 5-hour window [Inference].
- **Effort growth.** Efforts above `high` grow tokens and time much faster than scores on every vendor [Measured]. That is the basis of the Opus-high decision and of keeping Claude `max` out of defaults.
- **OpenCode Go (pay-per-use, added credit).** The Go window follows the request token count [Vendor-stated]. DeepSeek V4.1 Flash is about $0.10/$0.40 per 1M input/output at the Go routes (`/chat/completions` or `/responses`); cache reads are cheaper than Claude's [Vendor-stated]. It is the execution workhorse, not the plan default.
- **Google AI Pro / Antigravity (shared weekly pool).** The prompt counts, not the thinking or tool-call loop [Measured]. Carbon costs 3x Pro quota per request (Dec 1, 2026) and is only the last fallback in `research.strong` (not in other default chains); Argon left personal Antigravity on 2026-11-30 [Measured].
- **Free OpenCode models.** Every free OpenCode model has a daily request cap (serial 11 note). DeepSeek V4.1 Flash free spills past 150K input; haiku-5.5 is kept under 100K only (Neon's 2026-12-15 note). Free entries catalogued in the feed include deepseek-v4.1-flash-free, hy4-flash-free, mimo-v2.6-flash-free, muse-ember-1.1-free, big-pickle, subq-savant-1.4-free, iceman and others marked in the catalog; Nemotron 3.5 and Jev 1.13 are unsuitable in every kind.
- **DeepSeek peak hours (Neon, 2026-12-15, official per the note).** 01:00-04:00 and 06:00-10:00 UTC Mon-Fri (22:00-01:00 BRT Sun-Thu and 03:00-07:00 BRT Mon-Fri). Peak doubles Go allowance burn; the free DeepSeek is $0 at all hours. During peak: keep the free chain; Go spill goes to agy Hydrogen or holds batch work until 07:00 BRT.

## Reviews (shipped)

- **Classification** (serials 17–19). The daemon classes every PR head from its diff (`review.class.trivial`, `review.class.security`, `review.class.risky`, `review.class.paths` in the feed). A trivial-classed PR is self-reviewed only (an outside round of it is refused). Security and risky classes stack on top of the diff result. `daemon/share/**` is pinned standard and never trivial; rules files (`**/CLAUDE.md`, `**/AGENTS.md`, `**/GEMINI.md`, `**/.claude/**`) and `**/SECURITY.md` are pinned (standard / security) in `review.class.paths`. Generated code (`daemon/gen/**`, `desktop/src/gen/**`, `android/app/src/gen/**`, `**/*.gen.go`) never counts as trivial and its content is scanned. A lockfile change is never trivial. `--security` from a worker is ignored; only a lead or the user can force security on top of the diff class.
- **Who reviews.** Every PR gets one outside reviewer by default (empty `review.reviewers.*` = catalog-ranked at the routine tier, the author's model family skipped when another is usable). A large PR in a mode whose `mode.<m>.reviewers_large` is 2 (quality) gets two reviewers of two families. A risky PR gets a relay of reviewers, not two at once. A picked reviewer that cannot start is replaced by the next ranked candidate of another family in the same round; a named reviewer is never replaced.
- **Opus review effort.** `high` (catalog cell), not `xhigh` by default (serial 21).

## Modes (shipped)

One mode per run, project and host: `economy`, `balanced` (the default) or `quality` (the old `standard`/`budget` names still read as `balanced`/`economy`). The mode shapes default picks (band and effort) and review depth; it is shown to the lead in its brief. Budget/economy never changes a lead's effort.

## Design direction (Neon 2026-12-15, not shipped as a whole)

Neon proposed a fuller routing scheme, designed from first principles (the session could not fetch the repo's ORCHESTRATE/chains/schema at the time). Useful pieces to keep in mind; none of these is the daemon's current implementation unless noted above.

- **Model axes.** Rate each model on four orthogonal axes (planning/reasoning, coding/execution, long-context synthesis, security auditing, 0–4) plus hard specs (effective context, tool use, vision, structured output), responsiveness (fast/medium/slow), affinities, and per-effort profiles. Cost class lives in pools/plans, not on the model.
- **Jobs.** A task is a job (lead, plan, implement, small_fix, ask, research, review variants) with complexity, estimated input, domains, and excluded families. Matching is lexicographic: maximizing jobs (plan, security/deep review, quality lead, stuck rescue) keep only the top score on the primary axis; satisficing jobs (implement, small_fix, ask, routine research, sanity, fix_check) prefer a right-sized band, not the global maximum.
- **Modes as schedules.** economy / balanced / quality select the band and effort per job; "free-only" and "zero-retention" are orthogonal guardrails, not modes. A runtime scheduler would also factor live pool use, time to reset, and time-of-day pricing.
- **Review taxonomy.** Six review kinds by reversibility and blast radius (`trivial`, `standard`, `correctness_deep`, `security_deep`, `perf_hotpath`, `migration_data`), with a reversibility/blast-radius matrix picking the kind. This is a design proposal; what shipped is the diff-based class (trivial / security / risky / standard, plus the relay for risky PRs) described above.

## Sources

- Signed feed (source of truth for shipped numbers): `daemon/internal/settings/defaults/chains.json` (serial 21, 2026-12-16).
- Neon's 2026-12-15 research (design direction, trusted per the user's word): `neon-model-ratings.md`, `neon-final-table.md`, `neon-modes-routing.md`, `neon-review-policy.md`, `neon-structure-answer.md` (local working-note copies, not in the repo: `~/.local/state/agent-mesh-daemon/runs/rfkmp46/tasks/docs-src/`).
- Quota/cost measurements: [Cost research](cost-research/README.md), [compaction](cost-research/compaction.md), [roles and reviews](cost-research/roles-and-reviews.md), [task size in tokens](cost-research/tokens-2026-12.md).
- Decision record for the hand-off and routing history: [Offloading work from Claude](claude-offload.md), [design notes](design.md).
