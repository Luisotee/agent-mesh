import { worksForLead } from './active'
import { compareMessages } from './order'
import { AgentPhase, AgentRole, AgentState, MessageType, type Agent, type Message, type Run } from './gen/agentmesh/v1/types_pb'
import { AgentWaitKind, WaitingKind, type AgentWait, type Waiting as WaitingRow } from './gen/agentmesh/v1/mesh_pb'
import { en, t, tn, tr, dateLocale } from '@/lang'

export interface TreeNode {
  agent: Agent
  children: TreeNode[]
}

const ts = (a: Agent) => Number(a.createdAt?.seconds ?? 0n) * 1000 + Math.floor((a.createdAt?.nanos ?? 0) / 1e6)

/**
 * Roots first (the run's lead), then the rest in start order. A root that is not retired comes before a retired one: after
 * a lead switch the predecessor stays in the run, retired, and the successor leads; of retired ones the last to lead comes first.
 */
const rank = (a: Agent) => (a.role !== AgentRole.ROOT ? 2 : a.state === AgentState.RETIRED ? 1 : 0)
function order(a: Agent, b: Agent): number {
  return rank(a) - rank(b) || (rank(a) === 1 ? ts(b) - ts(a) : ts(a) - ts(b)) || a.name.localeCompare(b.name)
}

/** A run's own lead among the agents of the run: a root that is not retired when there is one, else the newest root (the last to lead it). Who leads the run now is `leaderOf` (leads.ts). */
export const leadOf = (agents: Iterable<Agent>): Agent | undefined => [...agents].filter((a) => a.role === AgentRole.ROOT).sort(order)[0]

/**
 * How many agents a lead is waiting on: 0 unless the lead itself is idle. An agent counts while it works or starts, or is
 * idle on a job of its own; the host's own count has those too that wait for something themselves.
 */
export function workersBusy(lead: Pick<Agent, 'id' | 'runId' | 'role' | 'plain' | 'state'>, agents: Record<string, Agent>, waits: Record<string, AgentWait>): number {
  if (!isLead(lead) || lead.state !== AgentState.IDLE) return 0
  let n = 0
  for (const a of Object.values(agents)) {
    // The agents of another run it leads have it as their parent.
    if (a.id === lead.id || (a.runId !== lead.runId && a.parentId !== lead.id)) continue
    if (a.state === AgentState.WORKING || a.state === AgentState.STARTING || (a.state === AgentState.IDLE && worksForLead(waits[a.id]))) n++
  }
  const said = waits[lead.id]
  return Math.max(n, said?.kind === AgentWaitKind.AGENTS ? said.count : 0)
}

const alive = (a: Pick<Agent, 'state'>) => a.state !== AgentState.EXITED && a.state !== AgentState.RETIRED

/**
 * A planner that handed its plan to an executor and stands by: still in its planning phase, not at a prompt or in
 * error, and the executor it handed the work to is alive. Clients fold it into its executor as a helper.
 */
export function isStandbyPlanner(a: Pick<Agent, 'phase' | 'state' | 'executorId'>, agents: Record<string, Agent>): boolean {
  if (a.phase !== AgentPhase.PLANNING || a.state === AgentState.NEEDS_INPUT || a.state === AgentState.ERROR || !a.executorId) return false
  const exec = agents[a.executorId]
  return !!exec && alive(exec)
}

/** A run's lead: a root that is not a plain agent (a plain agent is the user's own conversation, with no run to lead). */
export const isLead = (a: Pick<Agent, 'role' | 'plain'>) => a.role === AgentRole.ROOT && !a.plain

/** A plain sentence for what an agent is doing, for the tree row. */
export type ExitKind = 'finished' | 'stopped' | 'failed'

/**
 * How an exited agent ended, from what the host stores of it: a clean exit, a stop (a signal, or a stop recorded for a
 * process already gone: `killed by signal`, `stopped`), and anything else, which includes a lost terminal (`lost`, or
 * exit code -1 with no detail, as an older host stored it). The live `agentExited` event's reason (`killed`, `stopped`,
 * `lost`, `reopen failed: …`) stands in for the detail until the app reloads the agent.
 */
export function exitKind(a: Pick<Agent, 'exitCode' | 'stateDetail'>): ExitKind {
  if (a.stateDetail === 'lost') return 'failed'
  if (a.stateDetail === 'killed' || a.stateDetail === 'killed by signal' || a.stateDetail === 'stopped') return 'stopped'
  return a.exitCode === 0 ? 'finished' : 'failed'
}

/**
 * What an idle agent waits on, in words (`GetAgentProgress`'s wait), with when a wait it declared ends. `who`: what the
 * agent it waits on is called, when it is known here.
 */
export function waitSentence(w: AgentWait, who = w.from): string {
  const cut = (s: string) => (s.length > 60 ? `${s.slice(0, 59)}…` : s)
  switch (w.kind) {
    case AgentWaitKind.BACKGROUND:
      return w.detail ? t('Waiting on its background job: {detail}', { detail: cut(w.detail) }) : t('Waiting on a background job')
    case AgentWaitKind.DECLARED: {
      const end = w.until ? new Date(Number(w.until.seconds) * 1000) : undefined
      const time = end?.toLocaleTimeString(dateLocale(), { hour: '2-digit', minute: '2-digit' })
      // Another day than today says which, so a deadline tomorrow does not read as one already past.
      // The host ends a wait at its deadline; a deadline past by the time the client reads (between polls) says nothing.
      const until = end && time && end.getTime() > Date.now() ? (end.toDateString() === new Date().toDateString() ? time : `${end.toLocaleDateString(dateLocale(), { month: 'short', day: 'numeric' })} ${time}`) : ''
      return w.detail
        ? until ? t('Waiting: {detail}, until {until}', { detail: cut(w.detail), until }) : t('Waiting: {detail}', { detail: cut(w.detail) })
        : until ? t('Waiting, until {until}', { until }) : t('Waiting')
    }
    case AgentWaitKind.ANSWER:
      return t('Asked {from}, waiting for the answer', { from: who || t('its parent') })
    case AgentWaitKind.REPORTED:
      return t('Reported to {from}, nothing owed', { from: who || t('its parent') })
    case AgentWaitKind.DIALOG:
      return t('Stopped at a dialog in its terminal')
    case AgentWaitKind.AGENTS:
      return w.count <= 1 && who ? t('Waiting on {who}', { who }) : tn('Waiting on {n} agent', 'Waiting on {n} agents', Math.max(1, w.count))
    case AgentWaitKind.SUBAGENT:
      return t('Waiting on a subagent')
    case AgentWaitKind.ASK:
      return w.detail ? t('Waiting for an answer: {question}', { question: cut(w.detail) }) : t('Waiting for an answer')
    case AgentWaitKind.QUEUED:
      return w.detail ? t('Waiting in a queue: {question}', { question: cut(w.detail) }) : t('Waiting in a queue')
    case AgentWaitKind.NEXT_TASK:
      return w.detail ? t('Next task queued: {task}', { task: cut(w.detail) }) : t('Next task queued')
    case AgentWaitKind.CONTINUING:
      return t('Continuing')
    case AgentWaitKind.NO_REPORT:
      return t('No report yet')
    case AgentWaitKind.PROMISE: {
      const end = w.until ? new Date(Number(w.until.seconds) * 1000) : undefined
      const time = end?.toLocaleTimeString(dateLocale(), { hour: '2-digit', minute: '2-digit' })
      const due = !end || !time ? '' : end.getTime() > Date.now() ? t('due {time}', { time }) : t('overdue, due {time}', { time })
      const whoName = who || t('another agent')
      return w.detail
        ? due ? t('Waiting on {who}: {detail}, {due}', { who: whoName, detail: cut(w.detail), due }) : t('Waiting on {who}: {detail}', { who: whoName, detail: cut(w.detail) })
        : due ? t('Waiting on {who}, {due}', { who: whoName, due }) : t('Waiting on {who}', { who: whoName })
    }
    default:
      return !w.from || w.from === 'user' ? t('Idle, waiting for you') : t('Idle, waiting for a task from {from}', { from: who })
  }
}

/** Shows `a/b` as the repo's folder name. */
export function repoName(repo: string): string {
  const parts = repo.replace(/[/\\]+$/, '').split(/[/\\]/)
  return parts[parts.length - 1] || repo
}

/** A super project's own folder on the host (`<state>/groups/<name>`), where its leads run. */
export const isGroupFolder = (repo: string, name: string): boolean => repo.endsWith(`/groups/${name}`) || repo.endsWith(`\\groups\\${name}`)

/** A project's folder or key as this browser kept it, with a Windows folder as hosts spell it since 0.13.1: before, a project's leads stood under `C:/x`. */
export const oneKey = (key: string): string => key.replace(/(^|[:\n])([A-Za-z]):\/(.*)$/, (_, before: string, drive: string, rest: string) => `${before}${drive.toUpperCase()}:\\${rest.replaceAll('/', '\\')}`)

/** A folder as one spelling: no repeated or trailing slashes ("/" stays "/"), and `/` in a Windows folder too. */
export const cleanPath = (p: string) => {
  const c = (/^[A-Za-z]:\\/.test(p) ? p.replaceAll('\\', '/') : p).replace(/\/{2,}/g, '/').replace(/\/+$/, '')
  return c === '' && p.startsWith('/') ? '/' : c
}

/** Whether `tilde` is `~/x` and `abs` is `x` under a home folder (`/home/<user>`, `/Users/<user>`, `/root`). */
function tildeOf(tilde: string, abs: string): boolean {
  if (!tilde.startsWith('~/')) return false
  const rest = tilde.slice(1)
  return abs.endsWith(rest) && /^(\/home\/[^/]+|\/Users\/[^/]+|\/root)$/.test(abs.slice(0, abs.length - rest.length))
}

/**
 * Whether two spellings of a folder (`~/projects/shop`, `/home/u/projects/shop/`) name the same folder, in either
 * order: a setting's entry and a repo's folder. The host decides this itself (it expands `~` and resolves
 * symlinks); the app has no home folder to expand with, so a `~/x` is taken to match `x` under a home folder
 * (`/home/<user>`, `/Users/<user>`, `/root`). A symlink the host resolves is not seen here, so it shows as a row of its own.
 */
export function sameRepo(a: string, b: string): boolean {
  const x = cleanPath(a)
  const y = cleanPath(b)
  return x === y || tildeOf(x, y) || tildeOf(y, x)
}

export interface Waiting {
  kind: 'plan' | 'question' | 'input' | 'pr' | 'lead'
  /** The agent that wrote the plan or asked, is stopped at a prompt, owns the pull request, or leads the run another lead asks for (`run.leadRequest`). */
  agent: Agent
  run?: Run
  /** The plan or question; unset for an agent that needs input in its terminal and for a pull request. */
  message?: Message
  /** A pull request to merge: its link and "#12". */
  pr?: { url: string; detail: string }
}

const KIND: Partial<Record<WaitingKind, Waiting['kind']>> = {
  [WaitingKind.PLAN]: 'plan',
  [WaitingKind.QUESTION]: 'question',
  [WaitingKind.INPUT]: 'input',
  [WaitingKind.PR]: 'pr',
  [WaitingKind.HAND_OVER]: 'lead',
}

/**
 * What waits on the user, as the host's `ListWaiting` rows (a plan or question to the run's lead that nobody has
 * answered, and agents stopped at a prompt; the rule is the host's, daemon/internal/daemon/waiting.go), joined to
 * the agents and runs the app holds. A row whose agent hasn't reached the store yet is left out until it does.
 */
export function joinWaiting(rows: WaitingRow[], runs: Record<string, Run>, agents: Record<string, Agent>): Waiting[] {
  const out: Waiting[] = []
  for (const w of rows) {
    const kind = KIND[w.kind]
    const agent = agents[w.agentId]
    if (kind && agent) out.push({ kind, agent, run: runs[w.runId], message: w.message, pr: kind === 'pr' ? { url: w.prUrl, detail: w.detail } : undefined })
  }
  return out
}

/** The messages an agent sent or was sent, oldest first. */
export function messagesOf(messages: Record<string, Message>, agentId: string): Message[] {
  return Object.values(messages)
    .filter((m) => m.toId === agentId || m.from?.id === agentId)
    .sort(compareMessages)
}

const ONLY_YOU: Record<string, string> = {
  hands: en('Only you can do this.'),
  brake: en('You asked to decide this.'),
  outward: en("Public or can't be undone."),
  refusal: en('You may have refused this.'),
  choice: en('Your choice.'),
}

/** Why a lead's question needs the user, and how the run goes on without the answer. Empty for one that says neither. */
export function askedWhy(m: Message): string {
  const out: string[] = []
  if (m.only && ONLY_YOU[m.only]) out.push(tr(ONLY_YOU[m.only]!))
  if (m.default) out.push(t('Without an answer: {default}', { default: m.default }))
  if (m.meanwhile) out.push(t('Meanwhile: {meanwhile}', { meanwhile: m.meanwhile }))
  return out.join(' ')
}

export const MESSAGE_LABEL: Record<MessageType, string> = {
  [MessageType.UNSPECIFIED]: en('Message'),
  [MessageType.TASK]: en('Task'),
  [MessageType.PLAN]: en('Plan'),
  [MessageType.QUESTION]: en('Question'),
  [MessageType.NOTIFY]: en('Notification'),
  [MessageType.ANSWER]: en('Answer'),
  [MessageType.DONE]: en('Report'),
  [MessageType.FAILED]: en('Failed'),
  [MessageType.INFO]: en('Info'),
  [MessageType.WAIT]: en('Waiting'),
}

/** A held tool prompt the daemon keeps for the agent's lead (`mesh permission`): the lead answers it, so it is not the user's until the hold ends. */
export const heldForLead = (p: { forUser?: boolean; parentId?: string }): boolean => !p.forUser && !!p.parentId

/**
 * What waits on the user, as the number every place shows (the list, the host's badge, the tray): the host's waiting rows, with
 * an agent stopped at a prompt the host holds counted once, as the prompt it is, a prompt held for the agent's lead left out (the
 * lead answers it; the host tells the user if it goes unanswered), and a held prompt of an agent the app doesn't have yet left out.
 */
export function waitingCount(rows: WaitingRow[], permissions: Array<{ agentId: string; forUser?: boolean; parentId?: string }>, runs: Record<string, Run>, agents: Record<string, Agent>): number {
  const held = new Set(permissions.map((p) => p.agentId))
  const items = joinWaiting(rows, runs, agents).filter((w) => !(w.kind === 'input' && held.has(w.agent.id)))
  return items.length + permissions.filter((p) => agents[p.agentId] && !heldForLead(p)).length
}
