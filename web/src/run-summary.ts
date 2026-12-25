import type { PlanCost } from './gen/agentmesh/v1/report_pb'
import { tokens } from './usage'
import { en, t } from '@/lang'

/**
 * What the run's side panel says in a few lines, pure over the host's `SetMode` and `GetCost` answers: which mode the run
 * follows and where it comes from, and what it cost each subscription. (The workers' road is `pipeline.ts`.)
 */

export interface PlanLine {
  plan: string
  label: string
  /** The plan's tokens in this run: "4.2M tokens", "≈ 4.2M tokens" when the CLI records no exact count (agy). */
  tokensText: string
  /** The tokens alone, without the word: what the narrow column shows. */
  tokensShort: string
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
    const count = `${p.tokensBasis === 'estimated' ? '≈ ' : ''}${tokens(p.tokens)}`
    return {
      plan: p.plan,
      label: p.label,
      tokensText: t('{count} tokens', { count }),
      tokensShort: count,
      tokensNote: p.tokensNote,
      percentText: basis === 'none' ? t('n/a') : `${basis === 'estimated' ? '≈ ' : ''}${percentOf(p.percent)}`,
      percentNote: p.percentNote,
      basis,
      tokens: p.tokens,
      roles: p.roles.filter((r) => r.tokens > 0n).map((r) => ({ role: r.role, tokens: r.tokens, share: total > 0 ? Number(r.tokens) / total : 0 })),
    }
  })
}

export const ROLE_NAME: Record<string, string> = { lead: en('Lead'), plan: en('Plan'), build: en('Build'), review: en('Reviews'), research: en('Research'), lookup: en('Lookups'), other: en('Other') }
