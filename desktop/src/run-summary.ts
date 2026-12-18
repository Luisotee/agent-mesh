import type { PlanCost } from './gen/agentmesh/v1/report_pb'
import { tokens } from './usage'

/**
 * What the run's side panel says in a few lines, pure over the host's `SetMode` and `GetCost` answers: which mode the run
 * follows and where it comes from, and what it cost each subscription. (The workers' road is `pipeline.ts`.)
 */

export type Mode = 'economy' | 'balanced' | 'quality'
export const MODES: Array<{ id: Mode; label: string; hint: string }> = [
  { id: 'economy', label: 'Economy', hint: 'The low end of the fitting band, one effort step lower on good-enough work' },
  { id: 'balanced', label: 'Balanced', hint: 'The fitting band as it comes; the lead judges each task on merit' },
  { id: 'quality', label: 'Quality', hint: 'The high end of the fitting band' },
]

// The old names a host may still report (`standard`, `budget`) read as their new ones.
export function normalizeMode(m: string): Mode | '' {
  if (m === 'standard') return 'balanced'
  if (m === 'budget') return 'economy'
  return m === 'economy' || m === 'balanced' || m === 'quality' ? m : ''
}

export const isMode = (m: string): m is Mode => normalizeMode(m) !== ''

/**
 * Where the effective mode comes from, in words: the host's `source` is `run`, `project <repo>` or `host`. A run without a mode of
 * its own says the value it follows and whose it is (`project` is the project's name).
 */
export function modeSourceText(source: string, mode = '', project = ''): string {
  if (source === 'run') return 'Set for this run'
  const value = MODES.find((m) => m.id === normalizeMode(mode))?.label
  const from = source.startsWith('project') ? project ? `the ${project} project's default` : "the project's default" : 'the host default'
  return value ? `${value}, from ${from}` : `From ${from}`
}

export type Pace = 'patient' | 'frugal' | 'normal' | 'urgent'
export const PACES: Array<{ id: Pace; label: string; hint: string }> = [
  { id: 'patient', label: 'Patient', hint: 'No deadline: a fitting local model first, then free ones, waits for a busy local model or a free quota to reset instead of going paid, and leaves another active run part of a free pool used beside a local model' },
  { id: 'frugal', label: 'Frugal', hint: 'Cheap first, never waits: a fitting local model first, then free ones, then the rest as they come; a busy local model or a spent free pool is skipped, and a free pool beside a local model is still shared with another active run' },
  { id: 'normal', label: 'Normal', hint: 'The fitting models as they come' },
  { id: 'urgent', label: 'Urgent', hint: 'Timed work: fast models first at the same band and effort, never a wait' },
]

export const normalizePace = (p: string): Pace | '' => (p === 'patient' || p === 'frugal' || p === 'normal' || p === 'urgent' ? p : '')

/** Where the effective pace comes from, in words (`source` is `run`, `project <repo>` or `host`). */
export function paceSourceText(source: string, pace = '', project = ''): string {
  if (source === 'run') return 'Set for this run'
  const value = PACES.find((m) => m.id === normalizePace(pace))?.label
  const from = source.startsWith('project') ? project ? `the ${project} project's default` : "the project's default" : 'the host default'
  return value ? `${value}, from ${from}` : `From ${from}`
}

/** A project's own pace as the select's value (`inherit` for none). */
export const projectPaceValue = (p: string) => normalizePace(p) || 'inherit'

/** A project's own mode as the select's value (`inherit` for none). */
export const projectModeValue = (m: string) => (isMode(m) ? normalizeMode(m) : 'inherit')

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

export const ROLE_NAME: Record<string, string> = { lead: 'Lead', plan: 'Plan', build: 'Build', review: 'Reviews', research: 'Research', lookup: 'Lookups', other: 'Other' }
