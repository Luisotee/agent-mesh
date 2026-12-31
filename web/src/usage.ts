import { UsageGapReason, type AgyUsageRow, type ClaudeUsage, type CliUsageWindow, type GetUsageResponse, type GoUsageWindow, type ModelHold } from './gen/agentmesh/v1/mesh_pb'
import { vendorOfKind, type Vendor } from './vendor'
import { en, t, tr, dateLocale } from '@/lang'

/** What `mesh usage` shows, as the rows of the sidebar footer's quota bars. Nothing here asks the host for anything. */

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

/** A model the host is not starting now because it hit a limit (or a canary failed): a device may lift it early. */
export interface HoldRow {
  /** The agent kind that reported it: "claude", "agy", "opencode", "copilot", "codex" or "cursor". */
  kind: string
  /** The stored key: a model id, a provider group ("opencode-go/*"), or "*" for every model of the kind. */
  model: string
  /** The account of the kind it is on: an added account's id, or "" for the implicit default. */
  account: string
  /** When it is free again; undefined when the host sent none. */
  until?: Date
  /** The line `mesh usage` shows for it. */
  about: string
}

/** One added account's own reading: its CLI's meter beside the default login's (`GetUsageResponse.accounts`). */
export interface AccountUsageView {
  /** The account's id ("" would be the implicit default, which never appears here). */
  account: string
  cli: string
  name: string
  claude: QuotaBar[]
  agy: AgyRow[]
  go: GoWindow[]
  cliWindows: CliWindowView[]
  holds: HoldRow[]
}

/** One window of a CLI's meter the host sends as `CliUsageWindow` (Codex's windows, Grok Build's weekly or monthly pool). */
export interface CliWindowView {
  cli: string
  plan: string
  account: string
  label: string
  used: number
  resetsAt?: Date
  weekly: boolean
  reserve: number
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
  /** Codex's and Grok Build's windows of the default login; empty when the host has no reading. */
  cliWindows: CliWindowView[]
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
  /** Every model held at a limit now, of any kind: what the holds dialog lifts. */
  holds: HoldRow[]
  /** Each added account's own reading: a meter per account beside the default login's (empty on a single-account host). */
  accounts: AccountUsageView[]
}

const date = (t?: { seconds: bigint }) => (t ? new Date(Number(t.seconds) * 1000) : undefined)

/** The models a host holds at a limit now, each with when it is free again and the account it is on. */
export function holdsOf(u: GetUsageResponse): HoldRow[] {
  return holdRows(u.holds)
}

/** A host's or an account's holds, as the dialog draws them. */
function holdRows(holds: readonly ModelHold[]): HoldRow[] {
  return holds.map((h) => ({ kind: h.kind, model: h.model, account: h.account, until: date(h.until), about: h.about }))
}

/** Claude's windows: the host says which are at the reserve (a window whose reset has passed isn't, whatever it last read). */
function claudeBars(c: ClaudeUsage | undefined, split: boolean, reserve: number, reserveWeekly: number): QuotaBar[] {
  return (c?.windows ?? []).map((w) => ({
    key: w.key,
    label: w.label,
    used: w.used,
    atReserve: (c?.atReserve ?? []).includes(w.label),
    reserve: split ? w.reserve : w.key === 'five_hour' ? reserve : reserveWeekly,
    reviewsOnly: (c?.reviewsOnly ?? []).includes(w.label),
    resetsAt: date(w.resetsAt),
    elapsed: w.elapsed,
    pace: w.pace,
    worth: w.worth,
  }))
}

/** agy reports what is left; the host says which rows are at their line (`agyRowHit`: a weekly row has the weekly reserve). */
function agyRows(u: GetUsageResponse, rows: readonly AgyUsageRow[]): AgyRow[] {
  const split = u.splitReserves
  const reserve = u.quotaStop
  const reserveWeekly = split ? u.quotaStopWeekly : u.quotaStop
  return rows.map((r) => ({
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
}

/** OpenCode Go's meter windows, as the footer draws them. */
function goWindows(windows: readonly GoUsageWindow[]): GoWindow[] {
  return windows.map((w) => ({ key: w.key, label: w.label, used: w.used, status: w.status, reserve: w.reserve, elapsed: w.elapsed, pace: paceText(w.pace), resetsAt: date(w.resetsAt) }))
}

export function usageView(u: GetUsageResponse): UsageView {
  const reserve = u.quotaStop
  // A host that predates the weekly reserve sends no `splitReserves`: its one reserve held every window, and the new
  // fields are unset (0 is then not a setting).
  const split = u.splitReserves
  const reserveWeekly = split ? u.quotaStopWeekly : u.quotaStop
  const claude = claudeBars(u.claude, split, reserve, reserveWeekly)
  const agy = agyRows(u, u.agyRows)
  const tiers = u.agyTiers.map((t) => ({ tier: t.tier, model: t.model, left: t.hasLeft ? t.left : undefined, group: t.group, label: t.label, notes: t.notes }))
  const go = goWindows(u.go ?? [])
  const pools = u.pools.filter((p) => p.tokensPerPercent > 0).map((p) => ({ label: poolLabel(p.pool), tokensPerPercent: p.tokensPerPercent, measuredAt: date(p.measuredAt) })).sort((a, b) => b.tokensPerPercent - a.tokensPerPercent)
  const freeLimits = (u.freeLimits ?? []).map((f) => ({ model: f.model, hits: f.hits, lastHit: date(f.lastHit), resetsAt: date(f.resetsAt), estDailyTokens: Number(f.estDailyTokens) }))
  const warnings = [...claude.filter((w) => w.atReserve).map((w) => t('Claude {label}', { label: w.label })), ...agy.filter((r) => r.atReserve).map((r) => t('Antigravity {group} {label}', { group: r.group, label: r.label }))]
  const reviewsOnlyWarnings = [...claude.filter((w) => w.reviewsOnly).map((w) => t('Claude {label}', { label: w.label })), ...agy.filter((r) => r.reviewsOnly).map((r) => t('Antigravity {group} {label}', { group: r.group, label: r.label }))]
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
    cliWindows: cliWindowViews(u.cliWindows ?? []),
    go,
    goSource: u.goSource ?? '',
    goFetchedAt: date(u.goFetchedAt),
    freeLimits,
    unit: u.unit,
    pools,
    held: u.held,
    holds: holdsOf(u),
    // The top-level fields are the default login's; an added account carries its own reading.
    accounts: u.accounts.map((a) => ({
      account: a.account,
      cli: a.cli,
      name: a.name,
      claude: claudeBars(a.claude, split, reserve, reserveWeekly),
      agy: agyRows(u, a.agyRows),
      go: goWindows(a.go ?? []),
      cliWindows: cliWindowViews(a.cliWindows ?? []),
      holds: holdRows(a.holds),
    })),
  }
}

function cliWindowViews(ws: readonly CliUsageWindow[]): CliWindowView[] {
  return ws.map((w) => ({ cli: w.cli, plan: w.plan, account: w.account, label: w.label, used: w.used, resetsAt: date(w.resetsAt), weekly: w.weekly, reserve: w.reserve }))
}

/** OpenCode Go says "ahead" or "under"; Claude and agy send a sentence, which stays as it is. Only a warning is kept: "under" is room to spare, which needs no warning. */
function paceText(p: string): string {
  if (p === 'ahead') return t('Running ahead of the window: it would hit the limit before the reset')
  if (p === 'under') return ''
  return p
}

/** "claude:seven_day" and "agy:Gemini:weekly" in words: "Claude week", "agy Gemini week". */
function poolLabel(pool: string): string {
  const [cli, ...rest] = pool.split(':')
  const span = rest.pop() ?? ''
  // lang:ok: product names
  const name = cli === 'claude' ? 'Claude' : cli === 'opencode-go' ? 'OpenCode Go' : cli
  const when = /five|short/i.test(span) ? t('5-hour') : /seven|week/i.test(span) ? t('week') : span
  return [name, ...rest, when].filter(Boolean).join(' ')
}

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
  /** The account the section measures: an added account's id, or "" for the default login. */
  account: string
  lines: QuotaLine[]
  /** Why a column of `COLUMNS` has no line, as the host says it. */
  gaps: (QuotaGap | undefined)[]
}

/** A window a plan's meter gives no figure for: in two words, and in a sentence. */
export interface QuotaGap {
  word: string
  about: string
}

const GAP_WORDS: Record<UsageGapReason, string> = {
  [UsageGapReason.UNSPECIFIED]: en('No figure'),
  [UsageGapReason.NO_LIMIT]: en('No limit'),
  [UsageGapReason.OFF]: en('Off now'),
  [UsageGapReason.NOT_REPORTED]: en('Not reported'),
}

/** What stands in a column with no figure; an older host doesn't say why. */
export const gapAt = (s: QuotaSection, column: number): QuotaGap => s.gaps[column] ?? { word: t('No figure'), about: t("This computer's agent-mesh is too old to say why") }

/** "five_hour" and "seven-day window" read "5h" and "7d"; the model windows keep their model ("7d Opus"). */
function windowLabel(key: string, label: string): string {
  const k = `${key} ${label}`.toLowerCase()
  const base = /five.?hour|\b5h\b/.test(k) ? '5h' : /seven.?day|weekly|\b7d\b/.test(k) ? '7d' : ''
  if (!base) return label
  // lang:ok: model names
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

/** agy gives a time for some windows, a span in words ("1h") for others. */
const agyReset = (resets: string) => (/^\d{4}-\d\d-\d\dT/.test(resets) ? { resetsAt: new Date(resets) } : { resetsIn: resets })

/** agy names a row by what remains ("Weekly Limit Remaining"); here the percent is what is used. */
const ofUse = (label: string) => label.replace(/ remaining$/i, '')

/** agy's Gemini pool, by its group name as the host reports it: the pool agy's own models run on. */
const isGeminiRow = (r: AgyRow) => /gemini/i.test(r.group)

/**
 * What the sidebar's footer shows of the quota, a section per provider (OpenCode's free models have no percent and stay out of the
 * footer): Claude's windows, agy's pools and OpenCode Go's windows. The minor ones (Claude's Opus and Sonnet windows) are left
 * out until one is at the reserve. With no reading, no sections.
 * agy reports each pool's windows (five-hour and weekly) as rows, and every window of a pool in use is shown, not only the row
 * the host matched to a tier (the one that gates it now, which moves between the two). A pool is in use when a tier of the chain
 * starts on it; with none to say so, the pool of the fullest row. With a Gemini pool (the group name says "Gemini") the bars are
 * drawn from it: the other pools (Claude and GPT) are minor lines in the tip, there once in use or at their line.
 * Each added account that has a reading gets its own section, titled with the account ("Claude (work)"): one meter per account.
 */
export function quotaSections(u: GetUsageResponse): { reserve: number; sections: QuotaSection[] } {
  const v = usageView(u)
  const gaps = (cli: string, account: string) => ['5h', 'week', 'month'].map((window) => {
    const g = u.gaps.find((x) => x.cli === cli && x.account === account && x.window === window)
    return g && { word: tr(GAP_WORDS[g.reason]), about: tr(g.about) }
  })
  const sections = sectionsOf(v, gaps)
  for (const a of v.accounts) sections.push(...sectionsOf({ claude: a.claude, agy: a.agy, go: a.go, tiers: [], cliWindows: a.cliWindows }, gaps, a.name, a.account))
  return { reserve: v.reserve, sections }
}

/** A provider's sections, from the default login's reading or an added account's (titled with the account's name). */
function sectionsOf(v: Pick<UsageView, 'claude' | 'agy' | 'go' | 'tiers' | 'cliWindows'>, gaps: (cli: string, account: string) => (QuotaGap | undefined)[], accountName = '', account = ''): QuotaSection[] {
  const sections: QuotaSection[] = []
  const claude: QuotaLine[] = v.claude
    .filter((w) => !minorWindow(w.key, w.label) || w.atReserve || w.reviewsOnly)
    .map((w) => ({ label: windowLabel(w.key, w.label), title: t('Claude {label}', { label: w.label }), used: w.used, atReserve: w.atReserve, reserve: w.reserve, reviewsOnly: w.reviewsOnly, resetsAt: w.resetsAt, elapsed: w.elapsed, pace: w.pace, worth: w.worth }))
  if (claude.length > 0) sections.push({ vendor: 'claude', name: accountName ? t('Claude ({account})', { account: accountName }) : en('Claude'), account, lines: claude, gaps: gaps('claude', account) })
  const byLeft = [...v.agy].sort((x, y) => x.left - y.left)
  const inUse = new Set(v.tiers.some((t) => t.model) ? v.agy.filter((r) => rowIsUsed(r, v.tiers)).map((r) => r.group) : [])
  const gemini = v.agy.some(isGeminiRow)
  const own = gemini ? byLeft.filter(isGeminiRow) : byLeft
  const used = own.filter((r) => inUse.has(r.group))
  const main = used.length > 0 ? used : gemini ? own : own.filter((r) => r.group === own[0]?.group)
  const chosen = [...main, ...byLeft.filter((r) => !main.includes(r) && (r.atReserve || r.reviewsOnly || inUse.has(r.group)))]
  // Two pools can share a label ("Weekly Limit Remaining"): the group then says which.
  const clash = (r: AgyRow) => chosen.filter((o) => (o.label || o.group) === (r.label || r.group)).length > 1
  const agy: QuotaLine[] = chosen.map((r) => ({ label: clash(r) ? `${r.group} ${ofUse(r.label)}`.trim() : ofUse(r.label) || r.group, title: t('Antigravity {group} {label}', { group: r.group, label: ofUse(r.label) }).trim(), used: 100 - r.left, atReserve: r.atReserve, reserve: r.reserve, reviewsOnly: r.reviewsOnly, ...agyReset(r.resets), elapsed: r.elapsed, pace: r.pace, worth: r.worth, minor: gemini && !isGeminiRow(r) }))
  if (agy.length > 0) sections.push({ vendor: 'gemini', name: accountName ? t('Antigravity ({account})', { account: accountName }) : en('agy'), account, lines: agy, gaps: gaps('agy', account) })
  const go: QuotaLine[] = v.go.map((w) => ({ label: w.label, title: t('OpenCode Go {label}', { label: w.label }), used: w.used, atReserve: w.reserve < 100 && w.used >= w.reserve, reserve: w.reserve, reviewsOnly: false, resetsAt: w.resetsAt, elapsed: w.elapsed, pace: w.pace, worth: '' }))
  if (go.length > 0) sections.push({ vendor: 'opencode', name: accountName ? t('OpenCode Go ({account})', { account: accountName }) : en('OpenCode Go'), account, lines: go, gaps: gaps('opencode', account) })
  // Codex and Grok Build: one section per CLI, its windows as lines (a weekly pool is the week column, a monthly one the month column, of the bar).
  for (const cli of [...new Set(v.cliWindows.map((w) => w.cli))]) {
    // lang:ok: CLI names
    const name = cli === 'codex' ? 'Codex' : cli === 'cursor' ? 'Grok Build' : cli
    const lines: QuotaLine[] = v.cliWindows.filter((w) => w.cli === cli).map((w) => ({
      label: w.weekly ? t('week') : w.label,
      title: t('{name} {label}', { name, label: w.label }).trim(),
      used: w.used,
      atReserve: w.reserve < 100 && w.used >= w.reserve,
      reserve: w.reserve,
      reviewsOnly: false,
      resetsAt: w.resetsAt,
      elapsed: 0,
      pace: '',
      worth: w.plan ? t('{plan} plan', { plan: w.plan }) : '',
    }))
    if (lines.length > 0) sections.push({ vendor: vendorOfKind(cli), name: accountName ? t('{name} ({account})', { name, account: accountName }) : name, account, lines, gaps: gaps(cli, account) })
  }
  return sections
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

/** One thin bar of a provider's footer row: its column's label ("5h", "wk", "mo", else the window's own), its line and its tone. */
export interface FooterBar {
  label: string
  line: QuotaLine
  tone: QuotaTone
}

/** The footer's columns, one per window length. */
export const COLUMNS = [en('5h'), en('wk'), en('mo')] as const

const SHORT_WINDOW = /five|\b5\s?h|hour/i
const WEEK_WINDOW = /week|\b7\s?d|\bwk\b/i
const MONTH_WINDOW = /month/i
const MODEL_WINDOW = /\b(opus|sonnet)\b/i

/**
 * The bars of a provider's footer row: one per column of `COLUMNS` (undefined where it has no such window), the worst of the
 * windows of that length (minor ones are left to the tip), then any window of another length that is at its line, or the
 * fullest one when it has no column at all.
 */
export function quotaBars(lines: QuotaLine[]): (FooterBar | undefined)[] {
  const main = lines.filter((l) => !l.minor)
  const shown = main.length > 0 ? main : lines
  const column = (l: QuotaLine) => {
    // A label that says both ("5h and weekly") counts as the short one; a model's window is never the five-hour one.
    const text = `${l.label} ${l.title}`
    if (SHORT_WINDOW.test(text) && !MODEL_WINDOW.test(l.label)) return 0
    return WEEK_WINDOW.test(text) ? 1 : MONTH_WINDOW.test(text) ? 2 : -1
  }
  const bar = (label: string, line: QuotaLine): FooterBar => ({ label, line, tone: quotaTone(line) })
  const cells = COLUMNS.map((label, i) => {
    const of = shown.filter((l) => column(l) === i)
    return of.length > 0 ? bar(label, quotaWorst(of)) : undefined
  })
  const others = shown.filter((l) => column(l) < 0)
  const extra = cells.some(Boolean) ? others.filter((o) => quotaTone(o) === 'stop') : others.length > 0 ? [quotaWorst(others)] : []
  return [...cells, ...extra.map((l) => bar(l.label, l))]
}

/** When a window resets, as a span from `now` ("resets in 2 h 10 min") within a day, the weekday within a week, else the date. */
export function resetText(at: Date | undefined, now = new Date()): string {
  if (!at) return t('reset time unknown')
  const min = Math.round((at.getTime() - now.getTime()) / 60_000)
  if (min <= 0) return t('resetting')
  if (min < 60) return t('resets in {n} min', { n: min })
  if (min < 24 * 60) return t('resets in {h} h {min} min', { h: Math.floor(min / 60), min: min % 60 })
  const day: Intl.DateTimeFormatOptions = min < 6 * 24 * 60 ? { weekday: 'short' } : { month: 'short', day: 'numeric' }
  return t('resets {when}', { when: at.toLocaleString(dateLocale(), { ...day, hour: '2-digit', minute: '2-digit' }) })
}

/** When a held model is free again ("free in 2 h 10 min"), or the host's own line when it sent no time. */
export function holdText(h: HoldRow, now = new Date()): string {
  if (!h.until) return h.about
  const min = Math.round((h.until.getTime() - now.getTime()) / 60_000)
  if (min <= 0) return t('free now')
  if (min < 60) return t('free in {n} min', { n: min })
  if (min < 24 * 60) return t('free in {h} h {min} min', { h: Math.floor(min / 60), min: min % 60 })
  return t('free {when}', { when: h.until.toLocaleString(dateLocale(), { weekday: 'short', hour: '2-digit', minute: '2-digit' }) })
}

/** A hold's model in words: the id, or "every model" for the kind's wildcard. */
export function holdModel(h: HoldRow): string {
  const words: Record<string, string> = { 'opencode-go/*': t('every OpenCode Go model'), '*': t('every model'), denied: t('every model (access denied)') }
  const model = words[h.model] ?? h.model
  return t('{kind} {model}', { kind: h.kind, model })
}

/** Token counts the way `mesh cost` writes them: 1.2M, 340k. */
export function tokens(n: bigint | number): string {
  const v = Number(n)
  if (v < 1000) return String(v)
  // The unit is chosen after rounding: 999_600 is 1.0M, not 1000k.
  return Math.round(v / 1e3) >= 1000 ? `${(v / 1e6).toFixed(1)}M` : `${Math.round(v / 1e3)}k`
}
