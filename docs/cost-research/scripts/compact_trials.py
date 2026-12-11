#!/usr/bin/env python3
"""Read the compaction trials (docs/cost-research/compaction.md) and print one verdict per row.

Usage, from an empty scratch directory:

    mesh trials --entries --since 60d > trials.json
    python3 <repo>/docs/cost-research/scripts/compact_trials.py trials.json [--no-go]

It joins the trial log with the Claude transcripts of the sessions it lists (~/.claude/projects) and, for the Go
billing row, with `mesh cost` over each five-hour period (--no-go skips those calls). Stdlib only.
"""
import bisect
import glob
import json
import os
import random
import statistics as st
import subprocess
import sys
from datetime import datetime, timezone

W = 40  # calls on each side of a compaction (xbound.py)
TRIGGER_GAP = 33000  # Claude Code compacts about this far below its window
IDLE_GAP = 54 * 60  # a live gap long enough for idle compaction (90% of a 1 h cache)
R, W1 = 0.05, 2.0  # cache read and 1 h write, in multiples of the input price (Claude)
PRICE = {'opus': 4.0, 'sonnet': 2.0, 'fable': 8.0, 'haiku': 0.10}  # input $/M (compaction.md, "Prices")


def ts(s):
    return datetime.fromisoformat(s.replace('Z', '+00:00')).timestamp()


def num(x):
    return int(x or 0)  # protojson writes int64 as a string and leaves zeros out


def load(path):
    d = json.load(open(path))
    entries = d.get('entries', [])
    agents = {}
    for e in entries:
        a = agents.setdefault(e['agentId'], dict(name=e.get('agentName'), role=e.get('role', ''), kind=e.get('kind', ''),
                                                  model=e.get('model', ''), peer=e.get('peer', False), arms={},
                                                  sessions=[], contexts=[], verdicts=[], reports=[]))
        t = ts(e['at'])
        if 'assigned' in e:
            a['arms'][e['assigned']['trial']] = num(e['assigned'].get('value'))
        elif 'sessionId' in e:
            a['sessions'].append(e['sessionId'])
        elif 'context' in e:
            u = e['context'].get('usage', {})
            a['contexts'].append((t, e['context'].get('when'), num(u.get('tokens')), u.get('cold', False)))
        elif 'verdict' in e:
            a['verdicts'].append({k: num(e['verdict'].get(k)) for k in ('agree', 'other', 'disagree', 'blocking')})
        elif 'report' in e:
            a['reports'].append(e['report'])
    return d, agents


def transcripts():
    """session id -> transcript path, for Claude's main conversations."""
    out = {}
    for f in glob.glob(os.path.expanduser('~/.claude/projects/*/*.jsonl')):
        out[os.path.basename(f)[:-6]] = f
    return out


def read_session(path, seen):
    """Calls (t, ctx, output, write, model) and compact boundaries (t, trigger, preTokens) of one transcript."""
    calls, bnd, users = [], [], []
    for line in open(path, errors='replace'):
        try:
            d = json.loads(line)
        except ValueError:
            continue
        t = d.get('type')
        if t == 'system' and d.get('subtype') == 'compact_boundary':
            cm = d.get('compactMetadata') or {}
            bnd.append((ts(d['timestamp']), cm.get('trigger'), cm.get('preTokens') or 0))
        elif t == 'user' and not d.get('isMeta') and not d.get('isCompactSummary'):
            c = (d.get('message') or {}).get('content')
            if isinstance(c, list) and any(isinstance(b, dict) and b.get('type') == 'tool_result' for b in c):
                continue
            users.append(ts(d['timestamp']))
        elif t == 'assistant':
            m = d.get('message') or {}
            u = m.get('usage')
            mid = m.get('id')
            if not u or mid in seen or m.get('model') == '<synthetic>':
                continue
            seen.add(mid)
            write = u.get('cache_creation_input_tokens', 0) or 0
            ctx = u.get('input_tokens', 0) + write + u.get('cache_read_input_tokens', 0)
            calls.append((ts(d['timestamp']), ctx, u.get('output_tokens', 0), write, m.get('model') or ''))
    return calls, bnd, users


def bootstrap_did(treated, control, n=5000):
    """Mean difference and a 95% CI, the treated side clustered by agent."""
    by = {}
    for v, agent in treated:
        by.setdefault(agent, []).append(v)
    keys = list(by)
    ctl = [v for v, _ in control]
    random.seed(1)
    bs = []
    for _ in range(n):
        s = [x for k in (random.choice(keys) for _ in keys) for x in by[k]]
        b = [random.choice(ctl) for _ in ctl]
        bs.append(st.mean(s) - st.mean(b))
    bs.sort()
    return st.mean(v for v, _ in treated) - st.mean(ctl), bs[int(n * .025)], bs[int(n * .975)]


def window_trial(agents, paths):
    trial = 'compact.claude_window_trial'
    seen = set()
    treated, control, before = [], [], []
    crossing_to_done = {}
    for aid, a in agents.items():
        arm = a['arms'].get(trial)
        if arm is None:
            continue
        calls, bnd = [], []
        for sid in a['sessions']:
            if sid in paths:
                c, b, _ = read_session(paths[sid], seen)
                calls += c
                bnd += b
        calls.sort()
        if len(calls) < 2 * W:
            continue
        times = [c[0] for c in calls]
        bidx = [bisect.bisect_left(times, b[0]) for b in bnd if b[1] == 'auto']

        def clean(i):
            return W <= i <= len(calls) - W and not any(i - W < x < i + W and x != i for x in bidx)

        def drop(i):  # output per call after minus before
            return (sum(c[2] for c in calls[i:i + W]) - sum(c[2] for c in calls[i - W:i])) / W

        trigger = 250000 - TRIGGER_GAP
        if arm == 250000:
            for i in bidx:
                if clean(i):
                    treated.append((drop(i), aid))
                    before.append(st.mean(c[2] for c in calls[i - W:i]))
        elif arm == 400000:
            for i in range(1, len(calls)):
                if calls[i - 1][1] <= trigger < calls[i][1] and clean(i):
                    control.append((drop(i), aid))
                    break
        for i in range(1, len(calls)):
            if calls[i - 1][1] <= trigger < calls[i][1]:
                crossing_to_done.setdefault(arm, []).append(len(calls) - i)
                break
    print('== window trial (compact.claude_window_trial)')
    print('  treated compactions (250k arm): %d from %d agents; control crossings of %dk (400k arm): %d' % (
        len(treated), len({a for _, a in treated}), (250000 - TRIGGER_GAP) // 1000, len(control)))
    for arm, v in sorted(crossing_to_done.items()):
        print('  arm %d: calls from crossing %dk to the end, median %d (n %d)' % (arm, (250000 - TRIGGER_GAP) // 1000, st.median(v), len(v)))
    if len(treated) < 250 or len(control) < 125:
        print('  VERDICT: not due: needs %d more treated compactions and %d more control crossings' % (
            max(0, 250 - len(treated)), max(0, 125 - len(control))))
        if len(treated) < 5 or len(control) < 5:
            return
    did, lo, hi = bootstrap_did(treated, control)
    m = st.mean(before)
    # Output per call falls after a compaction; read as zero-output extra calls: x = W * (-DiD) / m.
    x, xlo, xhi = W * -did / m, W * -hi / m, W * -lo / m
    print('  output/call DiD %+.0f (95%% CI %+.0f..%+.0f); m %.0f -> x = %.1f (95%% CI %.1f..%.1f)' % (did, lo, hi, m, x, xlo, xhi))
    if len(treated) >= 250 and len(control) >= 125:
        if xhi < 15:
            print('  VERDICT: keep 250k (x CI top %.1f < 15); next, test 200k the same way' % xhi)
        elif xlo > 18:
            print('  VERDICT: back to 400k (x CI bottom %.1f > 18)' % xlo)
        else:
            print('  VERDICT: undecided (x CI %.1f..%.1f straddles the 15-18 break-even): keep 250k and extend' % (xlo, xhi))


def price_of(model):
    for k, p in PRICE.items():
        if k in model:
            return p
    return PRICE['opus']


def idle_trial(agents, paths):
    trial = 'compact.claude_idle_trial'
    seen = set()
    rows = {}
    weeks = {}
    for a in agents.values():
        arm = a['arms'].get(trial)
        if arm is None:
            continue
        r = rows.setdefault(arm, dict(gaps=0, compacted=0, usd=0.0))
        for sid in a['sessions']:
            if sid not in paths:
                continue
            calls, bnd, _ = read_session(paths[sid], seen)
            calls.sort()
            if calls:
                weeks.setdefault(arm, set()).add(int(calls[0][0] // (7 * 86400)))
            for i in range(1, len(calls)):
                gap = calls[i][0] - calls[i - 1][0]
                if gap < IDLE_GAP or calls[i - 1][1] < 100000:
                    continue
                r['gaps'] += 1
                if any(calls[i - 1][0] < b[0] < calls[i][0] for b in bnd):
                    r['compacted'] += 1
                # The next turn's write, in $: a cold rewrite of the whole context, or the compacted one's.
                r['usd'] += calls[i][3] * W1 * price_of(calls[i][4]) / 1e6
    print('== idle trial (compact.claude_idle_trial, roots)')
    for arm, r in sorted(rows.items()):
        nweeks = max(1, len(weeks.get(arm, ())))
        print('  arm %d: %d live gaps > 54 min at >= 100k, %d compacted inside, next-turn writes $%.0f ($%.0f/wk)' % (
            arm, r['gaps'], r['compacted'], r['usd'], r['usd'] / nweeks))
    if len(rows) < 2 or any(r['gaps'] < 30 for r in rows.values()):
        print('  VERDICT: not due: needs >= 30 gaps per arm')
        return
    a100 = rows.get(100000)
    a0 = rows.get(0)
    if a100 and a0:
        per100, per0 = a100['usd'] / a100['gaps'], a0['usd'] / a0['gaps']
        verdict = 'set CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS=100000 for roots' if per100 < per0 else 'leave Claude\'s default'
        print('  $ per gap: 100k %.2f vs default %.2f -> VERDICT: %s' % (per100, per0, verdict))


def agy_row(agents):
    resumes = [(c[2], c[3]) for a in agents.values() if a['kind'] == 'agy' for c in a['contexts'] if c[1] == 'resume']
    print('== agy resume compaction (compact.agy)')
    print('  %d agy resumes measured; sizes median %s; cold %d' % (
        len(resumes), st.median([t for t, _ in resumes]) if resumes else '-', sum(1 for _, c in resumes if c)))
    if len(resumes) < 20:
        print('  VERDICT: not due: needs %d more agy resumes' % (20 - len(resumes)))
        return
    # Gemini: implicit cache, no write premium (w = 1, r = 0.05); a cold resume reads everything at the input price.
    # Compacting at T saves about (1 - 0.05) x (C - Q) on the resume's first call for every resume above T, with
    # Q ~ 35k after a compaction and its summary (~8k output at 5x) as the cost.
    best = None
    for thr in (100000, 150000, 200000, 250000):
        gain = sum((0.95 * (t - 35000) if c else 0.05 * 20 * (t - 35000)) - 40000 for t, c in resumes if t > thr)
        print('  compact.agy %d: net %+.0f input-token units over %d resumes' % (thr, gain, len(resumes)))
        if gain > 0 and (best is None or gain > best[1]):
            best = (thr, gain)
    print('  VERDICT: %s' % ('set compact.agy %d' % best[0] if best else 'keep compact.agy 0'))


def free_row(agents):
    trial = 'opencode.free_compact_trial'
    by = {}
    sizes = {}
    for a in agents.values():
        arm = a['arms'].get(trial)
        if arm is None:
            continue
        by.setdefault(arm, []).extend(a['verdicts'])
        if a['role'] == 'AGENT_ROLE_ASKER':
            sizes.setdefault(arm, []).extend(c[2] for c in a['contexts'] if c[1] == 'retire')
    print('== OpenCode free models (opencode.free_compact_trial)')
    for arm, vs in sorted(by.items()):
        tot = sum(v['agree'] + v['other'] + v['disagree'] for v in vs) or 1
        print('  arm %d: %d verdicts; disagreed %.0f%%, blocking %.2f per verdict, agreed %.0f%%; askers at retire median %s' % (
            arm, len(vs), 100 * sum(v['disagree'] for v in vs) / tot, st.mean(v['blocking'] for v in vs) if vs else 0,
            100 * sum(v['agree'] for v in vs) / tot, st.median(sizes[arm]) if sizes.get(arm) else '-'))
    if len(by) < 2 or any(len(v) < 30 for v in by.values()):
        print('  VERDICT: not due: needs >= 30 judged verdicts per arm')
        return

    def score(vs):
        tot = sum(v['agree'] + v['other'] + v['disagree'] for v in vs) or 1
        return sum(v['disagree'] for v in vs) / tot, -st.mean(v['blocking'] for v in vs)

    best = min(by, key=lambda arm: score(by[arm]))
    print('  VERDICT: %s' % ('compact free models at %d (opencode.compact_at-style, for free models)' % best if best
                             else 'leave OpenCode\'s own compaction'))


# Go's list prices ($/M: input, cache hit, output) and its monthly allowance per model on the $10 plan, as of
# 2026-12-11 (opencode.ai/inference/go/v1/models and the Go plan page; compaction.md, Go billing row); the five-hour
# window is 20% of the month (plans.opencode). Free models cost nothing.
GO_PRICE = {'deepseek-v4.1-flash': (0.15, 0.003, 0.60, 100), 'muse-spark-1.3-contributor': (0.10, 0.002, 0.20, 60)}


def go_row(doc, run_cost):
    """Compare each moving five-hour period's percent with two predictions from `mesh cost`: cache hits billed at
    the hit price, or at the miss price. Decided 2026-12-11 (hit price); kept to re-check a pricing change."""
    samples = [s for s in doc.get('usageSamples', []) if s.get('pool') == 'opencode-go:rolling']
    periods = {}
    for s in samples:
        periods.setdefault(s.get('resets'), []).append(s)
    print('== Go cache-hit billing (opencode-go:rolling)')
    if not run_cost:
        print('  skipped (--no-go)')
        return
    near_hit = n = 0
    for ps in sorted(periods.values(), key=lambda p: min(s['at'] for s in p)):
        ps.sort(key=lambda s: s['at'])
        first, last = ps[0], ps[-1]
        dp = float(last.get('used', 0)) - float(first.get('used', 0))
        if dp <= 0:
            continue
        out = subprocess.run(['mesh', 'cost', '--since', first['at'], '--until', last['at'], '--format', 'json'],
                             capture_output=True, text=True)
        try:
            cost = json.loads(out.stdout)
        except ValueError:
            continue
        hit = miss = 0.0
        for r in cost.get('byModel', []):
            m = r.get('model', '')
            if not m.startswith('opencode-go/') or m.split('/', 1)[1] not in GO_PRICE:
                continue  # free or not priced here; rows are disjoint by model, phase and effort
            pi, ph, po, cap = GO_PRICE[m.split('/', 1)[1]]
            i = (num(r.get('input')) + num(r.get('w1')) + num(r.get('w5'))) / 1e6  # writes, if any, at the input price
            h, o = num(r.get('read')) / 1e6, num(r.get('output')) / 1e6
            hit += (i * pi + h * ph + o * po) / cap * 500  # % of a five-hour window (20% of the month)
            miss += (i * pi + h * pi + o * po) / cap * 500
        if hit <= 0:
            continue
        n += 1
        near_hit += abs(dp - hit) < abs(dp - miss)
        print('  %s %5.1f%% used; predicted %5.1f%% at the hit price, %6.1f%% at the miss price' % (first['at'][:16], dp, hit, miss))
    if n < 5:
        print('  VERDICT: not due: %d moving periods with Go tokens, needs 5' % n)
        return
    print('  VERDICT: %s (%d of %d periods nearer the hit price)' % (
        'hits billed near the hit price: keep opencode.compact_at' if near_hit * 2 > n
        else 'hits billed nearer the miss price: revisit opencode.compact_at', near_hit, n))


def main():
    if len(sys.argv) < 2:
        sys.exit(__doc__)
    doc, agents = load(sys.argv[1])
    for t in doc.get('trials', []):
        print('-- %s: %s%s' % (t.get('trial'), t.get('progress', ''), ' (due)' if t.get('dueMet') else ''))
    paths = transcripts()
    window_trial(agents, paths)
    idle_trial(agents, paths)
    agy_row(agents)
    free_row(agents)
    go_row(doc, '--no-go' not in sys.argv)
    print('as of', datetime.now(timezone.utc).strftime('%Y-%m-%d %H:%M UTC'))


if __name__ == '__main__':
    main()
