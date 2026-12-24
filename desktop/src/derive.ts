import { holdsOnItsOwn } from './active'
import { compareMessages } from './order'
import { AgentPhase, AgentRole, AgentState, MessageType, RunStatus, type Agent, type Message, type Run } from './gen/agentmesh/v1/types_pb'
import { AgentWaitKind, WaitingKind, type AgentWait, type Waiting as WaitingRow } from './gen/agentmesh/v1/mesh_pb'

export interface TreeNode {
  agent: Agent
  children: TreeNode[]
}

export interface RunTree {
  run: Run
  roots: TreeNode[]
  /** Agents of the run that need the user: asking for input. */
  needsInput: number
  /** Agents still alive. */
  live: number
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
 * Each run as a tree: the lead (an agent with no parent in the run) on top, its workers under it, their read-only
 * agents under those. A run's agents whose parent isn't known are roots too, so nothing disappears.
 */
export function buildTrees(runs: Record<string, Run>, agents: Record<string, Agent>): RunTree[] {
  const byRun = new Map<string, Agent[]>()
  for (const a of Object.values(agents)) byRun.set(a.runId, [...(byRun.get(a.runId) ?? []), a])
  const trees: RunTree[] = []
  for (const run of Object.values(runs)) {
    const members = byRun.get(run.id) ?? []
    const known = new Set(members.map((a) => a.id))
    const kids = new Map<string, Agent[]>()
    const roots: Agent[] = []
    for (const a of members) {
      // A standby planner hangs under its executor, so `split` folds it into the executor's helpers.
      const parent = isStandbyPlanner(a, agents) && known.has(a.executorId) ? a.executorId : a.parentId
      if (parent && known.has(parent)) kids.set(parent, [...(kids.get(parent) ?? []), a])
      else roots.push(a)
    }
    // Built once per agent, so a parent loop in corrupt data can't recurse forever.
    const seen = new Set<string>()
    const node = (a: Agent): TreeNode => {
      seen.add(a.id)
      return { agent: a, children: (kids.get(a.id) ?? []).filter((c) => !seen.has(c.id)).sort(order).map(node) }
    }
    const nodes = roots.sort(order).map(node)
    // Agents in a parent loop are reached from no root: show each such group under its first agent.
    for (const a of [...members].sort(order)) if (!seen.has(a.id)) nodes.push(node(a))
    trees.push({
      run,
      roots: nodes,
      needsInput: members.filter((a) => a.state === AgentState.NEEDS_INPUT).length,
      live: members.filter((a) => a.state !== AgentState.EXITED && a.state !== AgentState.RETIRED).length,
    })
  }
  // Runs needing the user first, then open before closed, then the newest.
  return trees.sort(
    (a, b) =>
      Number(b.needsInput > 0) - Number(a.needsInput > 0) ||
      Number(a.run.status === RunStatus.CLOSED) - Number(b.run.status === RunStatus.CLOSED) ||
      runTime(b.run) - runTime(a.run),
  )
}

const runTime = (r: Run) => Number(r.createdAt?.seconds ?? 0n)

/**
 * How many agents of a lead's run it is waiting on: 0 unless the lead itself is idle. An agent counts while it works or
 * starts, or is idle on a background command (a gate) or a wait it declared; one that waits for a message, an answer, or
 * has reported owes nothing. A lead that is idle with this above 0 is not paused: it is waiting on its workers.
 */
export function workersBusy(lead: Pick<Agent, 'id' | 'runId' | 'role' | 'plain' | 'state'>, agents: Record<string, Agent>, waits: Record<string, AgentWait>): number {
  if (!isLead(lead) || lead.state !== AgentState.IDLE) return 0
  let n = 0
  for (const a of Object.values(agents)) {
    // The agents of another run it leads have it as their parent.
    if (a.id === lead.id || (a.runId !== lead.runId && a.parentId !== lead.id)) continue
    // A quiet one is still waited on; a mirror also reads as unknown when its host can't be reached, so none counts.
    const quiet = a.state === AgentState.UNKNOWN && !a.needsInput && !a.remoteId
    if (a.state === AgentState.WORKING || quiet || a.state === AgentState.STARTING || (a.state === AgentState.IDLE && holdsOnItsOwn(waits[a.id]))) n++
  }
  return n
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

/** A background agent: everything of a run that is neither its lead nor a change worker (an asker, a reviewer, any other role). */
export const isBackground = (a: Pick<Agent, 'role' | 'plain'>) => !a.plain && a.role !== AgentRole.ROOT && a.role !== AgentRole.WORKER

/**
 * What a background agent is, in words: Planner, Asker, Researcher, Reviewer, Security review or Relay step N. The daemon writes the fixed opening of
 * a reviewer's `about` ("Security review of #N", "Relay step K of #N": `reviewAbout` in `about.go`), so the label reads that
 * opening only, never free text.
 */
export function backgroundLabel(a: Pick<Agent, 'role' | 'plain' | 'about' | 'phase' | 'executorId' | 'state'>): string {
  if (a.phase === AgentPhase.PLANNING && a.executorId && a.state !== AgentState.NEEDS_INPUT && a.state !== AgentState.ERROR) return 'Planner'
  if (a.role === AgentRole.REVIEWER) {
    if (a.about.startsWith('Security review of #')) return 'Security review'
    const relay = /^Relay step (\d+) of #/.exec(a.about)
    return relay ? `Relay step ${relay[1]}` : 'Reviewer'
  }
  if (a.role === AgentRole.RESEARCHER) return 'Researcher'
  return a.role === AgentRole.ASKER ? 'Asker' : 'Agent'
}

/** What a background agent works on, where its `about` says: "PR #522" for a reviewer, the question for an asker, the research topic for a researcher. */
export function backgroundSubject(a: Pick<Agent, 'role' | 'about'>): string {
  const about = a.about.trim()
  if (a.role === AgentRole.REVIEWER) {
    const pr = /^(?:Security review|Relay step \d+|Review) of (#\d+)(, a later round)?/.exec(about)
    return pr ? `PR ${pr[1]}${pr[2] ?? ''}` : about
  }
  return about.replace(/^Question: /, '').replace(/^Research: /, '')
}

export const ROLE_LABEL: Record<AgentRole, string> = {
  [AgentRole.UNSPECIFIED]: 'agent',
  [AgentRole.ROOT]: 'lead',
  [AgentRole.WORKER]: 'worker',
  [AgentRole.ASKER]: 'asker',
  [AgentRole.REVIEWER]: 'reviewer',
  [AgentRole.RESEARCHER]: 'researcher',
}

/** What an agent is, in a word: a plain agent is an "agent", not a "lead". */
export const roleLabel = (a: Pick<Agent, 'role' | 'plain'>): string => (a.plain ? 'agent' : (ROLE_LABEL[a.role] ?? 'agent'))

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
 * What an idle agent waits on, in words (`GetAgentProgress`'s wait): its background job, a wait it declared (with when it
 * ends), a dialog on its screen, the answer to its question or plan, nothing after a report, or a message, from whom when the
 * host says.
 */
export function waitSentence(w: AgentWait): string {
  const cut = (s: string) => (s.length > 60 ? `${s.slice(0, 59)}…` : s)
  switch (w.kind) {
    case AgentWaitKind.BACKGROUND:
      return w.detail ? `Waiting on its background job: ${cut(w.detail)}` : 'Waiting on a background job'
    case AgentWaitKind.DECLARED: {
      const end = w.until ? new Date(Number(w.until.seconds) * 1000) : undefined
      const time = end?.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
      // Another day than today says which, so a deadline tomorrow does not read as one already past.
      // The host ends a wait at its deadline; a deadline past by the time the client reads (between polls) says nothing.
      const until = end && time && end.getTime() > Date.now() ? (end.toDateString() === new Date().toDateString() ? time : `${end.toLocaleDateString([], { month: 'short', day: 'numeric' })} ${time}`) : ''
      return `Waiting${w.detail ? `: ${cut(w.detail)}` : ''}${until ? `, until ${until}` : ''}`
    }
    case AgentWaitKind.ANSWER:
      return `Asked ${w.from || 'its parent'}, waiting for the answer`
    case AgentWaitKind.REPORTED:
      return `Reported to ${w.from || 'its parent'}, nothing owed`
    case AgentWaitKind.DIALOG:
      return 'Stopped at a dialog in its terminal'
    default:
      return !w.from || w.from === 'user' ? 'Idle, waiting for you' : `Idle, waiting for a task from ${w.from}`
  }
}

/** One plain sentence for an agent's state; an idle one says what it waits on when the host's `wait` is known. */
export function statusSentence(a: Agent, wait?: AgentWait, workers = 0): string {
  // A dialog says more than "starting up" or whom it waits for: nothing goes on until someone answers it.
  if (wait?.kind === AgentWaitKind.DIALOG && (a.state === AgentState.IDLE || a.state === AgentState.STARTING)) return waitSentence(wait)
  switch (a.state) {
    case AgentState.STARTING:
      return 'Starting up'
    case AgentState.IDLE:
      if (workers > 0) return `Waiting on ${workers} ${workers === 1 ? 'worker' : 'workers'}`
      return wait ? waitSentence(wait) : 'Idle, waiting for a message'
    case AgentState.WORKING:
      return 'Working'
    case AgentState.NEEDS_INPUT: {
      const why = a.stateDetail ? `: ${a.stateDetail}` : ''
      return a.needsInput > 1 ? `Needs you (${a.needsInput})${why}` : `Needs you${why}`
    }
    case AgentState.EXITED:
      switch (exitKind(a)) {
        case 'stopped':
          return 'Stopped'
        case 'finished':
          return 'Finished'
        default:
          // The host says why when it can (`reopen failed: …`, `launch failed: …`); exit code -1 with nothing said is a lost terminal.
          if (a.stateDetail && a.stateDetail !== 'lost' && a.stateDetail !== 'exited') return `Exited: ${a.stateDetail}`
          return a.stateDetail === 'lost' || a.exitCode < 0 ? 'Lost: its terminal is gone' : `Exited with code ${a.exitCode}`
      }
    case AgentState.UNKNOWN:
      return 'Quiet for a while: state unknown'
    case AgentState.RETIRED:
      return 'Retired: stopped on purpose, a message wakes it'
    case AgentState.LIMITED:
      return `Hit a usage limit${a.stateDetail ? `: ${a.stateDetail}` : ''}; switch it to another model to go on`
    case AgentState.ERROR:
      return `Its last turn ended in an error${a.stateDetail ? `: ${a.stateDetail}` : ''}`
    default:
      return 'Unknown'
  }
}

/** Shows `a/b` as the repo's folder name. */
export function repoName(repo: string): string {
  const parts = repo.replace(/[/\\]+$/, '').split(/[/\\]/)
  return parts[parts.length - 1] || repo
}

/** The repos agents on this host work in, most recent first: what the spawn form offers. */
export function knownRepos(agents: Record<string, Agent>): string[] {
  const seen = new Map<string, number>()
  for (const a of Object.values(agents)) seen.set(a.repo, Math.max(seen.get(a.repo) ?? 0, ts(a)))
  return [...seen.entries()].filter(([r]) => r).sort((a, b) => b[1] - a[1]).map(([r]) => r)
}

/** A folder as one spelling: no repeated or trailing slashes ("/" stays "/"). */
export const cleanPath = (p: string) => {
  const c = p.replace(/\/{2,}/g, '/').replace(/\/+$/, '')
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

/** Where a button that jumps to a thing the user is wanted at goes: one place for the list's rows, the Activity list and the like. */
export type JumpTarget =
  | { kind: 'message'; agentId: string; messageId: string }
  | { kind: 'chat' | 'terminal' | 'pr'; agentId: string }

/** The place a waiting row is: its message's card (in the chat), the agent's terminal, or the pull request (its owner, with the side panel). */
export function waitingTarget(w: Waiting): JumpTarget {
  if (w.kind === 'pr') return { kind: 'pr', agentId: w.agent.id }
  if (w.kind === 'input') return { kind: 'terminal', agentId: w.agent.id }
  return w.message ? { kind: 'message', agentId: w.agent.id, messageId: w.message.id } : { kind: 'chat', agentId: w.agent.id }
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

export const MESSAGE_LABEL: Record<MessageType, string> = {
  [MessageType.UNSPECIFIED]: 'Message',
  [MessageType.TASK]: 'Task',
  [MessageType.PLAN]: 'Plan',
  [MessageType.QUESTION]: 'Question',
  [MessageType.NOTIFY]: 'Notification',
  [MessageType.ANSWER]: 'Answer',
  [MessageType.DONE]: 'Report',
  [MessageType.FAILED]: 'Failed',
  [MessageType.INFO]: 'Info',
  [MessageType.WAIT]: 'Waiting',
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

/**
 * When a message was said, compact for the chat: the time of day ("14:32") for today, the day and time ("Nov 30, 14:32") for an
 * earlier day, with the year when it is not this one. Local time, in the system's own format; the full date and time is the
 * element's title.
 */
export function messageTime(at: number, now: number): string {
  const d = new Date(at)
  const n = new Date(now)
  const time: Intl.DateTimeFormatOptions = { hour: '2-digit', minute: '2-digit' }
  if (d.toDateString() === n.toDateString()) return d.toLocaleTimeString([], time)
  return d.toLocaleString([], { month: 'short', day: 'numeric', ...(d.getFullYear() !== n.getFullYear() && { year: 'numeric' }), ...time })
}
