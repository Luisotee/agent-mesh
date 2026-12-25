import type { GetAgentChangesResponse, IgnoredEntry, PlanItem } from './gen/agentmesh/v1/mesh_pb'
import type { Agent } from './gen/agentmesh/v1/types_pb'
import { AgentRole } from './gen/agentmesh/v1/types_pb'
import { t, tn, tr } from '@/lang'

/** What the side panel says of an agent's work: its plan, its context, and what its worktree holds. Nothing here asks the host for anything. */

/** How far the agent's own todo list is: the items done of all, and the one it is on. */
export function planSummary(plan: PlanItem[]): { done: number; total: number; current?: string } {
  const done = plan.filter((p) => p.status === 'completed').length
  return { done, total: plan.length, current: plan.find((p) => p.status === 'in_progress')?.content }
}

const k = (n: number) => (n >= 1_000_000 ? `${(n / 1_000_000).toFixed(n % 1_000_000 === 0 ? 0 : 1)}M` : n >= 1000 ? `${Math.round(n / 1000)}k` : String(n))

/** The context a conversation holds, against the model's window: "128k of 200k tokens (64%)"; nothing while the host doesn't know. */
export function contextMeter(tokens: bigint | number, window: bigint | number): { pct: number; text: string } | undefined {
  const used = Number(tokens)
  const w = Number(window)
  if (!(used > 0) || !(w > 0)) return undefined
  const pct = Math.min(100, Math.round((used / w) * 100))
  return { pct, text: t('{used} of {window} tokens ({pct}%)', { used: k(used), window: k(w), pct }) }
}

/** A size as the meter says it: 84k, 1.2M. */
export const sizeText = k

/** Where on the meter (0 to 100) a mark of the daemon falls: nothing for one past the window. */
export const markPct = (tokens: number, window: number) => (window > 0 && tokens > 0 && tokens < window ? (tokens / window) * 100 : undefined)

/**
 * How the meter is coloured: amber once the conversation passes the first point where the mesh acts on it (the first
 * mark), red from 90% of the window, where the CLI itself will compact soon. With no mark, amber from 70% as before.
 */
export function contextTone(tokens: number, window: number, marks: number[]): 'ok' | 'warn' | 'over' {
  if (window > 0 && tokens / window >= 0.9) return 'over'
  const first = marks.length > 0 ? Math.min(...marks) : window * 0.7
  return tokens >= first ? 'warn' : 'ok'
}

/** One line for what the worktree holds: "2 files uncommitted · 1 commit not pushed", or that it is all on a remote. */
export function changeSummary(c: GetAgentChangesResponse): string {
  if (!c.available) return tr(c.reason) || t('Nothing to read.')
  const parts: string[] = []
  if (c.uncommitted > 0) parts.push(tn('{n} file uncommitted', '{n} files uncommitted', c.uncommitted))
  if (c.unpushed > 0) parts.push(tn('{n} commit not pushed', '{n} commits not pushed', c.unpushed))
  if (parts.length === 0) parts.push(c.commits > 0 || c.files.length > 0 ? t('everything is committed and pushed') : t('no changes yet'))
  return parts.join(' · ')
}

const size = (n: bigint | number, partial: boolean): string => {
  const b = Number(n)
  const text = b >= 1 << 30 ? `${(b / (1 << 30)).toFixed(1)} GB` : b >= 1 << 20 ? `${(b / (1 << 20)).toFixed(1)} MB` : b >= 1 << 10 ? `${Math.round(b / (1 << 10))} KB` : `${b} B`
  return partial ? t('at least {size}', { size: text }) : text
}

/** The git-ignored files archiving would delete, one line each ("node_modules/ (212.4 MB)") and how many more the host did not list. */
export function ignoredLines(c: GetAgentChangesResponse): { lines: { path: string; size: string }[]; more: number } {
  return { lines: c.ignored.map((e: IgnoredEntry) => ({ path: e.path, size: size(e.bytes, e.partial) })), more: c.ignoredMore }
}


/**
 * What archiving this agent needs the user to know: `blocked` when the host would refuse whatever is chosen (uncommitted
 * work is never discarded), `warn` for commits that live only on this machine (archiving removes the worktree, not the
 * branch, but a branch that was never pushed is nowhere else).
 */
export function archiveAdvice(c: GetAgentChangesResponse | undefined): { blocked?: string; warn?: string } {
  if (!c) return {}
  if (!c.available) return { blocked: t('Its work can\'t be read ({why}), so nothing is archived on a guess.', { why: tr(c.reason) || t('git would not say') }) }
  if (c.uncommitted > 0) return { blocked: tn('{n} file has uncommitted changes. Commit or discard it first: archiving never deletes uncommitted work.', '{n} files have uncommitted changes. Commit or discard them first: archiving never deletes uncommitted work.', c.uncommitted) }
  if (c.unpushed > 0) return { warn: tn('{n} commit on its branch is on no remote. The branch is kept, on this machine only: push it first if it matters.', '{n} commits on its branch are on no remote. The branch is kept, on this machine only: push it first if it matters.', c.unpushed) }
  return {}
}

/** Whether the host would archive this agent at all: a worker of the daemon's own (not a root, asker or reviewer, a peer or an adopted session). */
export function canArchive(a: Agent): boolean {
  return a.role === AgentRole.WORKER && !a.peer && a.adoptedPid === 0 && !!a.worktree
}
