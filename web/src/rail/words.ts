import { exitKind, isLead, isStandbyPlanner } from '@/derive'
import { timestampMs } from '@bufbuild/protobuf/wkt'
import { AgentWaitKind, type AgentWait } from '@/gen/agentmesh/v1/mesh_pb'
import { PermissionKind } from '@/gen/agentmesh/v1/mesh_pb'
import { AgentPhase, AgentRole, AgentState, type Agent, StartWaitKind, type StartWait } from '@/gen/agentmesh/v1/types_pb'
import type { HostState } from '@/store'
import type { ToolCall } from '@/transcript'
import { isAlive, shortName, waitUntil, type Lead, type Lists } from './lists'
import { currentLanguage, en, t, tn, tr } from '@/lang'

/** What the host's records are called (`app/crates/client/src/words.rs`, `chat.rs`). */

const DAY = 20 * 3_600_000
const locale = () => (currentLanguage() === 'en' ? 'en-GB' : currentLanguage())
const clock = (at: Date) => at.toLocaleTimeString(locale(), { hour: '2-digit', minute: '2-digit' })
const day = (at: Date, year = false) => at.toLocaleDateString(locale(), { day: 'numeric', month: 'short', ...(year ? { year: 'numeric' } : {}) })

/** The clock within a day either way, else the day. */
export const shortTime = (ms: number): string => (ms <= 0 ? '' : Math.abs(ms - Date.now()) < DAY ? clock(new Date(ms)) : day(new Date(ms)))

/** What stands beside a message: the clock, with the day when it isn't today. */
export function saidAt(ms: number): string {
  if (ms <= 0) return ''
  const [at, now] = [new Date(ms), new Date()]
  if (at.toDateString() === now.toDateString()) return clock(at)
  return `${day(at, at.getFullYear() !== now.getFullYear())}, ${clock(at)}`
}

/** Why a start waits for room on its computer, and the numbers it waits on (empty where there are none). */
export function waitWords(w: StartWait): [string, string] {
  const short = t('This computer is short of memory.')
  const gb = (mb: bigint) => (Number(mb) / 1024).toFixed(1)
  if (w.kind === StartWaitKind.PRESSURE) return [short, t('Memory pressure {now}%, starts below {limit}%', { now: Math.round(w.pressure), limit: Math.round(w.pressureMax) })]
  if (w.kind === StartWaitKind.MEMORY) return [short, t('{left} GB of memory left, starts at {need} GB', { left: gb(w.freeMb), need: gb(w.needMb) })]
  if (w.kind === StartWaitKind.AGENTS) return [t('This computer runs as many agents as it may.'), w.cap > 0 ? t('{n} of {cap} agents are running, starts when one stops', { n: w.agents, cap: w.cap }) : '']
  return [w.text, '']
}

export function roleName(a: Agent): string {
  switch (a.role) {
    case AgentRole.RESEARCHER: return t('Researcher')
    case AgentRole.REVIEWER: return t('Reviewer')
    case AgentRole.ASKER: return t('Asker')
    case AgentRole.ROOT: return a.plain ? t('Agent') : t('Lead')
    default: return a.phase === AgentPhase.PLANNING ? t('Planner') : t('Builder')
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
    return o || w.from ? en('Waiting on {who}', { who: o ? titleOf(s, o) : w.from }) : en('Waiting')
  }
  if (view?.stage === 'needs') return en('Needs you')
  // Its builder carries the plan out; it is there for questions about it.
  if (a.state === AgentState.IDLE && isStandbyPlanner(a, s.agents)) return en('Planned')
  if (!isAlive(a) && !a.pendingReopen) return lastWord(s, lists, a)[0]
  if (view?.stage === 'failed') return en('Failed')
  if (a.state === AgentState.LIMITED) return en('At a limit')
  if (a.state === AgentState.STARTING) return en('Starting')
  if (view?.stage === 'done' || a.state === AgentState.EXITED || a.state === AgentState.RETIRED) return en('Finished')
  if (a.state === AgentState.UNKNOWN) return en('Quiet')
  // Of no kind: what it waits on is not known yet, and it keeps the word of its turn.
  if (a.state === AgentState.IDLE && wait?.kind !== AgentWaitKind.UNSPECIFIED) {
    const agents = view?.workers ?? 0
    if (wait?.kind === AgentWaitKind.AGENTS && agents <= 1 && wait.from) return on(wait)
    if (agents > 0) return agents === 1 ? en('Waiting on 1 agent') : en('Waiting on {n} agents', { n: agents })
    switch (wait?.kind) {
      case AgentWaitKind.DIALOG: return en('Needs you')
      case AgentWaitKind.BACKGROUND: return view?.stage === 'checks' ? en('Checks') : en('Waiting on a job')
      case AgentWaitKind.DECLARED: return waitUntil(wait) ? en('Continues {time}', { time: shortTime(waitUntil(wait)!) }) : on(wait)
      case AgentWaitKind.ANSWER: return on(wait)
      case AgentWaitKind.SUBAGENT: return en('Waiting on a subagent')
      case AgentWaitKind.ASK: return en('Waiting for an answer')
      case AgentWaitKind.QUEUED: return en('Waiting in a queue')
      case AgentWaitKind.NEXT_TASK: return en('Next task queued')
      case AgentWaitKind.CONTINUING: return en('Continuing')
      case AgentWaitKind.NO_REPORT: return en('No report yet')
      case AgentWaitKind.PROMISE: return on(wait)
      case AgentWaitKind.REPORTED: return en('Finished')
      default: return en('Idle')
    }
  }
  if (a.role === AgentRole.ASKER) return en('Answering')
  if (a.role === AgentRole.RESEARCHER) return en('Researching')
  if (a.role === AgentRole.REVIEWER) return en('Reviewing')
  if (view?.stage === 'planning') return en('Planning')
  if (a.role === AgentRole.ROOT) return en('Working')
  if (view?.stage === 'review') return en('Reviewing')
  if (view?.stage === 'checks') return en('Checks')
  return s.pullRequests[a.id]?.pullRequests.some((p) => p.state === 'open') ? en('Fixing') : en('Building')
}

/** The line under a lead's title: what it asks, when it goes on, or what it says it is doing. */
export function leadLine(s: HostState, lists: Lists, l: Lead): string {
  const a = l.agent
  if (!a) return ''
  const asked = s.permissions.find((p) => p.agentId === a.id && p.forUser)
  if (asked?.kind === PermissionKind.QUESTION) return asked.questions[0] ? t('Asks: {question}', { question: asked.questions[0].question }) : t('Asks you')
  if (asked?.kind === PermissionKind.PLAN) return t('Plan to approve')
  if (asked) return t('Needs you')
  // A declared wait with a deadline outranks the last chat line, as on the desktop.
  const wait = s.agentWaits[a.id]
  if (a.state === AgentState.IDLE && wait?.kind === AgentWaitKind.DECLARED && waitUntil(wait)) return t('Continues {time}', { time: shortTime(waitUntil(wait)!) })
  const last = s.leadLastMessages[a.id]
  if (last?.line && last.at && (!l.run.headlineAt || timestampMs(last.at) >= timestampMs(l.run.headlineAt))) return last.line
  if (lists.views[a.id]?.bucket === 'working' && l.run.headline) return l.run.headline
  return tr(doing(s, lists, a))
}

/** How a finished agent's work ended, and whether it ended well. */
export function lastWord(s: HostState, lists: Lists, a: Agent): [string, boolean] {
  const prs = s.pullRequests[a.id]?.pullRequests ?? []
  const view = lists.views[a.id]
  const exit = a.state === AgentState.EXITED ? exitKind(a) : undefined
  if (prs.some((p) => p.state === 'merged')) return [en('Merged'), true]
  if (view?.stage === 'failed' || exit === 'failed') return [en('Failed'), false]
  if (a.stateDetail.startsWith('retired at its usage limit')) return [en('At a limit'), false]
  // Its plan was handed to the agent that builds it.
  if (a.phase === AgentPhase.PLANNING && a.executorId) return [en('Planned'), true]
  if (exit === 'stopped' || view?.cutShort) return [en('Stopped'), false]
  if (prs.some((p) => p.state === 'open')) return [en('Pull request open'), true]
  return [a.role === AgentRole.ASKER ? en('Answered') : a.role === AgentRole.REVIEWER ? en('Reviewed') : a.role === AgentRole.RESEARCHER ? en('Researched') : en('Finished'), true]
}

/** How many agents ended, those that failed apart: "3 done, 1 failed". */
export function endedWords(ended: number, failed: number): string {
  const done = ended - failed
  if (done > 0 && failed > 0) return t('{done} done, {failed} failed', { done, failed })
  if (done > 0) return tn('{n} done', '{n} done', done)
  if (failed > 0) return tn('{n} failed', '{n} failed', failed)
  return ''
}

export const leadTitle = (l: Lead, lists: Lists): string => (l.run.id === lists.operator?.run.id ? t('Operator') : l.run.title || (l.agent && lists.views[l.agent.id]?.name) || t('New run'))

type Deed = 'run' | 'read' | 'edit' | 'search' | 'web' | 'ask' | 'plan' | 'question' | 'other'
const TOOLS: Record<Exclude<Deed, 'other'>, string> = {
  // lang:ok: tool names
  run: 'bash bashoutput shell exec_command run_command run_terminal_command write_stdin',
  // lang:ok: tool names
  read: 'read view_file read_file view_image list list_dir',
  // lang:ok: tool names
  edit: 'edit write multiedit notebookedit apply_patch patch strreplace write_to_file replace_file_content multi_replace_file_content',
  // lang:ok: tool names
  search: 'grep glob grep_search find_by_name codebase_search',
  // lang:ok: tool names
  web: 'webfetch websearch web_search read_url_content search_web',
  // lang:ok: tool names
  ask: 'task agent sendmessage',
  // lang:ok: tool names
  plan: 'todowrite todo_write updatetodos update_todo taskcreate taskupdate update_plan exitplanmode',
  // lang:ok: tool names
  question: 'askuserquestion question ask_question request_user_input',
}
const DEEDS = new Map(Object.entries(TOOLS).flatMap(([deed, tools]) => tools.split(' ').map((t) => [t, deed as Deed])))
const deedOf = (tool: string): Deed => DEEDS.get(tool.toLowerCase()) ?? 'other'
const NOW: Record<Deed, string> = {
  run: en('Running a command'), read: en('Reading files'), edit: en('Editing files'), search: en('Searching the code'), web: en('Looking online'),
  ask: en('Working with agents'), plan: en('Updating the plan'), question: en('Asking you'), other: en('Using a tool'),
}
function donePhrase(deed: Deed, n: number): string {
  switch (deed) {
    case 'run': return tn('ran a command', 'ran {n} commands', n)
    case 'read': return tn('read a file', 'read {n} files', n)
    case 'edit': return tn('made an edit', 'made {n} edits', n)
    case 'search': return tn('searched the code', 'searched the code {n} times', n)
    case 'web': return tn('looked online', 'looked online {n} times', n)
    case 'ask': return tn('asked an agent', 'asked agents {n} times', n)
    case 'plan': return tn('updated the plan', 'updated the plan {n} times', n)
    case 'question': return tn('asked you a question', 'asked you {n} questions', n)
    case 'other': return tn('used a tool', 'used {n} tools', n)
  }
}
function doneOnce(deed: Deed): string {
  switch (deed) {
    case 'run': return t('Ran a command')
    case 'read': return t('Read a file')
    case 'edit': return t('Made an edit')
    case 'search': return t('Searched the code')
    case 'web': return t('Looked online')
    case 'ask': return t('Asked an agent')
    case 'plan': return t('Updated the plan')
    case 'question': return t('Asked you a question')
    case 'other': return t('Used a tool')
  }
}

/** What an agent does while it is in a tool. */
export const toolNow = (tool: string): string => tr(NOW[deedOf(tool)])
/** The host's note of what an agent is in: a tool's bare name in words, anything else as it is. */
export const noteLine = (detail: string): string => (DEEDS.has(detail.toLowerCase()) ? toolNow(detail) : detail)

/** "Ran 2 commands, read a file". */
export function toolsLine(calls: ToolCall[]): string {
  const counts = new Map<Deed, number>()
  for (const c of calls) counts.set(deedOf(c.tool), (counts.get(deedOf(c.tool)) ?? 0) + 1)
  const text = [...counts].map(([d, n]) => donePhrase(d, n)).join(', ')
  return text.charAt(0).toUpperCase() + text.slice(1)
}
export const toolLine = (c: ToolCall): string => toolsLine([c])

/** One use of a tool with what it was used on: "Ran go test ./...", "Edited lists.ts". */
export function deedLine(tool: string, input: string): string {
  const deed = deedOf(tool)
  const what = input.split('\n').map((l) => l.trim()).find(Boolean)?.slice(0, 160) ?? ''
  if (!what || /^[{[]/.test(what)) return doneOnce(deed)
  const target = deed === 'read' || deed === 'edit' ? what.split(/[/\\]/).pop() ?? what : what
  switch (deed) {
    case 'run': return t('Ran {what}', { what: target })
    case 'read': return t('Read {what}', { what: target })
    case 'edit': return t('Edited {what}', { what: target })
    case 'search': return t('Searched {what}', { what: target })
    case 'web': return t('Looked up {what}', { what: target })
    case 'ask': return t('Asked {what}', { what: target })
    default: return doneOnce(deed)
  }
}
