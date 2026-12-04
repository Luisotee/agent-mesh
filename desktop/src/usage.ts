import type { GetUsageResponse } from './gen/agentmesh/v1/mesh_pb'
import type { GetCostResponse } from './gen/agentmesh/v1/report_pb'
import type { Vendor } from './vendor'

/** What `mesh usage` and `mesh cost` show, as rows the screen draws. Nothing here asks the host for anything. */

export interface QuotaBar {
  key: string
  label: string
  /** Percent of the window used, 0 to 100. */
  used: number
  /** At or past the reserve: the host starts nothing new on it (`quota_stop`, `ReserveGuard` in the daemon). */
  atReserve: boolean
  /** The percent used at which this window's reserve is: `quota_stop` for the five-hour one, `quota_stop_weekly` for a weekly one. */
  reserve: number
  /** Past the CLI's reviews-only line, under the reserve: the host starts only PR reviews on it. */
  reviewsOnly: boolean
  resetsAt?: Date
  /** Percent of the window already gone, 0 when its reset time is unknown. */
  elapsed: number
  /** Words when use runs ahead of the window (or, for OpenCode Go, under it); empty on pace. */
  pace: string
  /** What the percent left is worth ("≈ 3% of a Claude week"); empty from a host that predates it. */
  worth: string
}

export interface AgyRow {
  group: string
  label: string
  left: number
  resets: string
  atReserve: boolean
  /** The percent used at which this row's reserve is: `quota_stop` for a short row, `quota_stop_weekly` for a weekly one. */
  reserve: number
  reviewsOnly: boolean
  elapsed: number
  pace: string
  worth: string
}

export interface AgyTier {
  tier: string
  /** What the tier would start on now; empty when every model of it is at the reserve. */
  model: string
  left?: number
  /** The agy row the tier's model draws on, as the host matched it (empty from an older host, or when none matched). */
  group: string
  label: string
  notes: string[]
}

export interface GoWindow {
  key: string
  label: string
  used: number
  status: string
  reserve: number
  elapsed: number
  pace: string
  resetsAt?: Date
}

/** A plan window's measured size: the tokens a percent of it is worth. */
export interface PoolView {
  /** "Claude 5-hour", "Claude week", "agy Gemini week": the pool in words. */
  label: string
  tokensPerPercent: number
  measuredAt?: Date
}

export interface FreeLimit {
  model: string
  hits: number
  lastHit?: Date
  resetsAt?: Date
  estDailyTokens: number
}

export interface UsageView {
  /** The percent of a five-hour quota used at which the host starts nothing new (`quota_stop`). */
  reserve: number
  /** The same for a weekly quota (`quota_stop_weekly`). */
  reserveWeekly: number
  /** Where Claude and agy take only PR reviews (`quota_reviews_only.*`); 100 is off. */
  reviewsOnly: { claude: number; agy: number }
  /** Claude's windows; empty when the host has no reading. */
  claude: QuotaBar[]
  claudeSource: string
  claudeFetchedAt?: Date
  agy: AgyRow[]
  tiers: AgyTier[]
  /** The windows and rows at the reserve, named, for a warning. */
  warnings: string[]
  /** The windows and rows past the reviews-only line but under the reserve, named. */
  reviewsOnlyWarnings: string[]
  /** OpenCode Go's meter windows; empty when the host has no reading. */
  go: GoWindow[]
  goSource: string
  goFetchedAt?: Date
  /** OpenCode's free models hit at a limit over the last 7 days. */
  freeLimits: FreeLimit[]
  /** The unit the pools' worth is told in ("a Claude week"); empty from a host that predates it. */
  unit: string
  /** The pools the host could measure, the largest first. */
  pools: PoolView[]
  /** OpenCode models held at a limit now, with when each is free again, as the host words them. */
  held: string[]
}

const date = (t?: { seconds: bigint }) => (t ? new Date(Number(t.seconds) * 1000) : undefined)

export function usageView(u: GetUsageResponse): UsageView {
  const reserve = u.quotaStop
  // A host that predates the weekly reserve sends no `splitReserves`: its one reserve held every window, and the new
  // fields are unset (0 is then not a setting).
  const split = u.splitReserves
  const reserveWeekly = split ? u.quotaStopWeekly : u.quotaStop
  const claude = (u.claude?.windows ?? []).map((w) => ({
    key: w.key,
    label: w.label,
    used: w.used,
    // The host says which windows are at the reserve (a window whose reset has passed isn't, whatever it last read).
    atReserve: (u.claude?.atReserve ?? []).includes(w.label),
    reserve: split ? w.reserve : w.key === 'five_hour' ? reserve : reserveWeekly,
    reviewsOnly: (u.claude?.reviewsOnly ?? []).includes(w.label),
    resetsAt: date(w.resetsAt),
    elapsed: w.elapsed,
    pace: w.pace,
    worth: w.worth,
  }))
  // agy reports what is left; the host says which rows are at their line (`agyRowHit`: a weekly row has the weekly reserve).
  const agy = u.agyRows.map((r) => ({
    group: r.group,
    label: r.label,
    left: r.left,
    resets: r.resets,
    // A host that predates the weekly reserve sends no flags: its one reserve, from `min_quota`, is read as before.
    atReserve: split ? r.atReserve : reserve < 100 && r.left <= u.minQuota,
    // The row's own reserve (agy's `quota_stop.agy`, 100 for none); an older host sends none, and the global lines stand.
    reserve: r.reserve > 0 ? r.reserve : /week/i.test(r.label) ? reserveWeekly : reserve,
    reviewsOnly: r.reviewsOnly,
    elapsed: r.elapsed,
    pace: r.pace,
    worth: r.worth,
  }))
  const tiers = u.agyTiers.map((t) => ({ tier: t.tier, model: t.model, left: t.hasLeft ? t.left : undefined, group: t.group, label: t.label, notes: t.notes }))
  const go = (u.go ?? []).map((w) => ({ key: w.key, label: w.label, used: w.used, status: w.status, reserve: w.reserve, elapsed: w.elapsed, pace: paceText(w.pace), resetsAt: date(w.resetsAt) }))
  const pools = u.pools.filter((p) => p.tokensPerPercent > 0).map((p) => ({ label: poolLabel(p.pool), tokensPerPercent: p.tokensPerPercent, measuredAt: date(p.measuredAt) })).sort((a, b) => b.tokensPerPercent - a.tokensPerPercent)
  const freeLimits = (u.freeLimits ?? []).map((f) => ({ model: f.model, hits: f.hits, lastHit: date(f.lastHit), resetsAt: date(f.resetsAt), estDailyTokens: Number(f.estDailyTokens) }))
  const warnings = [...claude.filter((w) => w.atReserve).map((w) => `Claude ${w.label}`), ...agy.filter((r) => r.atReserve).map((r) => `agy ${r.group} ${r.label}`)]
  const reviewsOnlyWarnings = [...claude.filter((w) => w.reviewsOnly).map((w) => `Claude ${w.label}`), ...agy.filter((r) => r.reviewsOnly).map((r) => `agy ${r.group} ${r.label}`)]
  return {
    reserve,
    reserveWeekly,
    reviewsOnly: split ? { claude: u.reviewsOnlyClaude, agy: u.reviewsOnlyAgy } : { claude: 100, agy: 100 },
    claude,
    claudeSource: u.claude?.source ?? '',
    claudeFetchedAt: date(u.claude?.fetchedAt),
    agy,
    tiers,
    warnings,
    reviewsOnlyWarnings,
    go,
    goSource: u.goSource ?? '',
    goFetchedAt: date(u.goFetchedAt),
    freeLimits,
    unit: u.unit,
    pools,
    held: u.held,
  }
}

/** OpenCode Go says "ahead" or "under"; Claude and agy send a sentence, which stays as it is. Only a warning is kept: "under" is room to spare, which the bar's elapsed mark already shows. */
function paceText(p: string): string {
  if (p === 'ahead') return 'Running ahead of the window: it would hit the limit before the reset'
  if (p === 'under') return ''
  return p
}

/** "claude:seven_day" and "agy:Gemini:weekly" in words: "Claude week", "agy Gemini week". */
function poolLabel(pool: string): string {
  const [cli, ...rest] = pool.split(':')
  const span = rest.pop() ?? ''
  const name = cli === 'claude' ? 'Claude' : cli === 'opencode-go' ? 'OpenCode Go' : cli
  const when = /five|short/i.test(span) ? '5-hour' : /seven|week/i.test(span) ? 'week' : span
  return [name, ...rest, when].filter(Boolean).join(' ')
}

/** "≈ 1.2M tokens" a percent, for a pool's row. */
export const perPercent = (n: number) => `${tokens(Math.round(n))} tokens a percent`

/** One bar of the footer's quota: a window of a provider. */
export interface QuotaLine {
  /** What the bar says: "5h", "7d", an agy row's name. */
  label: string
  /** The window in words, for its tip. */
  title: string
  /** Percent used, 0 to 100. */
  used: number
  atReserve: boolean
  /** The percent used at which this bar's reserve is (its own: five-hour and weekly differ). */
  reserve: number
  /** Past the reviews-only line: the host starts only PR reviews on it. */
  reviewsOnly: boolean
  resetsAt?: Date
  /** agy gives its reset as text ("1h"), not a time. */
  resetsIn?: string
  /** Percent of the window already gone, 0 when unknown. */
  elapsed: number
  /** Words when use runs ahead of the window; empty on pace. */
  pace: string
  worth: string
  /** Shown in the tip only, never drawn in the bar or its colour: agy's Claude and GPT pool, when a Gemini pool is reported. */
  minor?: boolean
}

/** A provider's windows, under its mark. */
export interface QuotaSection {
  vendor: Vendor
  name: string
  lines: QuotaLine[]
}

/** "five_hour" and "seven-day window" read "5h" and "7d"; the model windows keep their model ("7d Opus"). */
function windowLabel(key: string, label: string): string {
  const k = `${key} ${label}`.toLowerCase()
  const base = /five.?hour|\b5h\b/.test(k) ? '5h' : /seven.?day|weekly|\b7d\b/.test(k) ? '7d' : ''
  if (!base) return label
  const model = /opus/.test(k) ? 'Opus' : /sonnet/.test(k) ? 'Sonnet' : ''
  return model ? `${base} ${model}` : base
}

const minorWindow = (key: string, label: string) => /opus|sonnet/i.test(`${key} ${label}`)

/**
 * Whether a tier of the chain starts on the model an agy row measures: the row the host matched to the tier (`agy.QuotaApplies`),
 * else, from a host that does not say or a tier it matched to none, the names overlapping, either way round.
 */
function rowIsUsed(r: AgyRow, tiers: AgyTier[]): boolean {
  const names = [r.group, r.label].map((n) => n.trim().toLowerCase()).filter(Boolean)
  return tiers.some((t) => {
    if (t.group || t.label) return t.group === r.group && t.label === r.label
    const m = t.model.trim().toLowerCase()
    return m !== '' && names.some((n) => n.includes(m) || m.includes(n))
  })
}

/** agy's Gemini pool, by its group name as the host reports it: the pool agy's own models run on. */
const isGeminiRow = (r: AgyRow) => /gemini/i.test(r.group)

/**
 * What the sidebar's footer shows of the quota, a section per provider (one row each, drawn from its fullest window: `quotaWorst`; OpenCode's free models have no percent and stay in Usage and cost): Claude's windows (the short ones, "5h" and "7d")
 * and the agy rows a tier of the chain starts on (the row the host matched to the tier, else the names compared here; when none matches, the fullest row stands for agy). The minor ones (Claude's Opus and Sonnet windows, an agy pool no tier
 * uses) are left out until one is at the reserve; Usage and cost has them all. With no reading, no sections.
 * agy's bar is drawn from its Gemini pool (the group name says "Gemini"): its other pools (Claude and GPT) stay in the tip as
 * minor lines and never drive the bar, even when used up. With no Gemini pool reported, the rows are chosen as above.
 */
export function quotaSections(u: GetUsageResponse): { reserve: number; sections: QuotaSection[] } {
  const v = usageView(u)
  const sections: QuotaSection[] = []
  const claude: QuotaLine[] = v.claude
    .filter((w) => !minorWindow(w.key, w.label) || w.atReserve || w.reviewsOnly)
    .map((w) => ({ label: windowLabel(w.key, w.label), title: `Claude ${w.label}`, used: w.used, atReserve: w.atReserve, reserve: w.reserve, reviewsOnly: w.reviewsOnly, resetsAt: w.resetsAt, elapsed: w.elapsed, pace: w.pace, worth: w.worth }))
  if (claude.length > 0) sections.push({ vendor: 'claude', name: 'Claude', lines: claude })
  // With no tier to say what is used, the fullest row stands for agy; with tiers, the rows they start on.
  const named = v.tiers.some((t) => t.model) ? v.agy.filter((r) => r.atReserve || r.reviewsOnly || rowIsUsed(r, v.tiers)) : []
  const used = named.length > 0 ? named : [...v.agy].sort((x, y) => x.left - y.left).slice(0, 1)
  const byLeft = [...used].sort((x, y) => x.left - y.left)
  const gemini = v.agy.some(isGeminiRow)
  // With a Gemini pool, its rows come first (the fullest one when no tier uses it), the other pools after as minor lines.
  const main = gemini ? (byLeft.some(isGeminiRow) ? byLeft.filter(isGeminiRow) : [...v.agy].filter(isGeminiRow).sort((x, y) => x.left - y.left).slice(0, 1)) : byLeft
  const chosen = (gemini ? [...main, ...byLeft.filter((r) => !isGeminiRow(r))] : main).slice(0, 3)
  // Two pools can share a label ("Weekly Limit Remaining"): the group then says which.
  const clash = (r: AgyRow) => chosen.filter((o) => (o.label || o.group) === (r.label || r.group)).length > 1
  const agy: QuotaLine[] = chosen.map((r) => ({ label: clash(r) ? `${r.group} ${r.label}`.trim() : r.label || r.group, title: `agy ${r.group} ${r.label}`.trim(), used: 100 - r.left, atReserve: r.atReserve, reserve: r.reserve, reviewsOnly: r.reviewsOnly, resetsIn: r.resets, elapsed: r.elapsed, pace: r.pace, worth: r.worth, minor: gemini && !isGeminiRow(r) }))
  if (agy.length > 0) sections.push({ vendor: 'gemini', name: 'agy', lines: agy })
  const go: QuotaLine[] = v.go.map((w) => ({ label: w.label, title: `OpenCode Go ${w.label}`, used: w.used, atReserve: w.reserve < 100 && w.used >= w.reserve, reserve: w.reserve, reviewsOnly: false, resetsAt: w.resetsAt, elapsed: w.elapsed, pace: w.pace, worth: '' }))
  if (go.length > 0) sections.push({ vendor: 'opencode', name: 'OpenCode Go', lines: go })
  return { reserve: v.reserve, sections }
}

/** The window a provider's footer row is drawn from: one used up, then one at the reserve or kept for reviews, then the fullest. A minor line never is, unless every line is. */
export function quotaWorst(lines: QuotaLine[]): QuotaLine {
  const rank = (l: QuotaLine) => (l.used >= 100 ? 2 : l.atReserve || l.reviewsOnly ? 1 : 0)
  const main = lines.filter((l) => !l.minor)
  return (main.length > 0 ? main : lines).reduce((w, l) => (rank(l) > rank(w) || (rank(l) === rank(w) && l.used > w.used) ? l : w))
}

/** How a footer bar reads: on or under pace, ahead of pace (amber), or near the stop reserve (red). */
export type QuotaTone = 'ok' | 'ahead' | 'stop'

/** A window within five percent of where the host starts nothing new, or past it, is red; one the host says runs ahead of its window is amber. */
export function quotaTone(l: QuotaLine): QuotaTone {
  if (l.used >= 100 || l.atReserve || l.reviewsOnly || (l.reserve < 100 && l.used >= l.reserve - 5)) return 'stop'
  return l.pace ? 'ahead' : 'ok'
}

/** One thin bar of a provider's footer row: the short label ("5h", "wk", else the window's own), its line, and where on the bar the window's time stands. */
export interface FooterBar {
  label: string
  line: QuotaLine
  tone: QuotaTone
}

const SHORT_WINDOW = /five|\b5\s?h|hour/i
const WEEK_WINDOW = /week|\b7\s?d|\bwk\b/i
const MODEL_WINDOW = /\b(opus|sonnet)\b/i

/**
 * The bars of a provider's footer row: its five-hour window and its weekly window, each its own (a provider with one shows one).
 * A minor line is left to the tip, and so is any other window (OpenCode Go's month) until it is at its line; a provider with
 * neither window draws its fullest other one.
 */
export function quotaBars(lines: QuotaLine[]): FooterBar[] {
  const main = lines.filter((l) => !l.minor)
  const text = (l: QuotaLine) => `${l.label} ${l.title}`
  // A label that says both ("5h and weekly") counts as the short one; a window of another length is neither.
  const short = main.find((l) => SHORT_WINDOW.test(text(l)) && !MODEL_WINDOW.test(l.label))
  // A plain weekly window wins over a model's (7d Opus), which only shows once it is at its line.
  const isWeekly = (l: QuotaLine) => l !== short && WEEK_WINDOW.test(text(l))
  const weekly = main.find((l) => isWeekly(l) && !MODEL_WINDOW.test(l.label)) ?? main.find(isWeekly)
  const others = main.filter((l) => l !== short && l !== weekly)
  const bar = (label: string, line: QuotaLine): FooterBar => ({ label, line, tone: quotaTone(line) })
  const out: FooterBar[] = []
  if (short) out.push(bar('5h', short))
  if (weekly) out.push(bar('wk', weekly))
  if (out.length === 0 && others.length > 0) {
    const w = quotaWorst(others)
    out.push(bar(w.label, w))
  } else {
    for (const o of others) if (quotaTone(o) === 'stop') out.push(bar(o.label, o))
  }
  if (out.length === 0 && lines.length > 0) out.push(bar(quotaWorst(lines).label, quotaWorst(lines)))
  return out
}

/** When a window resets, as a span from `now` ("resets in 2 h 10 min") within a day, else the day and time. */
export function resetText(at: Date | undefined, now = new Date()): string {
  if (!at) return 'reset time unknown'
  const min = Math.round((at.getTime() - now.getTime()) / 60_000)
  if (min <= 0) return 'resetting'
  if (min < 60) return `resets in ${min} min`
  if (min < 24 * 60) return `resets in ${Math.floor(min / 60)} h ${min % 60} min`
  return `resets ${at.toLocaleString([], { weekday: 'short', hour: '2-digit', minute: '2-digit' })}`
}

export const usd = (v: number) => `$${v.toFixed(2)}`

/** Token counts the way `mesh cost` writes them: 1.2M, 340k. */
export function tokens(n: bigint | number): string {
  const v = Number(n)
  if (v < 1000) return String(v)
  // The unit is chosen after rounding: 999_600 is 1.0M, not 1000k.
  return Math.round(v / 1e3) >= 1000 ? `${(v / 1e6).toFixed(1)}M` : `${Math.round(v / 1e3)}k`
}

export interface CostTable {
  title: string
  headers: string[]
  rows: string[][]
}

export interface CostView {
  /** "run abc123", "since 7d" and the like, as the host names what it measured. */
  scope: string
  /** The main figure: input + cache writes + output over every CLI, as "12.3M tokens". */
  tokens: string
  /** What the total holds, and the cache reads kept apart from it. */
  breakdown: string
  /** What the Claude sessions would cost at API prices ("≈ $4.51"): context beside the tokens, not the measure. */
  usd: string
  pricesAsOf: string
  /** Per CLI, how far its counts can be trusted. */
  bases: { cli: string; basis: string }[]
  tables: CostTable[]
  /** Summary lines under the tables: reviews and root resets. */
  notes: string[]
}

const phase = (p: string) => p || '-'

interface Counts {
  input: bigint
  w1: bigint
  w5: bigint
  output: bigint
  total: bigint
  read: bigint
}

/** The token columns every table opens with: input, cache write, output, the total, and the cache reads apart. */
const COUNT_HEADERS = ['input', 'cache write', 'output', 'total', 'cache read']
const counts = (c: Counts) => [tokens(c.input), tokens(c.w1 + c.w5), tokens(c.output), tokens(c.total), tokens(c.read)]

/** A by-model row's dollars: Claude's API-equivalent price, or an OpenCode provider's own (reported or estimated). */
function modelCost(m: GetCostResponse['byModel'][number]): string {
  if (m.providerUsd !== 0 || m.model.startsWith('opencode-go/') || m.model.startsWith('opencode/')) {
    const kind = m.model.startsWith('opencode-go/') ? 'Go' : m.providerUsd !== 0 ? 'paid' : 'free'
    return `${m.providerUsd.toFixed(2)} (${kind})`
  }
  return m.usd.toFixed(2)
}

/** `mesh cost`'s tables: tokens first (CLI, kind, model and phase, agent), dollars as a trailing "≈ $" column. */
export function costView(r: GetCostResponse): CostView {
  const tables: CostTable[] = []
  if (r.clis.length)
    tables.push({
      title: 'By CLI',
      headers: ['cli', 'calls', ...COUNT_HEADERS, '≈ $'],
      rows: r.clis.map((c) => [c.cli, String(c.calls), ...counts(c), c.usd.toFixed(2)]),
    })
  if (r.kinds.length)
    tables.push({
      title: 'By kind',
      headers: ['kind', 'sessions', 'calls', ...COUNT_HEADERS, '% of tokens', '≈ $', 'ctx/call', 'out/call'],
      rows: r.kinds.map((k) => [k.kind, String(k.sessions), String(k.calls), ...counts(k), k.tokenShare.toFixed(1), k.usd.toFixed(2), tokens(k.ctxPerCall), String(k.outPerCall)]),
    })
  if (r.byModel.length)
    tables.push({
      title: 'By model and phase',
      headers: ['model', 'phase', 'effort', 'calls', ...COUNT_HEADERS, '≈ $', 'ctx/call', 'out/call'],
      rows: r.byModel.map((m) => [m.model, phase(m.phase), m.effort || '-', String(m.calls), ...counts(m), modelCost(m), tokens(m.ctxPerCall), String(m.outPerCall)]),
    })
  if (r.agents.length)
    tables.push({
      title: 'By agent',
      headers: ['agent', 'kind', 'calls', ...COUNT_HEADERS, '≈ $', 'plan/exec ≈ $'],
      rows: r.agents.map((a) => [a.run && !r.scope.startsWith('run ') ? `${a.run}:${a.name}` : a.name, a.kind, String(a.calls), ...counts(a), a.usd.toFixed(2), `${a.planUsd.toFixed(2)}/${a.execUsd.toFixed(2)}`]),
    })
  if (r.verdicts.length)
    tables.push({
      title: "Review findings by the root's verdict",
      headers: ['kind', 'model', 'tier', 'effort', 'reviews', 'findings', 'agreed', 'blocking'],
      rows: r.verdicts.map((v) => [v.kind, v.model, v.tier, v.effort || '-', String(v.reviews), String(v.findings), v.hasAgreedPct ? `${v.agreedPct}%` : '', String(v.blocking)]),
    })
  const notes: string[] = []
  const rev = r.reviews
  if (rev && rev.reviewedPrs > 0) {
    const by = Object.entries(rev.byCli).sort(([a], [b]) => a.localeCompare(b)).map(([k, v]) => `${k} ${+v.toFixed(2)}`)
    notes.push(`Reviews: ${rev.reviewedPrs} PRs, ${+rev.reviewersPerPr.toFixed(2)} reviewers per PR (${by.join(', ')})`)
  }
  if (rev && rev.prs > 0) notes.push(`Claude reviews: ${rev.prs} PRs, ≈ ${usd(rev.usd)} at API prices (≈ ${usd(rev.usdPerPr)} per PR)`)
  if (r.resets > 0) notes.push(`Root resets: ${r.resets}`)
  const sum = (f: (c: GetCostResponse['clis'][number]) => bigint) => r.clis.reduce((n, c) => n + f(c), 0n)
  return {
    scope: r.scope,
    tokens: `${tokens(r.totalTokens)} tokens`,
    breakdown: `input ${tokens(sum((c) => c.input))}, cache write ${tokens(sum((c) => c.w1 + c.w5))}, output ${tokens(sum((c) => c.output))}; cache reads ${tokens(r.totalRead)} apart`,
    usd: `≈ ${usd(r.usd)}`,
    pricesAsOf: r.pricesAsOf,
    bases: r.clis.map((c) => ({ cli: c.cli, basis: c.basis })),
    tables,
    notes,
  }
}

/** The spans the cost view offers, besides one run. */
export const WINDOWS = [
  { since: '24h', label: 'Last 24 hours' },
  { since: '7d', label: 'Last 7 days' },
  { since: '30d', label: 'Last 30 days' },
] as const
