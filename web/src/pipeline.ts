import type { OverviewAgent, RunOverview } from './gen/agentmesh/v1/mesh_pb'
import type { PullRequest } from './gen/agentmesh/v1/pr_pb'
import { AgentRole, AgentStage, AgentState } from './gen/agentmesh/v1/types_pb'
import { shortName, STAGE_RANK, STAGE_WORD, type Stage } from './stage'
import { en, t } from '@/lang'

/**
 * The run's right panel as a pipeline, pure over the host's `RunOverview` (the stage and its phrase are the host's, `stage.go`):
 * for each change worker, where it is on the road to a merged pull request, in five discrete steps, and what it does there.
 * A smooth percentage would be invented; the steps are not. A worker's pointer can move back (review feedback resumes it).
 * Nothing here asks the host for anything.
 */

/** The road of a change: a pull request is the finish line, merged to main (the one thing the host sees that ends the job). */
export const CHANGE_STEPS = [en('Plan'), en('Build'), en('Review'), en('Checks'), en('Merged')] as const
/** A worker with no pull request (research, a question) has no road: its row is its word and what it does, with no track. */
const NO_STEPS: readonly string[] = []

const PLAN = 0
const BUILD = 1
const REVIEW = 2
const CHECKS = 3
const MERGE = 4

/** What a row's colour and word come from: the stage, or the two the road adds ("merged", and "at rest" for an idle worker). */
export type RowTone = Stage | 'merged' | 'rest'

export interface PipelineRow {
  agentId: string
  /** The short name (`shortName`); the full `about` is its tooltip. */
  title: string
  about: string
  kind: 'change' | 'work'
  steps: readonly string[]
  /** The step the ring is on; `steps.length` when every step is passed. */
  at: number
  tone: RowTone
  /** The word beside the title: the agent's own (`said`), else the stage's, "Ready to merge", "Held by you" or "Fixing". */
  word: string
  /** What it is doing, one line, from live facts (never prose the worker wrote about itself). */
  doing: string
  /** The newest open pull request, else the merged one. */
  pr?: PullRequest
  /** Needs the user: an overlay on whichever step it stopped at, not a step. */
  needs: boolean
  /** Its urgency for the user, 0 first (`STAGE_RANK`). */
  rank: number
}

export interface MergedRow {
  /** Empty when the worker is no longer in the overview. */
  agentId: string
  title: string
  number: number
  url: string
}

export interface Pipeline {
  /** The workers still on their way (or at rest), most urgent first. */
  rows: PipelineRow[]
  /** The merged pull requests, newest first. */
  recent: MergedRow[]
  /** Change workers whose pull request is merged, and all change workers: "2 of 6 merged". */
  merged: number
  total: number
  /** One tone per change worker, merged first: the run bar. */
  segments: RowTone[]
  /** Work the lead holds for later. */
  backlog: number
}

const STAGES: Partial<Record<AgentStage, Stage>> = {
  [AgentStage.PLANNING]: 'planning',
  [AgentStage.BUILDING]: 'building',
  [AgentStage.REVIEW]: 'review',
  [AgentStage.CHECKS]: 'checks',
  [AgentStage.NEEDS_YOU]: 'needs',
  [AgentStage.DONE]: 'done',
  [AgentStage.FAILED]: 'failed',
}

const firstLine = (s: string) => (s.split('\n').find((l) => l.trim()) ?? '').trim()

/** A worker's pull request for the road: an open one, else (only when it works on nothing new) the merged one; closed ones are not on the road. */
function prOf(a: OverviewAgent, stage: Stage | undefined, rests: boolean): PullRequest | undefined {
  const open = a.pullRequests.find((p) => p.state === 'open' || p.state === 'unknown')
  if (open) return open
  const atRest = rests && (stage === undefined || stage === 'done')
  return atRest ? a.pullRequests.find((p) => p.state === 'merged') : undefined
}

/** The step a worker with no signal of its own stands at: the checks of an open pull request, else ready to merge. */
function afterBuild(pr: PullRequest): { at: number; word?: string } {
  if (pr.checks === 'failing') return { at: CHECKS, word: en('Checks failing') }
  if (pr.checks === 'pending') return { at: CHECKS, word: en('Checks') }
  return { at: MERGE, word: pr.held ? en('Held by you') : en('Ready to merge') }
}

/** Words that say more of an agent than the step of the road it is at. */
const withoutRoad = (said?: string) => said === 'Stopped' || said === 'Quiet' || said === 'At a limit'

/** `said`: what the agent's own row says it does, which the task says too unless it needs the user or failed (`app/`'s `pipeline.rs`); `rests`: whether nothing of it goes on or is owed. */
function rowOf(a: OverviewAgent, repo: string, said?: string, rests = true): PipelineRow {
  const stage = STAGES[a.stage]
  const pr = prOf(a, stage, rests)
  const title = shortName({ name: a.name, repo, title: a.title })
  const base = { agentId: a.agentId, title, about: a.about, pr, needs: stage === 'needs' }
  const rank = STAGE_RANK[stage ?? 'none']
  const line = (...parts: string[]) => parts.map(firstLine).find(Boolean) ?? ''
  if (pr?.state === 'merged') {
    return { ...base, kind: 'change', steps: CHANGE_STEPS, at: CHANGE_STEPS.length, tone: 'merged', word: en('Merged'), doing: en('#{number} merged', { number: pr.number }), rank: 5 }
  }
  // No pull request: a worker that reported has done its job (the short road); an idle one waits for a task.
  if (!pr && (stage === 'done' || stage === undefined)) {
    if (rests && (stage === 'done' || a.report)) {
      return { ...base, kind: 'work', steps: NO_STEPS, at: 0, tone: 'done', word: en('Finished'), doing: line(a.report, a.stageDetail, a.about), rank: STAGE_RANK.done }
    }
    const word = said ?? (a.state === AgentState.STARTING ? en('Starting') : en('Idle'))
    const doing = line(withoutRoad(said) ? '' : a.now, a.about)
    // The word already says it: a line that only repeats it is left out.
    return { ...base, kind: 'work', steps: NO_STEPS, at: 0, tone: 'rest', word, doing: doing.toLowerCase() === word.toLowerCase() ? '' : doing, rank: STAGE_RANK.none }
  }
  let at: number
  let word = stage ? STAGE_WORD[stage] : ''
  let doing = line(a.stageDetail, a.now, a.about)
  switch (stage) {
    case 'planning':
      at = PLAN
      break
    case 'building':
      at = BUILD
      // Review feedback or a failed check sent it back to the branch: the pointer stays where the work is.
      if (pr) word = en('Fixing')
      doing = line(a.now, a.stageDetail, a.about)
      break
    case 'review':
      at = REVIEW
      break
    case 'checks':
      at = CHECKS
      break
    case 'needs':
      // Where it stopped: a plan before any code; with a pull request, at its checks or its review.
      at = !pr ? (/^plan\b/i.test(a.stageDetail) ? PLAN : BUILD) : pr.checks === 'pending' || pr.checks === 'failing' ? CHECKS : REVIEW
      break
    case 'failed':
      at = pr ? CHECKS : BUILD
      break
    default: {
      // Done with a pull request still open (or an open one at rest): ready for the lead to merge, unless its checks say otherwise.
      const next = afterBuild(pr!)
      at = next.at
      word = next.word ?? word
      // The agent's own word stands beside its title, so what its pull request waits for goes in the line.
      const waits = !a.reviewed ? t('not reviewed') : at !== MERGE ? '' : pr!.held ? t('held by you') : t('ready to merge')
      doing = [`#${pr!.number}`, pr!.checks && t('checks {state}', { state: pr!.checks }), waits].filter(Boolean).join(' · ')
    }
  }
  // Review is ticked only once a review round ran: an open pull request nobody reviewed stays at the Review step.
  const atMerge = at === MERGE
  if (pr && !a.reviewed && at > REVIEW) at = REVIEW
  const resting = stage === 'done' || !stage
  // At rest, failing checks are a failure for the eye and the order; otherwise the step says it (ready to merge, or at its checks).
  const failing = resting && pr?.checks === 'failing'
  const tone: RowTone = failing ? 'failed' : resting ? (atMerge ? 'review' : 'checks') : stage
  if (said && !base.needs && stage !== 'failed') word = said
  return { ...base, kind: 'change', steps: CHANGE_STEPS, at, tone, word, doing, rank: failing ? STAGE_RANK.failed : resting ? 1 : rank }
}

/** The pipeline of a run from its overview; `repo` is the run's project, which short names drop from a worker's name. */
export function pipelineOf(o: RunOverview, repo: string, said?: (agentId: string) => string | undefined, rests?: (agentId: string) => boolean | undefined, returns?: (agentId: string) => boolean): Pipeline {
  const seen = new Set<string>()
  const rows: PipelineRow[] = []
  for (const a of [...o.trouble, ...o.working, ...o.idle]) {
    if (a.role !== AgentRole.WORKER || seen.has(a.agentId)) continue
    seen.add(a.agentId)
    rows.push(rowOf(a, repo, said?.(a.agentId), rests?.(a.agentId)))
  }
  const byId = new Map(rows.map((r) => [r.agentId, r]))
  const recent: MergedRow[] = []
  const listed = new Set<string>()
  const add = (agentId: string, title: string, pr: PullRequest) => {
    // Keyed on the URL, else the agent and number: two merged pull requests with no URL are two.
    const key = pr.url || `${pr.agentId}#${pr.number}`
    if (listed.has(key)) return
    listed.add(key)
    recent.push({ agentId, title, number: pr.number, url: pr.url })
  }
  for (const p of o.donePrs) {
    const pr = p.pullRequest
    if (pr?.state !== 'merged') continue
    const row = byId.get(pr.agentId)
    // An earlier one of a worker with an open row, or of one about to be brought back, doesn't make it done.
    if (row ? row.tone !== 'merged' : returns?.(pr.agentId)) continue
    add(row?.agentId ?? '', row?.title ?? shortName({ name: p.agentName, repo }), pr)
  }
  // A merged pull request the overview's done list does not carry (the lists are separate reads of the same state).
  for (const r of rows) if (r.tone === 'merged' && r.pr) add(r.agentId, r.title, r.pr)
  const live = rows.filter((r) => r.tone !== 'merged')
  live.sort((x, y) => x.rank - y.rank || x.title.localeCompare(y.title))
  const changes = live.filter((r) => r.kind === 'change')
  const merged = recent.length
  return {
    rows: live,
    recent,
    merged,
    total: merged + changes.length,
    segments: [...recent.map((): RowTone => 'merged'), ...changes.map((r) => r.tone)],
    backlog: o.backlog.length,
  }
}
