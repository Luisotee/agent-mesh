# Offloading work from Claude: findings and what to build

Written 2026-11-29 from a planning session with the user, for a lead agent to implement. It builds on `docs/model-routing-research.md` (2026-11-28) and replaces its section 8 ("OpenCode Go, decided against"): the user has since subscribed to **OpenCode Go ($10/month, not Go Plus)**. Where the two disagree, this file wins.

Section 9 lists what to build. Sections 1–8 are the evidence and the user's decisions behind it. Numbers marked **(V)** are vendor-reported; **(G)** came from two research reports by Gemini Neon (gemini.google, 2026-11-29) and were not re-checked one by one; everything else was measured on this host or checked in this session.

## 1. The user's decisions

- **Plans:** Claude Max 5x (the big pool), Google AI Pro for agy (small), OpenCode's free models, and OpenCode Go $10. No Go Plus.
- **Claude keeps the root (retired 2026-12-15).** The lead is now catalog-ranked like other picks (strong, at its entry's effort in every mode).
- **Reviews: no Claude (retired 2026-12-15).** Reviewer slots rank the signed catalog like other picks (author's family skipped when another is usable); Claude may review where it fits. (Was: "We basically never use claude for reviews anymore": reviews go to OpenCode models and agy.)
- **Quality is not Claude.** A quality lean means the best model for the role on its record, from any vendor: "There are very capable models in opencode that would be better than sonnet."
- **Two OpenCode models count as two opinions.** A review needs two model families, not two CLIs.
- **The cold hand-off rule is gone.** `CLAUDE.md`'s "Model changes happen only by reopening the same conversation… Reject designs that add delegation tiers or cold hand-offs" was deleted (uncommitted on `main` at the time of writing). A plan may now be executed by another model or another agent.
- **Shift work by quota.** As Claude's quota gets thinner, more work moves to OpenCode, when its quota allows.
- **A budget mode** (section 9.1).

## 2. The pools and how they were used

**Last full week (2026-11-21 to 2026-11-28), measured with `mesh cost` and the usage readings:**

| Pool | Use in the week |
|---|---|
| Claude Max 5x | ~234M tokens (input and cache writes ≈ 199M, output 35.9M) plus 9.1G cache reads, ≈ $2,225 at API prices = **77% of the weekly limit**. Opus was 63% of the spend. |
| agy (Google AI Pro) | Its Gemini week ran out in **~1.5 days** of mesh work (26M tokens plus 0.3G cache reads). |
| OpenCode free | 31.1M input, 3.2M output, 474.8M cache reads. No meter; each model has its own daily cap. |

**Where the Claude spend went:** the user's own sessions 26%, workers 52% (frontend ≈ $435, backend ≈ $207, unmapped ≈ $514), root 5%, reviews 9%, peers and askers 1%, other 7%. Planning was about 11% of worker spend (run mfb6a, `ORCHESTRATE.md`, "Tiers").

**Readings on 2026-11-29 (`mesh usage`):** Claude's seven-day window 83%; agy's "Gemini Models" weekly pool 98% (reset 2026-12-03), and agy's "Claude and GPT models" pool 100%. agy is usually spent when Claude is under pressure, so it can't be the plan for that case.

Cache reads dominate every pool's cost, so a model's cache-read price decides how far a budget goes.

## 3. How good each model is

| Model (where) | TB4.0 | AA agent index | WebDev | Review (Kodus recall / precision) | AA-LCR | Our review record |
|---|---|---|---|---|---|---|
| Opus 5.5 (Claude) | 65.2 | 58 | 1820 | 42 / 53 | – | 94% agreed, 1.8 blocking per review |
| Sonnet 5.5 (Claude) | 64.1 | 56 | 1773 (`xhigh`) | 37 / 57 | 82.7 (G) | 96%, 0.5 |
| Kimi K3.1 Pro (Go) | 63.6 (G) | 49, in Kimi Code CLI (G) | 1684 (G) | **68.6** / 49 (G) | 86.3 (G) | none yet |
| Neon (agy) | 61.6 | 59 | 1765 | – | – | **99%, 2.0** |
| Argon (agy; also on Go) | 57.6 | 45.5 | – | – | 79.7 (G) | – |
| Hydrogen (agy) | 54.0 | – | 1701 | – | – | none yet |
| Qwen4 Max (Go) | 48.5 (G) | – | – | – | – | – |
| GLM-5.3 (Go) | 38.9 (G) | 40, in OpenCode (G) | – | – | 79.7 (G) | – |
| GLM-5.3-Flash (Go) | 37.4 (G) | 38.5, in OpenCode (G) | – | – | – | – |
| Haiku 5.5 (Claude; also on Go) | 36.4 | 30 | – | – | 82.7 (G) | – |
| DeepSeek V4.1 Flash (Go; free route) | 31.8 (G); 42.3 (V) | 36.8, in DeepSeek's harness (G) | 1659 (G) | 40.5 / 43.4 (G) | 84.0 (G) | – |
| MiMo-V2.6-Pro (Go) | 31.3 (G) | – | – | – | 86.3 (G) | – |
| hy4-flash-free (OpenCode) | 11.8 (TB4.1) | – | – | – | – | ~91%, 0.8 |
| seaglass-alpha-free (OpenCode) | – | – | – | – | – | 89%, 1.3; 3 of 11 timed out |
| beam-free (OpenCode) | 3.0 | – | – | – | – | 76–82%, 0.16; 6 of 37 timed out |

TB4.0 is Vals' Terminal-Bench 4.0 (independent). "Our review record" is how often the root agreed with a reviewer's findings, and how many blocking findings it raised per review.

**What the table says by role:**
- **Planning and execution:** Opus, Sonnet and Kimi K3.1 Pro are level on TB4.0; Kimi is weaker on the agent index. Neon is close behind. No free model reaches Sonnet; DeepSeek V4.1 Flash is about Haiku's level at agent work.
- **Reviews:** Claude doesn't lead. Neon has our best record. Kimi has the highest bug recall on Kodus (it caught 42 of 52 high-severity bugs against Opus's 28 (G)), with lower precision. DeepSeek's recall is level with Opus's. The free models raise more blocking findings than Sonnet, and fewer of them hold up.
- **Long context:** Kimi, MiMo-V2.6-Pro and DeepSeek score at or above Sonnet on AA-LCR (G).
- **Avoid in OpenCode:** DeepSeek V4 Pro (14.1 (G)) and MiniMax-M3 (1.0 (G)) score near zero there because of tool-call bugs (OpenCode #36354, #26296), not model quality. GLM-5.3 tool calls hang in OpenCode (#63985 (G)).

## 4. OpenCode Go

**Limits** (quoted from opencode.ai/docs/go):
- One shared allowance: "The paid models you use on Go share one allowance."
- Each model's monthly limit is how much the plan covers if only that model is used. $1.50 on a model with a $15 limit uses 10% of the month.
- A 5-hour window allows 20% of the month; a week allows 50% (resets Monday 00:00 UTC).
- At the limit, the free models still work, and Extra Usage can fall back to the Console balance.
- Hitting the 5-hour limit on one model blocks every paid Go model at once (#49014 (G)), so parallel workers can lock each other out.

**The models that matter**, with their $10-plan monthly limits (G) and prices per 1M tokens (models.dev, as OpenCode caches it):

| Model | Monthly limit | Input | Output | Cache read | Context |
|---|---|---|---|---|---|
| Kimi K3.1 Pro | $60 (a promo since 2026-11-25; was $15) | 2.00 | 10.00 | 0.20 | 1M |
| DeepSeek V4.1 Flash | $100 | 0.15 | 0.60 | 0.003 | 1M (free route: 200K, 32K output) |
| GLM-5.3 | $200 (promo) | 1.40 | 4.40 | 0.26 | 1M |
| Qwen4 Max | $15 | 1.50 | 4.50 | 0.075 | 1M |
| MiMo-V2.6-Pro | $15 | 0.435 | 0.87 | 0.0036 | 1M |
| Claude Haiku 5.5 | $15 | 0.10 (0.50 above 100K) | 0.50 (2.50) | 0.01 (0.05) | 1M |

The free models `hy4-flash-free`, `beam-free` and others are also on Go's list, at no cost to the meter.

**What the meter buys:**
- **DeepSeek:** a whole Claude week's tokens would cost about $79 at DeepSeek's Go prices (G). The share of work DeepSeek can do well fits within its limit, so quality is the limit, not the meter.
- **Kimi:** its prices are about Claude's blended rate (a whole Claude week ≈ $2.6k at Kimi prices (G), against $2.2k at Claude's). Its weekly share is about $30 if used alone, so Kimi is a scarce pool, like agy:
  - about 1% of a Claude week of work in general;
  - for planning (≈ $150 a week at Kimi prices), at most about a fifth, and that would leave nothing in the shared allowance for DeepSeek.

  Spend it only where Kimi beats the alternatives: open plans and risky reviews.

**Meter and endpoints:**
- **Usage meter:** `GET https://opencode.ai/inference/go/v1/usage` with `Authorization: Bearer <Go key>` returns the 5-hour (`rolling`), weekly and monthly percentages and their reset times. The key is in `~/.local/share/opencode/auth.json` (`opencode-go`). Example: `{"usage":{"rolling":{"status":"ok","percent":1,"resetsAt":"…"},"weekly":{…},"monthly":{…}}}`.
- **Endpoints:** `https://opencode.ai/inference/go/openai/v1`, `/anthropic/v1` and `/google/v1beta`. "Every text model also works through the other APIs, which Console translates."
  - A request needs a stable `x-opencode-session` header per conversation; a bare curl without it is refused (`MissingSessionID`).
  - Go lists Claude Code as a supported client that sends the header itself.

**Known problems:**
- In OpenCode 2.2.0+, Go returns `cost: 0`, so local cost tracking undercounts it (#59627 (G)). `mesh cost` needs Go's prices.
- Peak and off-peak pricing for DeepSeek was reported (G), but Go's docs say nothing about it: unconfirmed.
- DeepSeek on Go needs the "Global" region in the workspace's privacy settings. It worked on this account, so that is set. Its zero-retention agreement runs through 2026-12-31.

## 5. Executing Go models in Claude Code

**Anthropic's terms:** since 2026-02-19, a Claude subscription's OAuth login is only for Claude Code and claude.ai. OpenCode removed its Claude Pro/Max login after legal requests, and users of community plugins report suspended accounts. Claude models therefore can't run in OpenCode on the subscription.

Running **Go models inside Claude Code** is the allowed direction: the subscription is used only by Claude Code, and Go supports Claude Code as a client.

**Tested on 2026-11-29 (Claude Code 2.1.332, in a scratch folder):**

| Test | Result |
|---|---|
| Sonnet plans on Max → the same conversation resumed on Kimi K3.1 Pro via Go | Worked. Kimi used what Sonnet had read without reading it again, wrote the file and checked it. |
| Back to Sonnet on Max in the same conversation | Worked. |
| Opus plans with `ultrathink` (signed thinking blocks in the history) → resumed on Kimi, DeepSeek V4.1 Flash, hy4-flash-free, beam-free | All worked, with no errors from the thinking blocks. The free models used no Go allowance. |

How it was run: `claude -p --resume <session> --model kimi-k3.1-pro`, with
- `ANTHROPIC_BASE_URL=https://opencode.ai/inference/go/anthropic`;
- `ANTHROPIC_API_KEY=<Go key>`;
- `ANTHROPIC_SMALL_FAST_MODEL=claude-haiku-5-5`.

**What the tests showed:**
- Claude Code printed `[claude-code:unrecognized_model]`, and its reported cost ($0.25 for one Kimi turn) uses its own prices, not Go's.
- With `ANTHROPIC_API_KEY` set, the claude.ai connectors are off for that process.
- Prompt caching worked: Kimi's turn read 51K tokens from the cache.
- A model switch empties the cache: Kimi's first turn took about 28K uncached tokens.

**Claude Code with models it doesn't know** (G, checked where noted):
- **Context window:** Claude Code 2.1.332 assumes 1M for an unknown model (2.1.177 assumed 200K, #68522); `CLAUDE_CODE_MAX_CONTEXT_TOKENS` or `CLAUDE_CODE_DISABLE_1M_CONTEXT` sets 200K, and `CLAUDE_CODE_AUTO_COMPACT_WINDOW` moves the real compaction trigger without changing the reported window. The build sets both window variables to the model's size (`claude/go.window`).
- **Thinking:** at `high` and `xhigh` effort, Claude Code sends `thinking: {type: adaptive}`; some gateways hang or return 400 on it (#68551, closed, against 2.1.177, LiteLLM-style gateways). Go handled it in the tests above. `--effort` reaches the request as `output_config.effort` and Go accepts every level; its visible effect is only low versus medium and above, so run Go models at `high`.
- **Tier variables:** map all of them (`ANTHROPIC_DEFAULT_*_MODEL`, `CLAUDE_CODE_SUBAGENT_MODEL`); Moonshot warns that a partial mapping fails silently.

**Harness: Claude Code or OpenCode.**
- **OpenCode tunes prompts for only some families.** In 1.19.6 (read from the binary), the system prompt is chosen by model id: separate prompts for GPT (4/o-series, GPT-6, Codex, other), Gemini, Claude, Trinity and Kimi. DeepSeek, Qwen, GLM, MiMo, Hy4 and beam get one generic default prompt. There are per-model request fixes for DeepSeek, Kimi, MiniMax-M3 and Gemini.
- **Among mature CLIs the harness changes scores little** (G):
  - Opus: 0.4 points between Claude Code and mini-SWE-agent.
  - GPT-6 Luna: 1.3 points across four CLIs.
  - DeepSeek V4.1 Flash: Claude Code 69.8 against OpenCode 65.5 on DeepSWE, and 88.0 against 85.0 on TB2.1 (V).
  - GLM-5.3-Flash: 38.5 in OpenCode, 27.8 in Codex.

  Larger swings (24–52 points) appear only with immature or mismatched harnesses.
- **The vendors support Claude Code** (G): Moonshot ("Kimi K3.1 Pro is evaluated with the Claude Code harness"), DeepSeek, Z.ai and Xiaomi document it. Moonshot and Z.ai document OpenCode too.
- **Fit with the mesh decides it.** Claude Code workers have:
  - hooks, the planning deny list and plan mode;
  - permission prompts relayed to the root;
  - native doorbell delivery and `mesh tools`.

  OpenCode workers have typed doorbells, stall alerts, no Stop-hook equivalent, `cost: 0` on Go, and the server can silently serve another model than the one asked for (`TODO.md`).

**Hand-over: a distilled plan, not the planner's transcript** (G):
- Aider's architect/editor benchmarks pass only a distilled plan to a separate editor model and score higher (o1-preview 79.7% alone, 85.0% paired); passing the planner's raw reasoning scored worse.
- Chroma's context-rot study (2025) found accuracy falls as relevant-looking filler grows.
- No study compares resuming the planner's transcript on another model against a plan file directly.

So the executor should start from a compacted planner (the mesh already compacts big planners at approval) or from a fresh session with the plan file, not from the planner's full transcript.

## 6. How much leaves Claude

As shares of the mesh's Claude load (the user's own sessions excluded):

| Work | Goes to | Share |
|---|---|---|
| All reviews | OpenCode models (two families per large PR), agy | ~12% |
| Askers and peers (lookups) | OpenCode's free models | ~1% |
| Execution of approved plans | Go models in Claude Code, from a distilled plan | ~10–20% (estimate; section 10 tests it) |
| Mechanical tasks | OpenCode or Go, from start to finish | ~5% |
| Planning | Claude, Neon or Kimi, whichever has room (Kimi small) | ~1–2% |
| Root | Claude | 0 |

That totals about **30–35% of the mesh's Claude load**, against about 18% on the free models alone. In plan terms, the mesh used about 57 of last week's 77 points, and would use about 37–40.

## 7. Routing rules

| Role | First | Then | Notes |
|---|---|---|---|
| Root | Claude | – | The user's call. |
| Planning, open design | Opus | Neon (agy has quota), Kimi (Go has room) | Planning errors compound; it's ~11% of worker spend. |
| Planning, clear task | Sonnet `high` | Neon, Kimi | Sonnet never at `medium`. |
| Execution of a plan that names every file and step | DeepSeek V4.1 Flash on Go, in Claude Code | Claude | From a compacted planner or a fresh session with the plan file. |
| Execution of a plan that leaves things open | Kimi K3.1 Pro on Go, in Claude Code | Claude | Kimi's meter is small. |
| Mechanical tasks | DeepSeek (Go or free) | hy4-flash-free | – |
| Askers and peers, lookups ("where is X", "which files do Y") | OpenCode free models | DeepSeek on Go | Already the default (`roles.asker.kinds = ["opencode", "claude"]`). |
| Askers and peers, questions that need understanding ("how does X work", "why") | Sonnet `medium`, Neon, Kimi | – | Codebase Q&A needs a strong model: Haiku scores 34 on AA SWE-Atlas Q&A against Sonnet's 64 and Neon's 68 (G). No free model has a Q&A score, and DeepSeek is Haiku-level at agent work. Askers are ~1.4% of the load, so the saving isn't worth a wrong answer feeding a plan. |
| Small PR review | DeepSeek `high` | hy4-flash, seaglass | Never beam. |
| Large routine PR review | DeepSeek plus another family (hy4-flash or seaglass) | Hydrogen or Neon for the second | Hydrogen has no record yet: log its verdicts. |
| Risky PR review | A relay of Neon, then Kimi or DeepSeek, then Neon on the fixes | When agy is spent: wait for its reset | Strong in every mode, CLI by ranking. "Risky" as defined in `ORCHESTRATE.md`. |
| Frontend | By merit | – | The Claude-only rule is retired. DeepSeek and Kimi trail Opus by 136–161 Elo on WebDev, so designed UI stays on Claude or Neon. |

**Leaning by quota:**
- **Claude running out before its reset:** move every row's work to its first non-Claude option, and postpone what really needs Claude to the reset.
- **Quota that would be left unused at the reset:** move work up to Claude. Quota left at a reset is lost.

The trigger is the **pace** (will this pool run out before its reset?), never raw percentages compared across pools: 70% of Claude Max 5x and 70% of Google AI Pro are very different amounts.

**Off-peak scheduling:** not worth building now. Postponing work creates no quota. It helps only where price or limits change by the hour, and Go's docs confirm no off-peak price for DeepSeek.

## 8. Effort

Section 4 of `docs/model-routing-research.md` still holds. Claude Code 2.1.332 sends `--effort` as `output_config.effort` (default `high`), and Go accepts low, medium, high, xhigh and max; the visible effect is only low versus medium and above. Run Go models at `high`, never `xhigh` (#68551).

## 9. What to build

The user wants these built. The lead designs each; nothing here is a plan.

### 9.1 Budget mode (the user's feature, not designed)

The user's words: a "budget" for a project and/or a lead (run): a **savings** option that, as the name says, uses models and providers on the saving side, and **normal**, which follows the pace-based lean (section 7). The lead decides:
- where it is set;
- how a project's setting and a run's setting combine;
- what "savings" picks role by role, using sections 3, 4 and 7.

### 9.2 Go models in Claude workers — built

A Claude worker's tier chains can name Go models (`goclaude.go`). Moving to one reopens the conversation with:
- `ANTHROPIC_BASE_URL` (`claude.go.base_url`) and the Go key as `ANTHROPIC_AUTH_TOKEN`, never in argv, events or the store; inherited `ANTHROPIC_API_KEY`/`ANTHROPIC_AUTH_TOKEN` are dropped;
- every tier variable mapped to the bare model id;
- `CLAUDE_CODE_MAX_CONTEXT_TOKENS` and `CLAUDE_CODE_AUTO_COMPACT_WINDOW` set to the model's window (`claude.go.window`, else OpenCode's listed `limit.context`, else 200K), after deleting inherited values.

Moving back to a Claude model reopens without them. Go models are held by the Go meter (the shared group at a 429), the canary (9.7) and the Go reserve; a hold on the Claude plan never stops a Go entry. `mesh cost` prices these turns at Go's prices from the token counts Claude Code reports (`providerUSD`), leaving `usd` at 0. A stopped Claude worker on a Go model cannot be opened in a standalone terminal (`mesh open`): the daemon owns the key, and the CLI refuses it, naming the Go key. The live checks for this build are in `daemon/README.md` "Live checks".

### 9.3 Meters

`mesh usage` shows:
- Go's three windows, from the usage endpoint;
- each OpenCode free model's limit hits and reset times, from the "usage limit reached. It will reset in …" message the adapter already detects;
- after enough days, an estimate of each free model's daily cap from the tokens it served.

The root and the budget mode read these.

### 9.4 Pace-based lean

The lean follows each pool's pace in both directions (section 7), instead of only the fixed `mode` (`mode.go`: `standard`, `budget`). `mesh brief` prints both.

### 9.5 Reviews by model family

- A review slot can name a model or a tier, not only a CLI, and "no repeat" applies to the model family. Two OpenCode models of different families are then two reviewers.
- The risky relay picks its steps by family too. Today it picks from every installed CLI (`pickReviewers` mode `"all"`, `daemon/internal/daemon/review_relay.go`), so it can pick Claude — since the routing redesign that is by ranking, with no CLI excluded by rule.
- No reviewer is the model that wrote the PR.

### 9.6 Askers and peers by question type

Askers and peers already start on OpenCode's free models, then Sonnet (`roles.asker.kinds`; a peers ask takes `--kind`). What's missing is a way for the root to send a question that needs understanding to a strong model (Sonnet, Neon, Kimi) instead (section 7), and a record of how askers' answers held up, like the reviewers' records.

### 9.7 A canary after Claude Code updates — built

`canary.go` runs one tiny turn on each Go model through Claude Code after its version changes (`claude --version`), in a throwaway `CLAUDE_CONFIG_DIR`, and checks the exit, the answer and the reported `contextWindow`. A failed model is held from Claude routing until `canary.claude.retry` (1h), the run's leads are told once per version, and a model passes again on a later run. It is gated by `canary.claude.enabled` and waits while the Go meter is locked. A Claude kind with no Go models in its chains probes nothing.

The experiment found the window behaviour changed between 2.1.177 and 2.1.332: the canary re-runs the window probe (with and without `CLAUDE_CODE_MAX_CONTEXT_TOKENS`) after each update, so a new assumption is caught.

### 9.8 Docs

Update `docs/model-routing-research.md` (section 8, the routing table, the review defaults), `ORCHESTRATE.md` "Routing", the README and `docs/apps.md` to match, as the repo's rules require for defaults.

## 10. The experiment to run before 9.2's design is fixed

Take about 10 recent tasks across the repos that already have Claude plans. Run DeepSeek V4.1 Flash on all of them, then Kimi K3.1 Pro on 3–4 (its meter is small), in three arms:
1. OpenCode CLI, from the plan file.
2. Claude Code via Go, a fresh session from the plan file.
3. Claude Code via Go, the planner's conversation compacted and resumed.

For each run, record:
- first-pass test and build results;
- rework rounds after review;
- the ratio of cache reads to total input;
- wall time;
- failures (400s, hangs, broken tool calls).

Arms 1 and 2 measure the harness; arms 2 and 3 measure the hand-over.

## 11. State on this host at the time of writing

- **Uncommitted on `main`:**
  - the cold hand-off rule deleted from `CLAUDE.md`;
  - `daemon/CLAUDE.md`'s "Same conversation" line reworded;
  - a "Cross-CLI execution" line added to `TODO.md`.
- **Host settings set on 2026-11-29** (since superseded: empty slots fall back to the catalog ranking, so unset pins follow again):
  - `review.reviewers.small = [["opencode","agy"]]`;
  - `review.reviewers.large = [["opencode","agy"],["agy","opencode"]]`;
  - `review.tier.large = "strong"`.

  Undo each with `mesh unset --key <key>`. When agy is spent, a large PR gets one OpenCode reviewer, because slots don't repeat a CLI (9.5).
- `tiers.opencode.mid.model` and `tiers.opencode.strong.model` list the free models, with DeepSeek first (set 2026-11-28).

## 12. Open questions

- Execution quality of Go models on our tasks, in either harness (section 10).
- Whether Go translates `--effort` into each model's reasoning level.
- Hydrogen's and Kimi's review records (none yet).
- What window Claude Code really uses for an unknown model on 2.1.332, and whether `CLAUDE_CODE_AUTO_COMPACT_WINDOW` fixes it.
- Whether Google weights agy's shared Gemini pool by model (if so, Hydrogen stretches it further than Neon).
- Promo limits (Kimi $60, GLM-5.3 $200) can return to $15 without notice.
- Kotlin/Android: no harness or model data for any of these models.

## 13. Sources

- OpenCode Go docs: https://opencode.ai/docs/go/ and https://opencode.ai/v2/docs/console/go/
- Anthropic's terms on third-party harnesses: https://www.theregister.com/2026/02/20/anthropic_clarifies_ban_third_party_claude_access, https://venturebeat.com/technology/anthropic-cracks-down-on-unauthorized-claude-usage-by-third-party-harnesses
- Claude Code issues: https://github.com/anthropics/claude-code/issues/68522, https://github.com/anthropics/claude-code/issues/68551
- OpenCode issues: https://github.com/anomalyco/opencode/issues/41031, https://github.com/anomalyco/opencode/issues/50995, #49014, #59627, #63985, #26296, #36354
- DeepSeek V4.1 Flash model card (harness table): https://huggingface.co/deepseek-ai/DeepSeek-V4.1-Flash
- DeepSeek's Claude Code guide: https://api-docs.deepseek.com/quick_start/agent_integrations/claude_code/
- Kimi K3.1 Pro model card: https://huggingface.co/moonshotai/Kimi-K3.1-Pro
- Artificial Analysis coding agents: https://artificialanalysis.ai/agents/coding-agents
- AA long-context reasoning: https://artificialanalysis.ai/evaluations/artificial-analysis-long-context-reasoning
- Vals Terminal-Bench 4.0: https://www.vals.ai/benchmarks/terminal-bench-4
- Kodus review benchmarks: https://kodus.io/open-source-llms-for-code-review/, https://kodus.io/en/best-llms-for-code-review/
- WebDev Arena: https://arena.ai/leaderboard/code/webdev
- Aider architect/editor: https://aider.chat/2024/09/26/architect.html, https://aider.chat/2025/01/24/r1-sonnet.html
- The earlier research and its sources: `docs/model-routing-research.md`
