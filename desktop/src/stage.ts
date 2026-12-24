import { AgentWaitKind, WaitingKind, type AgentWait, type PlanItem, type Waiting as WaitingRow } from './gen/agentmesh/v1/mesh_pb'
import { AgentPhase, AgentRole, AgentState, MessageType, type Agent, type Message } from './gen/agentmesh/v1/types_pb'
import { planSummary } from './agent-work'
import { isLead, repoName, type JumpTarget } from './derive'

/**
 * Where an agent is in its work, in one word the cards colour: the same rule as the host's (`AgentStage`,
 * daemon/internal/daemon/stage.go), read from what the app already holds, so a card needs no request. First match wins.
 * The agent card, the dock, Watch all and the side panel's per-worker progress all build on this module.
 */
export type Stage = 'planning' | 'building' | 'review' | 'checks' | 'needs' | 'done' | 'failed'

export const STAGE_WORD: Record<Stage, string> = {
  planning: 'Planning',
  building: 'Building',
  review: 'Review',
  checks: 'Checks',
  needs: 'Needs you',
  done: 'Done',
  failed: 'Failed',
}

/** What a stage means, as the tooltip of its word on a card: the one place its colour is explained. */
export const STAGE_HINT: Record<Stage, string> = {
  planning: 'Reading the code and writing its plan',
  building: 'Making the change',
  review: 'Reviewers are on its pull request',
  checks: 'Its pull request’s checks are running',
  needs: 'Waiting on you: a plan, a question or a prompt',
  done: 'Reported its task done',
  failed: 'Its task failed, or it stopped on an error',
}

/** The colour of a stage, as the text and a dot, from the theme's existing state tokens. Never the only sign: the word says it too. */
export const STAGE_TONE: Record<Stage, { text: string; bg: string }> = {
  planning: { text: 'text-primary', bg: 'bg-primary' },
  building: { text: 'text-state-working', bg: 'bg-state-working' },
  review: { text: 'text-state-unknown', bg: 'bg-state-unknown' },
  checks: { text: 'text-state-idle', bg: 'bg-state-idle' },
  needs: { text: 'text-state-needs', bg: 'bg-state-needs' },
  done: { text: 'text-state-done', bg: 'bg-state-done' },
  failed: { text: 'text-destructive', bg: 'bg-destructive' },
}

/**
 * The same colours as a whole card's tint, at the theme's `--tint` strength (`theme.ts`: low enough that muted text keeps 4.5:1).
 * Written out whole, as Tailwind reads class names whole.
 */
export const STAGE_TINT: Record<Stage, string> = {
  planning: 'bg-primary/(--tint)',
  building: 'bg-state-working/(--tint)',
  review: 'bg-state-unknown/(--tint)',
  checks: 'bg-state-idle/(--tint)',
  needs: 'bg-state-needs/(--tint)',
  done: 'bg-state-done/(--tint)',
  failed: 'bg-destructive/(--tint)',
}

/** How urgent a stage is for the user, 0 first: what needs them, then what is on its way to them, then what works, then what is over. */
export const STAGE_RANK: Record<Stage | 'none', number> = { needs: 0, failed: 0, review: 1, checks: 1, building: 2, planning: 2, none: 3, done: 4 }

/** What a stage is read from besides the agent. */
export interface StageFacts {
  /** What waits on the user for this agent: a plan, a question or a tool prompt (`ListWaiting`, for the user). */
  ask?: WaitingRow
  /** What the agent waits on while it is idle (`ListAgentWaits`). */
  wait?: AgentWait
  /** Its report to its parent for its current task (done or failed), if any. */
  report?: Message
  /** The live reviewers and askers that work for it. */
  helpers: Agent[]
  /** It has an open pull request: only then is a background command its checks (before one it is still building). */
  pr?: boolean
}

export function stageOf(a: Agent, f: StageFacts): Stage | undefined {
  // A dialog only the terminal answers is the user's too (the wait may be a read behind a state that moved on).
  const dialog = f.wait?.kind === AgentWaitKind.DIALOG && (a.state === AgentState.IDLE || a.state === AgentState.STARTING)
  if (f.ask || dialog || (a.state === AgentState.NEEDS_INPUT && a.needsInput > 0)) return 'needs'
  if (a.state === AgentState.ERROR || f.report?.type === MessageType.FAILED) return 'failed'
  const busy = a.state === AgentState.WORKING || a.state === AgentState.STARTING
  if (f.report?.type === MessageType.DONE && !busy) return 'done'
  if (f.helpers.length > 0) return 'review'
  const waiting = f.wait?.kind === AgentWaitKind.BACKGROUND || f.wait?.kind === AgentWaitKind.DECLARED
  if (waiting && f.pr) return 'checks'
  if (a.phase === AgentPhase.PLANNING && a.state !== AgentState.EXITED && a.state !== AgentState.RETIRED) return 'planning'
  // A command it started runs; a wait it declared may be for a message.
  if (f.wait?.kind === AgentWaitKind.BACKGROUND) return 'building'
  if (a.state === AgentState.WORKING) return 'building'
  return undefined
}

/** A few words on what the stage means for this agent, shown after the word: the tool in hand, what the user owes, what is running. */
export function stageNote(stage: Stage | undefined, a: Agent, f: StageFacts): string {
  switch (stage) {
    case 'needs':
      if (!f.ask && f.wait?.kind === AgentWaitKind.DIALOG) return 'at a dialog in its terminal'
      if (f.ask?.kind === WaitingKind.INPUT && a.state !== AgentState.NEEDS_INPUT) return firstLine(f.ask.detail) // a request the host holds for the user
      return f.ask?.kind === WaitingKind.PLAN ? 'plan waiting for approval' : f.ask?.kind === WaitingKind.QUESTION ? 'question waiting' : a.stateDetail || 'stopped at a prompt'
    case 'failed':
      return f.report ? firstLine(f.report.body) : 'its last turn ended in an error'
    case 'done':
      return 'reported done'
    case 'review':
      return f.helpers.length === 1 ? f.helpers[0]!.about || 'a reviewer is working' : `${f.helpers.length} reviewers working`
    case 'checks':
      return firstLine(f.wait?.detail ?? '') || 'checks pending'
    case 'planning':
      return 'writing its plan'
    case 'building':
      if (f.wait && !f.pr) return f.wait.kind === AgentWaitKind.BACKGROUND ? 'running checks' : firstLine(f.wait.detail) || 'running checks'
      return a.stateDetail
    default:
      return ''
  }
}

const firstLine = (s: string) => (s.split('\n').find((l) => l.trim()) ?? '').trim().slice(0, 80)

/**
 * Where the stage word goes when it is clicked: Needs you to the question, plan or prompt waiting (the message's card, the
 * terminal), Planning to the plan it wrote, Review to the pull request (its owner, with the side panel). The rest are no link.
 */
export function stageTarget(stage: Stage | undefined, a: Agent, f: StageFacts, plan?: Message): JumpTarget | undefined {
  switch (stage) {
    case 'needs':
      if (f.ask?.message) return { kind: 'message', agentId: a.id, messageId: f.ask.message.id }
      // A prompt at the agent's CLI is answered in its terminal; an INPUT row of an agent that is not at one is a
      // request the host holds for the user on the agent's call (a root pairing a host), whose card is in the chat.
      return { kind: !f.ask || (f.ask.kind === WaitingKind.INPUT && a.state === AgentState.NEEDS_INPUT) ? 'terminal' : 'chat', agentId: a.id }
    case 'planning':
      return plan ? { kind: 'message', agentId: a.id, messageId: plan.id } : { kind: 'chat', agentId: a.id }
    case 'review':
      return { kind: 'pr', agentId: a.id }
    default:
      return undefined
  }
}

/** The live reviewers, askers and researchers that work for an agent. */
export function helpersOf(a: Agent, agents: Iterable<Agent>): Agent[] {
  const out: Agent[] = []
  for (const h of agents) {
    if ((h.role === AgentRole.REVIEWER || h.role === AgentRole.ASKER || h.role === AgentRole.RESEARCHER) && h.parentId === a.id && h.state !== AgentState.EXITED && h.state !== AgentState.RETIRED && h.state !== AgentState.IDLE) out.push(h)
  }
  return out
}

/**
 * A short name for a card, two to four words: the one its starter wrote (`spawn --title`), else the agent's name without its repo's prefix, in words
 * ("agent-mesh-knowledge-vault" in the repo `agent-mesh` is "Knowledge vault"). A name that is only the repo, or an
 * agent with no repo prefix, is read as it is.
 */
export function shortName(a: Pick<Agent, 'name' | 'repo'> & { title?: string }): string {
  if (a.title?.trim()) return a.title.trim()
  const repo = repoName(a.repo)
  let rest = a.name
  if (repo && rest.toLowerCase().startsWith(repo.toLowerCase() + '-') && rest.length > repo.length + 1) rest = rest.slice(repo.length + 1)
  const words = rest.replace(/[-_]+/g, ' ').trim()
  return words ? words.charAt(0).toUpperCase() + words.slice(1) : a.name
}

/** How far an agent's todo list is, for the bar of a card: nothing without a list. */
export function todoBar(plan: PlanItem[] | undefined): { done: number; total: number; current?: string } | undefined {
  if (!plan || plan.length === 0) return undefined
  return planSummary(plan)
}

/** Whether a lead (a crown on its card). */
export const crowned = isLead
