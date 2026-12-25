import { exitKind, isLead, isStandbyPlanner } from '@/derive'
import { AgentWaitKind, type AgentWait } from '@/gen/agentmesh/v1/mesh_pb'
import { PermissionKind } from '@/gen/agentmesh/v1/mesh_pb'
import { AgentPhase, AgentRole, AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { en } from '@/lang'
import type { HostState } from '@/store'
import type { ToolCall } from '@/transcript'
import { isAlive, shortName, waitUntil, type Lead, type Lists } from './lists'

/** What the host's records are called (`app/crates/client/src/words.rs`, `chat.rs`). */

const DAY = 20 * 3_600_000
const clock = (at: Date) => at.toLocaleTimeString('en-GB', { hour: '2-digit', minute: '2-digit' })
const day = (at: Date, year = false) => at.toLocaleDateString('en-GB', { day: 'numeric', month: 'short', ...(year ? { year: 'numeric' } : {}) })

/** The clock within a day either way, else the day. */
export const shortTime = (ms: number): string => (ms <= 0 ? '' : Math.abs(ms - Date.now()) < DAY ? clock(new Date(ms)) : day(new Date(ms)))

/** What stands beside a message: the clock, with the day when it isn't today. */
export function saidAt(ms: number): string {
  if (ms <= 0) return ''
  const [at, now] = [new Date(ms), new Date()]
  if (at.toDateString() === now.toDateString()) return clock(at)
  return `${day(at, at.getFullYear() !== now.getFullYear())}, ${clock(at)}`
}

export function roleName(a: Agent): string {
  switch (a.role) {
    case AgentRole.RESEARCHER: return 'Researcher'
    case AgentRole.REVIEWER: return 'Reviewer'
    case AgentRole.ASKER: return 'Asker'
    case AgentRole.ROOT: return a.plain ? 'Agent' : 'Lead'
    default: return a.phase === AgentPhase.PLANNING ? 'Planner' : 'Builder'
  }
}

/** The agent an idle one waits on, when it is known here. */
export const waitedOn = (s: HostState, w: AgentWait): Agent | undefined => s.agents[w.fromId] ?? (w.from ? Object.values(s.agents).find((x) => x.name === w.from) : undefined)
/** What an agent is called: its title, its run's when it leads one, else its short name. */
export const titleOf = (s: HostState, a: Agent): string => (!a.title && a.role === AgentRole.ROOT && s.runs[a.runId]?.title) || shortName(a)

/** What an agent does, in a word or a few: never the tool it is in. */
export function doing(s: HostState, lists: Lists, a: Agent): string {
  const view = lists.views[a.id]
  const wait = s.agentWaits[a.id]
  const on = (w: AgentWait) => {
    if (w.from === 'user') return en('Waiting on you')
    const o = waitedOn(s, w)
    if (o && isLead(o) && o.id === a.parentId) return en('Waiting on the lead')
    return o || w.from ? en('Waiting on {agent}', { agent: o ? titleOf(s, o) : w.from }) : en('Waiting')
  }
  if (view?.stage === 'needs') return 'Needs you'
  // Its builder carries the plan out; it is there for questions about it.
  if (a.state === AgentState.IDLE && isStandbyPlanner(a, s.agents)) return 'Planned'
  if (!isAlive(a) && !a.pendingReopen) return lastWord(s, lists, a)[0]
  if (view?.stage === 'failed') return 'Failed'
  if (a.state === AgentState.LIMITED) return 'At a limit'
  if (a.state === AgentState.STARTING) return 'Starting'
  if (view?.stage === 'done' || a.state === AgentState.EXITED || a.state === AgentState.RETIRED) return 'Finished'
  if (a.state === AgentState.UNKNOWN) return 'Quiet'
  // Of no kind: what it waits on is not known yet, and it keeps the word of its turn.
  if (a.state === AgentState.IDLE && wait?.kind !== AgentWaitKind.UNSPECIFIED) {
    const agents = view?.workers ?? 0
    if (wait?.kind === AgentWaitKind.AGENTS && agents <= 1 && wait.from) return on(wait)
    if (agents > 0) return agents === 1 ? en('Waiting on 1 agent') : en('Waiting on {n} agents', { n: agents })
    switch (wait?.kind) {
      case AgentWaitKind.DIALOG: return 'Needs you'
      case AgentWaitKind.BACKGROUND: return view?.stage === 'checks' ? 'Checks' : 'Waiting on a job'
      case AgentWaitKind.DECLARED: return waitUntil(wait) ? `Continues ${shortTime(waitUntil(wait)!)}` : on(wait)
      case AgentWaitKind.ANSWER: return on(wait)
      case AgentWaitKind.SUBAGENT: return en('Waiting on a subagent')
      case AgentWaitKind.ASK: return wait.from ? on(wait) : en('Waiting for an answer')
      case AgentWaitKind.QUEUED: return en('Waiting in a queue')
      case AgentWaitKind.NEXT_TASK: return en('Waiting to start its next task')
      case AgentWaitKind.CONTINUING: return en('Continuing')
      case AgentWaitKind.NO_REPORT: return en('No report yet')
      case AgentWaitKind.REPORTED: return 'Finished'
      default: return 'Idle'
    }
  }
  if (a.role === AgentRole.ASKER) return 'Answering'
  if (a.role === AgentRole.RESEARCHER) return 'Researching'
  if (a.role === AgentRole.REVIEWER) return 'Reviewing'
  if (view?.stage === 'planning') return 'Planning'
  if (a.role === AgentRole.ROOT) return 'Working'
  if (view?.stage === 'review') return 'Reviewing'
  if (view?.stage === 'checks') return 'Checks'
  return s.pullRequests[a.id]?.pullRequests.some((p) => p.state === 'open') ? 'Fixing' : 'Building'
}

/** The line under a lead's title: what it asks, when it goes on, or what it says it is doing. */
export function leadLine(s: HostState, lists: Lists, l: Lead): string {
  const a = l.agent
  if (!a) return ''
  const asked = s.permissions.find((p) => p.agentId === a.id && p.forUser)
  if (asked?.kind === PermissionKind.QUESTION) return asked.questions[0] ? `Asks: ${asked.questions[0].question}` : 'Asks you'
  if (asked?.kind === PermissionKind.PLAN) return 'Plan to approve'
  if (asked) return 'Needs you'
  if (lists.views[a.id]?.bucket === 'working' && l.run.headline) return l.run.headline
  return doing(s, lists, a)
}

/** How a finished agent's work ended, and whether it ended well. */
export function lastWord(s: HostState, lists: Lists, a: Agent): [string, boolean] {
  const prs = s.pullRequests[a.id]?.pullRequests ?? []
  const view = lists.views[a.id]
  const exit = a.state === AgentState.EXITED ? exitKind(a) : undefined
  if (prs.some((p) => p.state === 'merged')) return ['Merged', true]
  if (view?.stage === 'failed' || exit === 'failed') return ['Failed', false]
  if (a.stateDetail.startsWith('retired at its usage limit')) return ['At a limit', false]
  // Its plan was handed to the agent that builds it.
  if (a.phase === AgentPhase.PLANNING && a.executorId) return ['Planned', true]
  if (exit === 'stopped' || view?.cutShort) return ['Stopped', false]
  if (prs.some((p) => p.state === 'open')) return ['Pull request open', true]
  return [a.role === AgentRole.ASKER ? 'Answered' : a.role === AgentRole.REVIEWER ? 'Reviewed' : a.role === AgentRole.RESEARCHER ? 'Researched' : 'Finished', true]
}

/** How many agents ended, those that failed apart: "3 done, 1 failed". */
export const endedWords = (ended: number, failed: number): string => [ended > failed && `${ended - failed} done`, failed > 0 && `${failed} failed`].filter(Boolean).join(', ')

export const leadTitle = (l: Lead, lists: Lists): string => (l.run.setup ? 'Operator' : l.run.title || (l.agent && lists.views[l.agent.id]?.name) || 'New run')

type Deed = 'run' | 'read' | 'edit' | 'search' | 'web' | 'ask' | 'plan' | 'question' | 'other'
const TOOLS: Record<Exclude<Deed, 'other'>, string> = {
  run: 'bash bashoutput shell exec_command run_command run_terminal_command write_stdin',
  read: 'read view_file read_file view_image list list_dir',
  edit: 'edit write multiedit notebookedit apply_patch patch strreplace write_to_file replace_file_content multi_replace_file_content',
  search: 'grep glob grep_search find_by_name codebase_search',
  web: 'webfetch websearch web_search read_url_content search_web',
  ask: 'task agent sendmessage',
  plan: 'todowrite todo_write updatetodos update_todo taskcreate taskupdate update_plan exitplanmode',
  question: 'askuserquestion question ask_question request_user_input',
}
const DEEDS = new Map(Object.entries(TOOLS).flatMap(([deed, tools]) => tools.split(' ').map((t) => [t, deed as Deed])))
const deedOf = (tool: string): Deed => DEEDS.get(tool.toLowerCase()) ?? 'other'
const NOW: Record<Deed, string> = {
  run: 'Running a command', read: 'Reading files', edit: 'Editing files', search: 'Searching the code', web: 'Looking online',
  ask: 'Working with agents', plan: 'Updating the plan', question: 'Asking you', other: 'Using a tool',
}
const DONE: Record<Deed, [string, string]> = {
  run: ['ran a command', 'ran # commands'], read: ['read a file', 'read # files'], edit: ['made an edit', 'made # edits'], search: ['searched the code', 'searched the code # times'],
  web: ['looked online', 'looked online # times'], ask: ['asked an agent', 'asked agents # times'], plan: ['updated the plan', 'updated the plan # times'],
  question: ['asked you a question', 'asked you # questions'], other: ['used a tool', 'used # tools'],
}

/** What an agent does while it is in a tool. */
export const toolNow = (tool: string): string => NOW[deedOf(tool)]
/** The host's note of what an agent is in: a tool's bare name in words, anything else as it is. */
export const noteLine = (detail: string): string => (DEEDS.has(detail.toLowerCase()) ? toolNow(detail) : detail)

/** "Ran 2 commands, read a file". */
export function toolsLine(calls: ToolCall[]): string {
  const counts = new Map<Deed, number>()
  for (const c of calls) counts.set(deedOf(c.tool), (counts.get(deedOf(c.tool)) ?? 0) + 1)
  const text = [...counts].map(([d, n]) => (n === 1 ? DONE[d][0] : DONE[d][1].replace('#', String(n)))).join(', ')
  return text.charAt(0).toUpperCase() + text.slice(1)
}
export const toolLine = (c: ToolCall): string => toolsLine([c])

const VERB: Partial<Record<Deed, string>> = { run: 'Ran', read: 'Read', edit: 'Edited', search: 'Searched', web: 'Looked up', ask: 'Asked' }
/** One use of a tool with what it was used on: "Ran go test ./...", "Edited lists.ts". */
export function deedLine(tool: string, input: string): string {
  const deed = deedOf(tool)
  const once = DONE[deed][0].replace(/^./, (c) => c.toUpperCase())
  const what = input.split('\n').map((l) => l.trim()).find(Boolean)?.slice(0, 160) ?? ''
  const verb = VERB[deed]
  if (!verb || !what || /^[{[]/.test(what)) return once
  // A path is known by its end.
  return `${verb} ${deed === 'read' || deed === 'edit' ? what.split(/[/\\]/).pop() : what}`
}
