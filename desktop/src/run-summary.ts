import type { RunOverview } from './gen/agentmesh/v1/mesh_pb'
import type { PlanCost } from './gen/agentmesh/v1/report_pb'
import { countsLine, overviewCounts, sinceText, staleText } from './overview'
import { tokens } from './usage'

/**
 * What the run's side panel says in a few lines, pure over the host's `RunOverview`, `SetMode` and `GetCost` answers:
 * what the run is doing now, which mode it follows and where it comes from, and what it cost each subscription.
 */

export interface NowLine {
  agentId: string
  name: string
  now: string
}

export interface RunSummary {
  /** The lead's headline, else the counts, else that nothing runs. */
  headline: string
  /** How stale the headline is ("3 events since the headline"), empty when it is current or there is none. */
  stale: string
  /** The counts line when the headline is shown (so both show); empty when it is the headline itself. */
  counts: string
  /** Up to `MAX_NOW` working agents and what each does. */
  working: NowLine[]
  /** Working agents not listed. */
  more: number
  needs: number
  since: string
}

export const MAX_NOW = 3

export function runSummary(o: RunOverview, since: RunOverview['since'], sinceAt: number | undefined): RunSummary {
  const counts = countsLine(overviewCounts(o))
  const working = o.working.slice(0, MAX_NOW).map((a) => ({ agentId: a.agentId, name: a.name, now: firstLine(a.now || a.about) }))
  return {
    headline: o.headline.trim() || counts || 'Nothing is running.',
    stale: o.headline.trim() ? staleText(o.eventsSinceHeadline) : '',
    counts: o.headline.trim() ? counts : '',
    working,
    more: Math.max(0, o.working.length - MAX_NOW),
    needs: o.needsYou.filter((w) => w.forUser).length,
    since: sinceText(since, sinceAt),
  }
}

const firstLine = (s: string) => s.split('\n').find((l) => l.trim())?.trim() ?? ''

export type Mode = 'budget' | 'balanced' | 'quality'
export const MODES: Array<{ id: Mode; label: string; hint: string }> = [
  { id: 'budget', label: 'Budget', hint: 'The cheapest models that can do the job' },
  { id: 'balanced', label: 'Balanced', hint: 'Cheap models for routine work, strong ones where it matters' },
  { id: 'quality', label: 'Quality', hint: 'The strongest models' },
]

export const isMode = (m: string): m is Mode => m === 'budget' || m === 'balanced' || m === 'quality'

/**
 * Where the effective mode comes from, in words: the host's `source` is `run`, `project <repo>` or `host`. A run without a mode of
 * its own says the value it follows and whose it is (`project` is the project's name).
 */
export function modeSourceText(source: string, mode = '', project = ''): string {
  if (source === 'run') return 'Set for this run'
  const value = MODES.find((m) => m.id === mode)?.label
  const from = source.startsWith('project') ? project ? `the ${project} project's default` : "the project's default" : 'the host default'
  return value ? `${value}, from ${from}` : `From ${from}`
}

/** A project's own mode as the select's value (`inherit` for none). */
export const projectModeValue = (m: string) => (isMode(m) ? m : 'inherit')

export interface PlanLine {
  plan: string
  label: string
  /** The plan's tokens in this run: "4.2M tokens", "≈ 4.2M tokens" when the CLI records no exact count (agy). */
  tokensText: string
  /** How the tokens are known, and what the CLI records of them. */
  tokensNote: string
  /** The plan's share of its week: "91%", "≈ 4%" (estimated), or "n/a" when the plan has no window to take a share of. */
  percentText: string
  /** How the share was worked out, or why there is none. */
  percentNote: string
  /** Whether the share is measured, an estimate, or not available. */
  basis: 'measured' | 'estimated' | 'none'
  tokens: bigint
  roles: Array<{ role: string; tokens: bigint; share: number }>
}

const percentOf = (p: number) => (p > 0 && p < 1 ? '<1%' : `${Math.round(p)}%`)

/** One row per subscription the run used, the biggest first (the host sorts them); a role's share is of the plan's tokens. Both metrics on every row; an estimate carries "≈". */
export function planLines(plans: PlanCost[]): PlanLine[] {
  return plans.map((p) => {
    const basis: PlanLine['basis'] = p.percentBasis === 'measured' ? 'measured' : p.percentBasis === 'estimated' ? 'estimated' : 'none'
    const total = Number(p.tokens)
    return {
      plan: p.plan,
      label: p.label,
      tokensText: `${p.tokensBasis === 'estimated' ? '≈ ' : ''}${tokens(p.tokens)} tokens`,
      tokensNote: p.tokensNote,
      percentText: basis === 'none' ? 'n/a' : `${basis === 'estimated' ? '≈ ' : ''}${percentOf(p.percent)}`,
      percentNote: p.percentNote,
      basis,
      tokens: p.tokens,
      roles: p.roles.filter((r) => r.tokens > 0n).map((r) => ({ role: r.role, tokens: r.tokens, share: total > 0 ? Number(r.tokens) / total : 0 })),
    }
  })
}

export const ROLE_NAME: Record<string, string> = { root: 'Lead', worker: 'Workers', reviewer: 'Reviewers', asker: 'Askers', peer: 'Peers', other: 'Other' }
