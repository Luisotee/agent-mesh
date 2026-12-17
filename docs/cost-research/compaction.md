# When to compact, when to clear, and what to do before the cache expires

> **Withdrawn 2026-12-17.** Every threshold in this study is withdrawn. It priced compaction in tokens only and never measured progress: `opencode.compact_at` 110k sat below a big task's working set, so OpenCode workers compacted, forgot what they read, re-read and compacted again (67 compactions in 110 minutes with no edit after the first 6 minutes; 341, 219, 108 and 58 in other workers this week). The shipped defaults are now `opencode.compact_at` 0, `compact.claude_window` 0, `compact.claude_cold` 400000, `compact.agy` 400000, `compact.approve_switch` 400000 and `root_reset.at` 300000, and the trials are off. The rest of this file is kept as history; the research is to be redone measuring progress, not only cost.

As of: 2026-12-11

The third cost round (run `rygbwjy`, 2026-12-08; approved by the user that day), for every CLI the mesh runs: Claude Code, agy and OpenCode.

- **Data window:** 2026-11-26 → 12-08, 12.8 days of the daemon era, Claude Code 2.1.340.
- **Money:** API-equivalent dollars. On this account 1% of the weekly plan quota ≈ $12.4, and cache reads count at about their API price (b = 0.98, 95% CI 0.54–1.42, from 30 five-hour windows).
- **Scripts:** the study's own (`extract.py`, `sim3.py`, `xbound.py`, `qfit3.py`, …) stayed in the run's folder. The method that decides the open rows is copied into [`scripts/compact_trials.py`](scripts/compact_trials.py).

This file holds three things: the rules that are settled, the rules that are open with the trial that settles each one, and how to read the trials when they are due.

## Settled

| Rule | What holds it | CLI |
|---|---|---|
| **Nothing compacts at retire, and no keep-alive ping for a retired agent.** | Resumes within 1 h read warm (112 of 112 uncompacted). The late-resume chance is 17.5%, spread over hours, and there is no process to ping. | all |
| **Reviewers and askers:** a fresh session per review or question, retired 15 s after it answers, no compaction. | Median context 78k. Resume chance: 0.16 for Claude reviewers, 0.08 for OpenCode, 0.14 for agy, 0 for askers. Stake < $5/wk at any parameter. | all |
| **Roots:** clear (`root_reset`, `/clear` at 150k when idle), as before. | Re-orientation costs +21k over 10 calls. | Claude |
| **"Clear everyone": no.** | It can't run mid-task. At a task boundary it ties with compaction ($95 vs $97/wk) and throws away the research a follow-up uses. | all |
| **Retired: `compact.followup`, `compact.followup_cold`, `compact.approve` (same model), and the warm `compact.claude`.** | Under a mid-task trigger of ≤ 367k, a warm boundary rarely sees a bigger context: 5 boundary compactions a week, and 16 of 34 follow-up ones were skipped because a user was typing. Stake ≈ $0–5/wk. | Claude |
| **Reviewers and askers on the 5 m cache** (`claude.read_only_cache_ttl` = `5m`, through `CLAUDE_CODE_PROMPT_CACHE_TTL`). The 5 m setting was lost in the daemon port: all 196 reviewer retires wrote 1 h. | +19% at 1 h (2026-11-19), and about $6/wk now. Peers, workers and roots stay on 1 h (5 m cost them 7–8%). agy and OpenCode have no TTL setting (Gemini's implicit cache, OpenCode's providers), so the rule is Claude's alone. | Claude |

### Settled by arithmetic

| Rule | Arithmetic |
|---|---|
| **Cold resume of a Claude conversation:** compact above **150k** (`compact.claude_cold`, was 200k). Peers follow it too (they always resume cold). | With 53 follow-up calls and x = 8 it pays from ~130k; with x = 14, from ~150k. At 150k it saves 219k units. For a peer's 15-call follow-up, 150k and 200k are about even (peer cold rewrites totalled $11 in 12.8 days). |
| **Planner → executor on another model:** `compact.approve_switch` stays at 200k (the user's quality call). | The new model writes the whole context anyway, so on cost alone compaction pays above ~75k. |
| **Claude Code on a Go model:** the auto-compact window is the lower of the model's window and `compact.claude_window`, a 1M model included. | Without it, a 1M model compacted near 1M. Go DeepSeek's reads are cheaper (r ≈ 0.032 against Claude's 0.05), so 250k errs early. Unused so far (2 calls). |
| **OpenCode DeepSeek V4.1 Flash on Go:** keep `opencode.compact_at` 110k. | Measured 110k → 39k with no excess growth (n = 74). It breaks even in 18–29 calls. Keep it below the smallest window in a model chain: a fallback to a smaller model would otherwise compact the session. |
| **Haiku and Fable:** no per-model window. | Haiku: $1.4/wk above 100k. Fable: one agent in the period. |
| **A keep-alive ping** pays when the chance of a next turn within the hour exceeds r/(w − r) = 2.6%/h. | Live idle agents run 25–36%/h. Whether to ping or to compact while idle is the idle trial below. |

## Open: the trials that settle them

Each trial is a list setting of arms, empty (off) by default. On this host they are turned on after the PR merges.

A new agent that a trial covers gets one arm at spawn. Arms are balanced within its stratum (`<kind>/<role>/<model>`), and a tie is drawn at random. The arm is kept for the agent's life: every resume, reopen and restart launches with it. It is carried on its `AgentSpawned` event (`Agent.trials`) and recorded in the **trial log**. That log is a table that deleting a run leaves alone, kept 180 days, because ended runs are deleted after `housekeeping.prune_ended_runs_days` (14), long before a trial is due.

| Row | Depends on | Meanwhile | Worst case of that | The trial | Due | Decides |
|---|---|---|---|---|---|---|
| **Mid-task window, Claude workers and roots** | x, the extra calls a compaction causes. Measured ≈ 7.5 (95% CI 1.2–13.8) from 51 compactions. Break-even x: 15–18 at 250k, 11–14 at 200k. | `compact.claude_window` **250k** (trigger ~217k): saves $54–92/wk at x ≈ 8. | +$47–69/wk if x = 14, L = 20k and b = 0.54 all hold at once. | `compact.claude_window_trial` = `[250000, 400000]`. Not on Go models. | ≥ 250 treated compactions and ≥ 125 control crossings of 217k (~4 weeks) | x's 95% CI top < 15 → keep 250k, then test 200k the same way. CI bottom > 18 → back to 400k. |
| **Live idle root near cache expiry** | Whether Claude Code's idle compaction fires on a mesh pane, and x. Stake: $27/wk of cold rewrites for roots. | Claude's default (200k). | ≤ $20–30/wk forgone. | `compact.claude_idle_trial` = `[100000, 0]` on roots (`CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS`; 0 is Claude's own). | ≥ 30 live gaps > 54 min at ≥ 100k per arm (~3–4 weeks) | The 100k arm's net $/wk (rewrites saved, less the compactions and extra calls) > 0 → set it for roots; else leave it. |
| **agy resume compaction** (`compact.agy` 0) | agy's context sizes and its cache TTL at resume, unmeasured. 8 agy workers in the period, 1 resume. | Keep 0 (the user's call, 2026-12-02). | ≤ a few $/wk. | No arms. Every agent's size at retire and at resume, every CLI, goes to the trial log (`MeasureContext`). | ≥ 20 agy resumes | Resume compaction pays at the measured sizes and cold share → set `compact.agy`; else keep 0. |
| **OpenCode free models** (no mesh rule before) | Quality only: free models cost no tokens. Free models never build (ORCHESTRATE, "Routing"), so their long contexts are reviewers' and askers', peers included (up to 411k). | OpenCode's own compaction. | Quality loss at long context, unmeasured. | `opencode.free_compact_trial` = `[110000, 0]` on free-model reviewers and askers whose model the OpenCode listing sizes (an unsized one gets no arm: nothing could be applied). Compacts at 110k (`limit.input`, as for Go) vs OpenCode's own. | ≥ 30 judged verdicts per arm | Per review: disagreed and blocking findings (reviewers), agreement (askers), and askers' sizes at retire. The arm with fewer disagreed findings and no fewer blocking ones wins. |
| **Go cache-hit billing** | **Decided 2026-12-11:** consistent with hits billed at the hit price. 8 moving five-hour windows (12-08 to 12-11) used 1–50%, against 0.5–30% predicted at the hit price and 4–262% at the miss price; all 8 nearer the hit price. Used runs 1.3–2.4x the hit-price prediction, unexplained (Go's weekday peak multiplier on DeepSeek may be part; not measured). Prices as of 2026-12-11 ($/M input, hit, output; monthly allowance on the $10 plan): DeepSeek V4.1 Flash 0.15, 0.003, 0.60, $100; Muse Spark 1.3 0.10, 0.002, 0.20, $60. | Hit price. | Keep `opencode.compact_at` 110k. | Closed: no row in `mesh trials`. | — | The script still prints the comparison, to re-check a pricing change. |

What each trial covers, per CLI:
- **Claude:** the window trial and the idle trial are Claude Code mechanisms (`CLAUDE_CODE_AUTO_COMPACT_WINDOW`, idle compaction), so they apply to Claude agents only.
- **agy:** agy compacts itself near ~250k and has no setting for it, so its open row is decided from the measured sizes.
- **OpenCode:** OpenCode's compaction point is set per model in its launch config, so its row is a trial of its own.
- **Not built:** compaction at retire, keep-alive pings for retired agents, and per-model windows for Haiku or Fable.

## Reading them

`mesh trials` gives one line per row. Each line has:
- the arms and the agents per arm and stratum;
- what the trial needs before it is due, and what decides it;
- how far it has got (`due_met` once it is due).

`mesh trials --entries` adds every record of the log and the Go usage readings.

[`scripts/compact_trials.py`](scripts/compact_trials.py) (stdlib Python) reads that JSON and the Claude transcripts of the sessions it lists, and prints one verdict per row: the decision, or "not due" and what is missing. Run it from an empty scratch directory:

```bash
mesh trials --entries --since 60d > trials.json
python3 <repo>/docs/cost-research/scripts/compact_trials.py trials.json
```

Per row:
- **Window:** the study's x estimate (`xbound.py`). It takes the 40 calls on each side of a treated compaction (250k arm) against the 400k arm's crossings of ~217k. x is the drop in output per call, read as zero-output extra calls, with a bootstrap CI clustered by agent. It also reports re-read calls, and calls from crossing 217k to `done`.
- **Idle:** per arm, the root's live gaps over 54 min at ≥ 100k context. It counts the compactions inside them (a compact boundary after a > 50 min gap, before the next user turn) and prices the next turn's cache write against a cold rewrite, in $/wk.
- **agy:** retire → resume pairs, and whether a headless `/compact` at `compact.agy` thresholds of 100–250k would have paid on them.
- **OpenCode free:** disagreed, blocking and agreed findings per verdict, by arm, plus askers' sizes at retire.
- **Go billing (decided):** each moving five-hour period's Δ% beside two predictions from `mesh cost --since … --until … --format json` at Go's list prices and allowances: hits at the hit price, or at the miss price. The earlier OLS fit never ran: it read `mesh cost`'s text output, not its JSON.

Once a row is decided, act on it as its row says, turn its trial off (`mesh set --key <trial> --value '[]'`), and record the outcome here.

## Why the earlier answers moved

| Date | Answer | Why it moved |
|---|---|---|
| 10-28 (mb3c1) | Don't compact workers earlier; keep 300k | n = 4 headless `/compact` at task boundaries, not Claude Code's own mid-task compaction. |
| 11-25 (mfb6a) | Approve 250k, follow-up 250k/200k, resume 250k | A replay of 136 approves. Mid-task wasn't studied, because nothing ever fired. |
| 11-30 (PR #291) | `compact.claude_window` 200k | An assumed 20k after a compaction and a 35–45% re-read discount. |
| 12-02 (the user) | All Claude thresholds at 400k; `compact.agy` 0 | Claude Code's own default is 400k, and 200k had no measurement behind it. |
| 12-08 (this) | 250k interim, with a randomized trial | The 12-01/02 window at 200k was a natural experiment: 107 mid-task worker compactions. It bounded x, and the quota weighting was measured. |

Each round priced the same unknown (what a compaction loses) differently, and changed its objective (per call, per task, per resume) or its mechanism. The trials measure that unknown directly. The decisions are then lookups, not a new study.
