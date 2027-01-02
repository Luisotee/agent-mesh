import { createStore, type StoreApi } from 'zustand/vanilla'
import type { Account, Agent, Cursor, Device, Event, Message, Profile, QueuedPrompt, Run, RunDecision, Setting, SettingChanged, UserNotice } from './gen/agentmesh/v1/types_pb'
import { timestampFromMs, timestampMs, type Timestamp } from '@bufbuild/protobuf/wkt'
import { ActorClass } from './gen/agentmesh/v1/actor_pb'
import { AgentState, RunStatus } from './gen/agentmesh/v1/types_pb'
import { create, equals } from '@bufbuild/protobuf'
import { AgentStopSchema, AgentWaitKind, AgentWaitSchema, LeadLastMessageSchema, type AgentStop, type AgentWait, type AgentWaitRow, type HelloResponse, type LeadLastMessage, type Waiting as WaitingRow } from './gen/agentmesh/v1/mesh_pb'
import type { PendingPermission } from './gen/agentmesh/v1/mesh_pb'
import type { PermissionAnswer } from './gen/agentmesh/v1/types_pb'
import type { AgentPullRequests } from './gen/agentmesh/v1/pr_pb'
import type { ConnState, Frame } from './connection'

export interface LogLine {
  at: number
  text: string
}

/** One host as the app knows it: what its snapshot and event stream said, and the state of the connection. */
export interface HostState {
  conn: ConnState
  /** What the host last said about itself, kept while it is unreachable so the view doesn't change under the user. */
  daemon?: HelloResponse
  /** How far the host's clock is ahead of ours, in ms (negative: behind), from its last `Hello`. */
  clockSkewMs: number
  /** True once a snapshot or a resume arrived on the current connection. */
  synced: boolean
  runs: Record<string, Run>
  agents: Record<string, Agent>
  /** Every message seen: loaded with ListMessages, then added by events. */
  messages: Record<string, Message>
  /** How loading a run's stored messages went (`messages.ts`): they are read when a chat of the run is first shown. A run not in here wasn't asked for. */
  messageLoad: Record<string, MessageLoad>
  /** The host's settings with their schemas, by key: loaded with ListSettings, then kept by SettingChanged events. */
  settings: Record<string, Setting>
  /** The host's agent profiles (ListProfiles), reloaded when the `profiles` setting changes. */
  profiles: Profile[]
  /** Each installed CLI's accounts (ListAccounts), the implicit `default` first: read with the snapshot and by the Accounts screen (accounts emit no event). */
  accounts: Account[]
  /** What the host says waits on the user (ListWaiting), kept up to date by `refresh.ts`; empty until it first answers. */
  waiting: WaitingRow[]
  /** Every row the host listed, `for_user` or not: a plan or question the lead decides is still the user's to answer from its author's chat. */
  waitingAll: WaitingRow[]
  /** What each idle agent waits on (ListAgentWaits), by agent id, kept up to date by `refresh.ts`; empty until the host first answers (an agent with no entry is worded as waiting for a message). One of no kind: its turn has just ended and the host was not asked yet. */
  agentWaits: Record<string, AgentWait>
  /** Each lead's last completed chat entry (ListLeadLastMessages), by agent id: the lead row's line. Empty on an older host. */
  leadLastMessages: Record<string, LeadLastMessage>
  /** Why each agent at a limit or after a failed turn can't answer, by agent id: said with the waits, and gone once its state changes. */
  stops: Record<string, AgentStop>
  /** The host answered the last time it was asked for them. */
  waitsRead: boolean
  /** Each change worker's pull requests (ListPullRequests), by agent id: read at connect and every minute by `refresh.ts`, and kept by PullRequestChanged events; empty until the host first answers. */
  pullRequests: Record<string, AgentPullRequests>
  /** Why GitHub can't be read on the host (`no_gh`, `not_logged_in`), from the last ListPullRequests; empty when it can. */
  githubProblem: string
  /** The permission prompts held for agents' parents (ListPermissions), listed again by `refresh.ts` when a `PermissionChanged` event comes. */
  permissions: PendingPermission[]
  /** How held prompts were answered, oldest first, by run id: listed when a chat of the run is shown, then kept by `PermissionChanged` events. */
  answers: Record<string, PermissionAnswer[]>
  /** The lead's recorded decisions (`RecordDecision`), newest first, by run id: kept by `DecisionRecorded` events. */
  decisions: Record<string, RunDecision[]>
  /**
   * How many events each run saw that may change its overview: the open overview reads again (debounced) when it moves.
   * The host computes the overview from stored rows, so every event of the run is a reason to read, not a timer.
   */
  runEpoch: Record<string, number>
  /** Bumped when a project's own mode changes (that event is tied to no run): the run panel's project mode is read again. */
  modeEpoch: number
  /** Moves when the knowledge store or a secret changes: what shows them reads again. */
  storeEpoch: number
  /** The devices paired with the host (ListDevices, then DevicePaired and DeviceRevoked events), once it was asked. */
  devices: Device[]
  /** The pairing each device came through (a `DevicePaired` event's `pairingId`), by device id; a device with no entry is one whose event we didn't see, or from a host before the field. */
  pairedVia: Record<string, string>
  /** The prompts sent to an agent's chat that wait to be typed, by agent id, oldest first: read with ListPrompts when its chat is shown, then kept by the Prompt* events. */
  prompts: Record<string, QueuedPrompt[]>
  /** Ids of prompts the host said were typed or taken back: a listing or an answer older than that event never brings one back. */
  promptsDone: Record<string, true>
  /** How often an agent's queue changed here (an event, a send, a take-back): a listing asked before a change is not applied. */
  promptTouch: Record<string, number>
  /** Counts the snapshots: a resync (a reconnect, a daemon restart) may have changed what isn't in the events we saw, so views read again. */
  snapshots: number
  /** What the host decided to tell the user (`UserNotice` events), newest last, at most `MAX_ACTIVITY`: kept as they arrive on this connection. */
  activity: ActivityItem[]
  /** The message an event just told of: what a light runs for, without a walk through all of them. */
  sent?: Message
  /** The runs that are over were read since the last snapshot (`closed.ts`): until then an unknown agent may be one of theirs. */
  closedRead?: boolean
  /** How many closed runs' agents are not read (the older ones), and whether the last try to read them failed. */
  olderRuns?: number
  olderFailed?: boolean
  /** The newest notice the user has read, on any of their devices; none from a host that doesn't keep it. */
  activityRead?: bigint
  /** The notices the host keeps unread, oldest first; none from a host that doesn't keep the list, where what was read or cleared here is in `hidden`. */
  unread?: ActivityItem[]
  /** A person is at a computer other than this device (live only). */
  elsewhere?: boolean
  hidden?: Record<string, true>
  /** The settings the user or a lead changed (of an older host, the Operator), oldest first, at most `MAX_CHANGES`. */
  changes: SettingChange[]
  cursor?: Cursor
  log: LogLine[]
}

/** One entry of the Activity list: a notice the host made, `forUser` or not. */
export interface ActivityItem {
  seq: bigint
  /** The host's time of it, ms. */
  at: number
  notice: UserNotice
}

export const MAX_ACTIVITY = 200
/** The most unread notices kept, as the host keeps them. */
const MAX_UNREAD = 500

export interface SettingChange {
  seq: bigint
  at: number
  set: SettingChanged
}
const MAX_CHANGES = 100

const msOf = (t?: Timestamp) => (t ? Number(t.seconds) * 1000 + Math.floor(t.nanos / 1e6) : 0)

/** A change of the user's own or of a lead's (on a host from before General, the Operator's): what the daemon sets is its business. */
function changeOf(s: HostState, e: Event, setups?: Set<string>): SettingChange | undefined {
  if (e.payload.case !== 'settingChanged') return undefined
  const { class: by, runId = '' } = e.actor ?? {}
  const theirs = by === ActorClass.DEVICE || (by === ActorClass.ROOT && (!!s.daemon?.capabilities.includes('general') || setups?.has(runId) || !!s.runs[runId]?.setup))
  return theirs ? { seq: e.seq, at: msOf(e.time), set: e.payload.value } : undefined
}

/** Puts what the host's log held among what was heard since: the notices, and the changes of settings. `setups`: the Operator's runs. */
export function withHistory(s: HostState, events: Event[], setups: Set<string>): Partial<HostState> {
  const merged = <T extends { seq: bigint }>(old: T[], now: T[], most: number) => [...new Map([...old, ...now].map((x) => [x.seq, x])).values()].sort((a, b) => (a.seq < b.seq ? -1 : 1)).slice(-most)
  const told: ActivityItem[] = []
  const changes: SettingChange[] = []
  for (const e of events) {
    const change = changeOf(s, e, setups)
    if (change) changes.push(change)
    if (e.payload.case === 'userNotice') told.push({ seq: e.seq, at: msOf(e.time), notice: e.payload.value })
  }
  const activity = merged(told, s.activity, Infinity)
  // Of the notices with one tag only the last stands.
  const last = new Map(activity.filter((i) => i.notice.tag).map((i) => [i.notice.tag, i.seq]))
  return { activity: activity.filter((i) => !i.notice.tag || last.get(i.notice.tag) === i.seq).slice(-MAX_ACTIVITY), changes: merged(changes, s.changes, MAX_CHANGES) }
}

/** `loading` until the run's stored messages arrived once; `failed` when the last try did (a retry follows). */
export type MessageLoad = 'loading' | 'loaded' | 'failed'

export type HostStore = StoreApi<HostState>

/** The state without a run and everything held for it or its agents. */
export function dropRun(s: HostState, runId: string): HostState {
  const gone = new Set(Object.values(s.agents).filter((a) => a.runId === runId).map((a) => a.id))
  return {
    ...s,
    runs: without(s.runs, (id) => id === runId),
    agents: without(s.agents, (id) => gone.has(id)),
    messages: without(s.messages, (_, m) => m.runId === runId),
    messageLoad: without(s.messageLoad, (id) => id === runId),
    prompts: without(s.prompts, (id) => gone.has(id)),
    pullRequests: without(s.pullRequests, (id) => gone.has(id)),
    leadLastMessages: without(s.leadLastMessages, (id) => gone.has(id)),
    unread: s.unread && only(s.unread, (i) => !gone.has(i.notice.agentId)),
    waiting: s.waiting.filter((w) => w.runId !== runId),
    waitingAll: s.waitingAll.filter((w) => w.runId !== runId),
    permissions: s.permissions.filter((p) => p.runId !== runId),
    decisions: without(s.decisions, (id) => id === runId),
    answers: without(s.answers, (id) => id === runId),
    runEpoch: without(s.runEpoch, (id) => id === runId),
  }
}

/** The state without some agents and what is held for them (their messages, queues and PR marks). */
export function dropAgents(s: HostState, gone: Set<string>): HostState {
  return {
    ...s,
    agents: without(s.agents, (id) => gone.has(id)),
    messages: without(s.messages, (_, m) => gone.has(m.from?.id ?? '') || gone.has(m.toId)),
    prompts: without(s.prompts, (id) => gone.has(id)),
    pullRequests: without(s.pullRequests, (id) => gone.has(id)),
    leadLastMessages: without(s.leadLastMessages, (id) => gone.has(id)),
    unread: s.unread && only(s.unread, (i) => !gone.has(i.notice.agentId)),
    waiting: s.waiting.filter((w) => !gone.has(w.agentId)),
    waitingAll: s.waitingAll.filter((w) => !gone.has(w.agentId)),
    permissions: s.permissions.filter((p) => !gone.has(p.agentId)),
    answers: Object.fromEntries(Object.entries(s.answers).map(([id, list]) => [id, list.filter((a) => !gone.has(a.agentId))])),
  }
}

const without = <T,>(o: Record<string, T>, drop: (k: string, v: T) => boolean) => Object.fromEntries(Object.entries(o).filter(([k, v]) => !drop(k, v)))

export function emptyHost(): HostState {
  return { conn: { kind: 'connecting' }, synced: false, runs: {}, agents: {}, messages: {}, messageLoad: {}, settings: {}, profiles: [], accounts: [], waiting: [], waitingAll: [], agentWaits: {}, leadLastMessages: {}, stops: {}, waitsRead: false, pullRequests: {}, githubProblem: '', permissions: [], answers: {}, decisions: {}, runEpoch: {}, modeEpoch: 0, storeEpoch: 0, devices: [], pairedVia: {}, prompts: {}, promptsDone: {}, promptTouch: {}, snapshots: 0, clockSkewMs: 0, activity: [], changes: [], log: [] }
}

const MAX_LOG = 200

/**
 * Applies one frame of the event stream. A snapshot replaces runs and agents (a resync); a resume keeps them;
 * an event changes one thing; an activity frame updates what a working agent is running. Pure, so the stream and its replay can be checked to give the same state.
 */
export function applyFrame(s: HostState, frame: Frame): HostState {
  switch (frame.case) {
    case 'snapshot': {
      // A run leaves the snapshot by closing (or being deleted): one held stays, as closed and with its agents, until the
      // runs that are over are read again (`closed.ts`).
      const open = new Set(frame.value.runs.map((r) => r.id))
      const runs: Record<string, Run> = {}
      for (const r of Object.values(s.runs)) if (!open.has(r.id)) runs[r.id] = r.status === RunStatus.CLOSED ? r : { ...r, status: RunStatus.CLOSED }
      for (const r of frame.value.runs) runs[r.id] = r
      const agents = Object.fromEntries(Object.entries(s.agents).filter(([, a]) => a.runId in runs && !open.has(a.runId)))
      for (const a of frame.value.agents) agents[a.id] = a
      // Messages of runs the host no longer lists go; those of the others stay (and are topped up by the loader).
      const messages = Object.fromEntries(Object.entries(s.messages).filter(([, m]) => m.runId in runs))
      const messageLoad = Object.fromEntries(Object.entries(s.messageLoad).filter(([id]) => id in runs))
      // The queues of agents the host no longer has go; the others are listed again by the views that show them.
      const prompts = Object.fromEntries(Object.entries(s.prompts).filter(([id]) => id in agents))
      return { ...s, synced: true, runs, agents, messages, messageLoad, prompts, snapshots: s.snapshots + 1, closedRead: false, activityRead: frame.value.activityRead?.seq, unread: frame.value.unread?.notices.flatMap((e) => (e.payload.case === 'userNotice' ? [{ seq: e.seq, at: msOf(e.time), notice: e.payload.value }] : [])), cursor: frame.value.cursor }
    }
    case 'resumed':
      return { ...s, synced: true }
    // The tool an agent is running, live only: kept where the agent's own state detail is, with the time of it.
    case 'activity': {
      const { agentId, detail, time } = frame.value
      return withAgent(s, agentId, (a) => (a.state === AgentState.WORKING ? { ...a, stateDetail: detail, lastActivity: time ?? a.lastActivity } : a))
    }
    case 'elsewhere':
      return { ...s, elsewhere: frame.value.present }
    case 'event':
      return applyEvent(s, frame.value)
    default:
      return s
  }
}

function applyEvent(s: HostState, e: Event): HostState {
  const cursor: Cursor = { $typeName: 'agentmesh.v1.Cursor', generation: e.generation, seq: e.seq }
  // What is new for the user and what they read change nothing a view reads again.
  if (e.payload.case === 'runNews') return withRun({ ...s, cursor }, e.runId, (r) => ({ ...r, newsSeq: e.seq }))
  if (e.payload.case === 'runUserWrote') {
    const at = e.payload.value.at
    return withRun({ ...s, cursor }, e.runId, (r) => ({ ...r, userWroteAt: at ?? r.userWroteAt }))
  }
  if (e.payload.case === 'readMarked') return e.payload.value.notices.length > 0 ? dropNotices({ ...s, cursor }, e.payload.value.notices) : markedRead({ ...s, cursor }, e.runId, e.payload.value.seq)
  // Every event of a run may change its overview (an agent's state, a plan, a report, a pull request): an open overview
  // reads it again, debounced, when this moves (never on a timer).
  const next: HostState = e.runId ? { ...s, cursor, runEpoch: { ...s.runEpoch, [e.runId]: (s.runEpoch[e.runId] ?? 0) + 1 } } : { ...s, cursor }
  const p = e.payload
  switch (p.case) {
    case 'runStarted':
      if (p.value.run) return { ...next, runs: { ...s.runs, [p.value.run.id]: p.value.run } }
      return next
    case 'permissionChanged':
      return p.value.answer ? { ...next, answers: withAnswers(s, p.value.answer.runId, [p.value.answer]) } : next
    case 'messageSent': {
      const m = p.value.message
      return m ? { ...next, messages: { ...s.messages, [m.id]: m }, sent: m } : next
    }
    case 'userNotice': {
      const at = msOf(e.time)
      // A later notice with the same tag replaces the earlier one (a decision or expiry clears the pending ask).
      const tag = p.value.tag
      const kept = tag ? s.activity.filter((i) => i.notice.tag !== tag) : s.activity
      const item = { seq: e.seq, at, notice: p.value }
      return { ...next, activity: [...kept, item].slice(-MAX_ACTIVITY), unread: s.unread && keptUnread(s.unread, item) }
    }
    case 'messageDelivered': {
      const m = s.messages[p.value.messageId]
      return m ? { ...next, messages: { ...s.messages, [m.id]: { ...m, deliveredAt: e.time ?? m.deliveredAt } } } : next
    }
    case 'settingChanged': {
      const cur = s.settings[p.value.key]
      if (!cur) return next
      // The event carries the effective value now; a reset means the default applies again.
      const changed: Setting = { ...cur, value: p.value.value ?? (p.value.toDefault ? cur.default : cur.value), isSet: !p.value.toDefault, updatedBy: e.actor ?? cur.updatedBy, updatedAt: e.time ?? cur.updatedAt }
      const change = changeOf(s, e)
      return { ...next, settings: { ...s.settings, [cur.key]: changed }, changes: change ? [...s.changes, change].slice(-MAX_CHANGES) : s.changes }
    }
    case 'agentSpawned':
      if (p.value.agent) return { ...next, agents: { ...s.agents, [p.value.agent.id]: p.value.agent } }
      return next
    case 'agentStateChanged': {
      const a = s.agents[e.agentId]
      if (!a) return next
      const changed: Agent = {
        ...a,
        state: p.value.to,
        stateDetail: p.value.detail,
        needsInput: p.value.needsInput,
        // Gone quiet is no activity.
        lastActivity: p.value.to === AgentState.UNKNOWN ? a.lastActivity : (e.time ?? a.lastActivity),
      }
      return { ...next, agents: { ...s.agents, [a.id]: changed }, agentWaits: waitsAfter(s, a, changed.state), stops: a.id in s.stops ? without(s.stops, (id) => id === a.id) : s.stops }
    }
    case 'agentExited': {
      const a = s.agents[e.agentId]
      if (!a) return next
      const changed: Agent = {
        ...a,
        state: AgentState.EXITED,
        exitCode: p.value.exitCode,
        stateDetail: p.value.reason,
        needsInput: 0,
        lastActivity: e.time ?? a.lastActivity,
      }
      return { ...next, agents: { ...s.agents, [a.id]: changed } }
    }
    case 'agentAdopted': {
      const a = s.agents[e.agentId]
      return a ? { ...next, agents: { ...s.agents, [a.id]: { ...a, terminalId: p.value.terminalId } } } : next
    }
    // A model change reopens the same conversation (daemon/internal/daemon/reopen.go): the agent keeps its identity
    // and gets the new model, terminal and session.
    case 'agentReopenRequested':
      return withAgent(next, e.agentId, (a) => ({ ...a, pendingReopen: p.value.reopen }))
    case 'agentReopenDropped':
      return withAgent(next, e.agentId, (a) => ({ ...a, pendingReopen: undefined }))
    case 'agentArchived':
      return withAgent(next, e.agentId, (a) => ({ ...a, archived: true }))
    case 'agentReopened':
      return withAgent(next, e.agentId, (a) => ({
        ...a,
        archived: false,
        pendingReopen: undefined,
        terminalId: p.value.terminalId,
        sessionId: p.value.sessionId,
        model: p.value.reopen?.model ?? a.model,
        effort: p.value.reopen?.effort ?? a.effort,
        denyEdits: p.value.reopen?.denyEdits ?? a.denyEdits,
      }))
    case 'agentPhaseChanged':
      return withAgent(next, e.agentId, (a) => ({ ...a, phase: p.value.to }))
    case 'agentWaitsChanged':
      return withAgent(next, e.agentId, (a) => ({ ...a, waits: p.value.waits }))
    case 'agentStepChanged':
      return withAgent(next, e.agentId, (a) => ({ ...a, step: p.value.to }))
    case 'agentAtisChanged':
      return withAgent(next, e.agentId, (a) => ({ ...a, atis: p.value.to }))
    // An asker or reviewer given a change task is a worker from now on (daemon/internal/daemon/reopen.go, takeChange).
    case 'agentRoleChanged':
      return withAgent(next, e.agentId, (a) => ({ ...a, role: p.value.to }))
    // Stopped on purpose (daemon/internal/daemon/retire.go): the process is gone, a task or an answer brings it back.
    case 'agentRetired':
      return withAgent(next, e.agentId, (a) => ({ ...a, state: AgentState.RETIRED, needsInput: 0, stateDetail: '', pendingReopen: undefined, lastActivity: e.time ?? a.lastActivity }))
    // A run's own mode (`repo` empty; `mode` empty when it follows its project again), or a project's (no run: only a re-read).
    case 'modeChanged': {
      if (p.value.repo || !e.runId) return { ...next, modeEpoch: s.modeEpoch + 1 }
      const r = s.runs[e.runId]
      return r ? { ...next, runs: { ...s.runs, [r.id]: { ...r, mode: p.value.mode, pace: p.value.pace } } } : next
    }
    case 'knowledgeChanged':
    case 'secretChanged':
      return { ...next, storeEpoch: s.storeEpoch + 1 }
    case 'runRenamed': {
      const r = s.runs[e.runId]
      return r ? { ...next, runs: { ...s.runs, [r.id]: { ...r, title: p.value.title, pastTitles: p.value.pastTitles } } } : next
    }
    // Another lead took the run, gave it back, or asks to (`mesh hand-over`); its agents' new parent comes with the next list (refresh.ts).
    case 'runLeadChanged':
      if (p.value.run) return { ...next, runs: { ...s.runs, [p.value.run.id]: p.value.run } }
      return next
    // The lead's headline for the user (`mesh headline`): the sidebar's lead row shows it, and the overview reads it again.
    case 'runHeadlineChanged': {
      const r = s.runs[e.runId]
      if (!r) return next
      const changed: Run = { ...r, headline: p.value.headline, headlineAt: e.time ?? r.headlineAt, headlineSeq: e.seq }
      return { ...next, runs: { ...s.runs, [r.id]: changed } }
    }
    // The language the user dictates in (`mesh language`): for one agent when the event names it, else for the run.
    case 'languageChanged': {
      if (e.agentId) {
        const a = s.agents[e.agentId]
        return a ? { ...next, agents: { ...s.agents, [a.id]: { ...a, language: p.value.language } } } : next
      }
      const r = s.runs[e.runId]
      return r ? { ...next, runs: { ...s.runs, [r.id]: { ...r, language: p.value.language } } } : next
    }
    // What an agent is for (`mesh about`, or derived from its plan or task): its row and the overview's show it.
    case 'agentAboutChanged': {
      const a = s.agents[e.agentId]
      return a ? { ...next, agents: { ...s.agents, [a.id]: { ...a, about: p.value.about, aboutSource: p.value.source } } } : next
    }
    // A decision the lead recorded: the overview lists it (the RPC carries the last 20 too; the event keeps this one at once).
    case 'decisionRecorded': {
      const d = p.value.decision
      if (!d) return next
      const list = s.decisions[e.runId] ?? []
      return { ...next, decisions: { ...s.decisions, [e.runId]: [d, ...list.filter((x) => x.id !== d.id)].slice(0, 20) } }
    }
    // The host forgot the run (`DeleteRun`): what we hold of it and of its agents goes.
    case 'runDeleted':
      return dropRun(next, e.runId)
    // Agents were deleted (`DeleteAgent`): they and what is held for them go.
    case 'agentsDeleted':
      return dropAgents(next, new Set(p.value.agentIds))
    case 'runStopped': {
      const r = s.runs[e.runId]
      return r ? { ...next, runs: { ...s.runs, [r.id]: { ...r, status: RunStatus.CLOSED } } } : next
    }
    // A PR's state or checks changed: it replaces what we hold for it (or is added), so the sidebar's buckets follow a merge at once.
    case 'pullRequestChanged': {
      const pr = p.value.pullRequest
      if (!pr) return next
      const cur = s.pullRequests[pr.agentId]
      const list = cur?.pullRequests ?? []
      const prs = list.some((x) => x.url === pr.url) ? list.map((x) => (x.url === pr.url ? pr : x)) : [...list, pr]
      const merged: AgentPullRequests = { ...(cur ?? { $typeName: 'agentmesh.v1.AgentPullRequests', agentId: pr.agentId, agentName: '', reviewing: [], readFailed: false, reviews: '' }), pullRequests: prs }
      return { ...next, pullRequests: { ...s.pullRequests, [pr.agentId]: merged } }
    }
    // The chat's queue: a prompt joins it, and leaves it once typed or taken back.
    case 'promptQueued': {
      const q = p.value.prompt
      if (!q) return next
      // A requeue (its typing never reached the terminal) is queued again, so it is no longer done.
      const { [q.id]: _again, ...promptsDone } = s.promptsDone
      const list = (s.prompts[q.agentId] ?? []).filter((x) => x.id !== q.id)
      const sorted = [...list, q].sort((a, b) => Number((a.createdAt?.seconds ?? 0n) - (b.createdAt?.seconds ?? 0n)) || (a.createdAt?.nanos ?? 0) - (b.createdAt?.nanos ?? 0))
      return { ...next, promptsDone, prompts: { ...s.prompts, [q.agentId]: sorted }, promptTouch: touch(s, q.agentId) }
    }
    case 'promptTyped':
    case 'promptWithdrawn':
      return { ...withoutPrompt(next, e.agentId, p.value.promptId), promptsDone: { ...s.promptsDone, [p.value.promptId]: true }, promptTouch: touch(s, e.agentId) }
    case 'devicePaired': {
      const d = p.value.device
      if (!d) return next
      const via = p.value.pairingId ? { ...s.pairedVia, [d.id]: p.value.pairingId } : s.pairedVia
      return { ...next, pairedVia: via, devices: s.devices.some((x) => x.id === d.id) ? s.devices : [...s.devices, d] }
    }
    case 'hostOwnedChanged': {
      const { deviceId, owned } = p.value
      return { ...next, devices: s.devices.map((x) => (x.id === deviceId ? { ...x, owned } : x)) }
    }
    case 'deviceRevoked': {
      const { [p.value.deviceId]: _gone, ...pairedVia } = s.pairedVia
      return { ...next, pairedVia, devices: s.devices.filter((x) => x.id !== p.value.deviceId) }
    }
    default:
      return next
  }
}

const touch = (s: HostState, agentId: string) => ({ ...s.promptTouch, [agentId]: (s.promptTouch[agentId] ?? 0) + 1 })

function withoutPrompt(s: HostState, agentId: string, id: string): HostState {
  const list = s.prompts[agentId]
  return list?.some((x) => x.id === id) ? { ...s, prompts: { ...s.prompts, [agentId]: list.filter((x) => x.id !== id) } } : s
}

/**
 * An agent's queue as the host listed it, which replaces what we hold for it, unless the queue changed here since the
 * listing was asked for (`touchedAt`, the agent's `promptTouch` then): what we hold is newer than the answer.
 */
export function setPrompts(agentId: string, list: QueuedPrompt[], touchedAt: number): (s: HostState) => Partial<HostState> {
  return (s) => ((s.promptTouch[agentId] ?? 0) !== touchedAt ? {} : { prompts: { ...s.prompts, [agentId]: list.filter((q) => !s.promptsDone[q.id]) } })
}

/** A prompt the host answered as queued, added before its event arrives (the event replaces it). */
export function addPrompt(q: QueuedPrompt): (s: HostState) => Partial<HostState> {
  return (s) => {
    const list = s.prompts[q.agentId] ?? []
    return list.some((x) => x.id === q.id) || s.promptsDone[q.id] ? {} : { prompts: { ...s.prompts, [q.agentId]: [...list, q] }, promptTouch: touch(s, q.agentId) }
  }
}

/** A prompt taken back, removed at once and for good (its event follows; an older listing doesn't bring it back). */
export function dropPrompt(agentId: string, id: string): (s: HostState) => Partial<HostState> {
  return (s) => {
    const list = s.prompts[agentId]
    return { promptsDone: { ...s.promptsDone, [id]: true }, promptTouch: touch(s, agentId), ...(list?.some((x) => x.id === id) ? { prompts: { ...s.prompts, [agentId]: list.filter((x) => x.id !== id) } } : {}) }
  }
}

/** `planner`'s plan is built by `executor` (`ApproveAgent`'s answer). */
export function handedOver(planner: string, executor: string): (s: HostState) => HostState {
  return (s) => withAgent(withAgent(s, planner, (a) => ({ ...a, executorId: executor })), executor, (a) => ({ ...a, plannerId: planner }))
}

function withRun(s: HostState, id: string, change: (r: Run) => Run): HostState {
  const r = s.runs[id]
  return r ? { ...s, runs: { ...s.runs, [id]: change(r) } } : s
}

/** The user has read up to `seq`: of a run, its notices with it, or, with none, of the notices (an older app's mark). It only moves forward. */
export function markedRead(s: HostState, runId: string, seq: bigint): HostState {
  if (!runId) return s.activityRead !== undefined && seq > s.activityRead ? { ...s, activityRead: seq } : s
  const unread = s.unread && only(s.unread, (i) => i.seq > seq || s.agents[i.notice.agentId]?.runId !== runId)
  const next = unread === s.unread ? s : { ...s, unread }
  return (s.runs[runId]?.readSeq ?? seq) < seq ? withRun(next, runId, (r) => ({ ...r, readSeq: seq })) : next
}

const only = (list: ActivityItem[], keep: (i: ActivityItem) => boolean) => (list.every(keep) ? list : list.filter(keep))

/** The host's rule for its list: a tag that is not its agent's own names one thing, whose earlier word goes. */
function keptUnread(list: ActivityItem[], item: ActivityItem): ActivityItem[] {
  const { tag, agentId, kept } = item.notice
  const rest = tag && tag !== agentId ? only(list, (i) => i.notice.tag !== tag) : list
  return kept ? [...rest, item].slice(-MAX_UNREAD) : rest
}

/** These notices were read or cleared. */
export function dropNotices(s: HostState, seqs: bigint[]): HostState {
  const gone = new Set(seqs)
  if (s.unread) return { ...s, unread: only(s.unread, (i) => !gone.has(i.seq)) }
  return { ...s, hidden: { ...s.hidden, ...Object.fromEntries(seqs.map((q) => [String(q), true as const])) } }
}

const ASKS = new Set(['input', 'plan', 'question'])
/** What the user was told and has not read or cleared, oldest first. A host that keeps no list is read from what it told and how far the user has read. */
export function news(s: HostState): ActivityItem[] {
  if (s.unread) return s.unread
  const since = s.activityRead
  if (since === undefined) return NONE
  return s.activity.filter((i) => i.seq > since && i.notice.forUser && !ASKS.has(i.notice.kind) && !s.hidden?.[String(i.seq)] && (s.runs[s.agents[i.notice.agentId]?.runId ?? '']?.readSeq ?? 0n) < i.seq)
}
const NONE: ActivityItem[] = []

function withAgent(s: HostState, id: string, change: (a: Agent) => Agent): HostState {
  const a = s.agents[id]
  return a ? { ...s, agents: { ...s.agents, [id]: change(a) } } : s
}

/** The host's runs that are over, as `ListRuns` says them; `held` (closed before it was asked) and not listed were deleted. */
export function withClosedRuns(s: HostState, all: Run[], held: string[]): HostState {
  const listed = new Set(all.map((r) => r.id))
  const next = held.filter((id) => !listed.has(id)).reduce(dropRun, s)
  const runs = { ...next.runs }
  // One the store has as open was reopened or closed since the list was made: its event says which.
  for (const r of all) if (r.status === RunStatus.CLOSED && runs[r.id]?.status !== RunStatus.OPEN) runs[r.id] = r
  return { ...next, runs }
}

/** The agents of runs that are over, in place of what was held for them. */
export function withRunAgents(s: HostState, read: Array<{ runId: string; agents: Agent[] }>): Partial<HostState> {
  const closed = read.filter((x) => s.runs[x.runId]?.status === RunStatus.CLOSED)
  const ids = new Set(closed.map((x) => x.runId))
  const agents = Object.fromEntries(Object.entries(s.agents).filter(([, a]) => !ids.has(a.runId)))
  for (const x of closed) for (const a of x.agents) agents[a.id] = a
  return { agents }
}

/** Adds messages (a loaded page) to the ones we have; one we already have, which events may have updated, is kept. */
export function mergeMessages(s: HostState, page: Message[]): Partial<HostState> {
  const messages = { ...s.messages }
  for (const m of page) messages[m.id] ??= m
  return { messages }
}

/** Records how loading a run's messages stands. */
export function setMessageLoad(runId: string, state: MessageLoad | undefined): (s: HostState) => Partial<HostState> {
  return (s) => {
    if (s.messageLoad[runId] === state) return {}
    const { [runId]: _old, ...rest } = s.messageLoad
    return { messageLoad: state ? { ...rest, [runId]: state } : rest }
  }
}

/** The host's list of paired devices, which replaces the last one. */
export function setDevices(devices: Device[]): Partial<HostState> {
  return { devices }
}

const sameWaiting = (a: WaitingRow[], b: WaitingRow[]) => a.length === b.length && a.every((w, i) => w.agentId === b[i]!.agentId && w.kind === b[i]!.kind && w.forUser === b[i]!.forUser && w.message?.id === b[i]!.message?.id)

/** The host's answer to ListWaiting, which replaces the last one (and changes nothing when it says the same: what reads the lists is not redrawn for each poll). */
export function setWaiting(waiting: WaitingRow[], last?: WaitingRow[]): Partial<HostState> {
  if (last && sameWaiting(waiting, last)) return {}
  return { waiting: waiting.filter((w) => w.forUser), waitingAll: waiting }
}

/**
 * A wait is of the turn before it. Until the host says the new one, which it is asked at once, the agent is not shown as
 * idle for a moment: it may be waiting.
 */
function waitsAfter(s: HostState, a: Agent, to: AgentState): Record<string, AgentWait> {
  if (to !== AgentState.IDLE) return a.id in s.agentWaits ? without(s.agentWaits, (id) => id === a.id) : s.agentWaits
  return s.waitsRead && a.state === AgentState.WORKING ? { ...s.agentWaits, [a.id]: create(AgentWaitSchema) } : s.agentWaits
}

/** The host could not say them: an agent whose turn ended meanwhile is idle, as far as anyone knows. */
export const agentWaitsFailed = (s: HostState): Partial<HostState> => ({ waitsRead: false, agentWaits: without(s.agentWaits, (id) => s.agentWaits[id]!.kind === AgentWaitKind.UNSPECIFIED) })

/** The host's answer to ListAgentWaits, which replaces the last one; a wait that did not change keeps its object, so a row that shows it is not redrawn. `asked`: what was known when the host was asked; a turn that ended since is not in the answer, and the host is asked again for that one. */
export function setAgentWaits(rows: AgentWaitRow[], s: HostState, asked: Record<string, AgentWait>): Partial<HostState> {
  const last = s.agentWaits
  const next: Record<string, AgentWait> = {}
  for (const r of rows) {
    if (!r.wait) continue
    const had = last[r.agentId]
    // Everything that shows or compares it does so by this device's clock.
    if (r.wait.until) r.wait.until = timestampFromMs(timestampMs(r.wait.until) - s.clockSkewMs)
    next[r.agentId] = had && equals(AgentWaitSchema, had, r.wait) ? had : r.wait
  }
  for (const [id, w] of Object.entries(last)) if (w.kind === AgentWaitKind.UNSPECIFIED && asked[id] !== w) next[id] = w
  const keys = Object.keys(next)
  if (keys.length === Object.keys(last).length && keys.every((k) => next[k] === last[k])) return s.waitsRead ? {} : { waitsRead: true }
  return { waitsRead: true, agentWaits: next }
}

/** Each lead's last completed chat entry; one that did not change keeps its object. */
export function setLeadLastMessages(rows: LeadLastMessage[], s: HostState): Partial<HostState> {
  const next: Record<string, LeadLastMessage> = {}
  for (const m of rows) {
    const had = s.leadLastMessages[m.agentId]
    next[m.agentId] = had && equals(LeadLastMessageSchema, had, m) ? had : m
  }
  const keys = Object.keys(next)
  if (keys.length === Object.keys(s.leadLastMessages).length && keys.every((k) => next[k] === s.leadLastMessages[k])) return {}
  return { leadLastMessages: next }
}

/** The rows of the same answer that say why an agent can't answer; one that did not change keeps its object. */
export function setStops(rows: AgentStop[], s: HostState): Partial<HostState> {
  const next = Object.fromEntries(rows.map((r) => [r.agentId, s.stops[r.agentId] && equals(AgentStopSchema, s.stops[r.agentId]!, r) ? s.stops[r.agentId]! : r]))
  const keys = Object.keys(next)
  return keys.length === Object.keys(s.stops).length && keys.every((k) => next[k] === s.stops[k]) ? {} : { stops: next }
}

/** The host's answer to ListPullRequests, which replaces the last one. */
export function setPullRequests(list: AgentPullRequests[]): Partial<HostState> {
  return { pullRequests: Object.fromEntries(list.map((x) => [x.agentId, x])) }
}

/** Why GitHub can't be read on the host, from the last ListPullRequests. */
export function setGithubProblem(githubProblem: string): Partial<HostState> {
  return { githubProblem }
}

function withAnswers(s: HostState, runId: string, list: PermissionAnswer[]): HostState['answers'] {
  const byId = new Map([...(s.answers[runId] ?? []), ...list].map((a) => [a.id, a]))
  return { ...s.answers, [runId]: [...byId.values()].sort((a, b) => msOf(a.at) - msOf(b.at)) }
}

/** A run's listed answers, put together with those the events brought. */
export function addAnswers(runId: string, list: PermissionAnswer[]) {
  return (s: HostState): Partial<HostState> => ({ answers: withAnswers(s, runId, list) })
}

/** The host's list of held permission prompts, which replaces the last one. */
export function setPermissions(permissions: PendingPermission[]): Partial<HostState> {
  return { permissions }
}

/** A fresh listing of settings replaces what we have (the schema can differ after a daemon update). */
export function setSettings(list: Setting[]): Partial<HostState> {
  return { settings: Object.fromEntries(list.map((x) => [x.key, x])) }
}

export function setProfiles(list: Profile[]): Partial<HostState> {
  return { profiles: list }
}

/** A fresh listing of accounts replaces what we have (they emit no event, so the screen and a snapshot refresh it). */
export function setAccounts(list: Account[]): Partial<HostState> {
  return { accounts: list }
}

export function createHostStore(): HostStore {
  return createStore<HostState>(() => emptyHost())
}

/** What the connection feeds into a store. */
export function storeSink(store: HostStore) {
  return {
    onState: (conn: ConnState) =>
      store.setState(() => (conn.kind === 'ready' ? { conn, daemon: conn.hello } : { conn, synced: false })),
    onFrame: (f: Frame) => store.setState((s) => applyFrame(s, f)),
    onHello: (h: HelloResponse, tookMs: number) => {
      const skew = h.serverTime ? timestampMs(h.serverTime) - Date.now() : undefined
      // A newer host answers a reconnect's Hello too (after it restarted for an update): take its word each time.
      // The time on the way moves the clock's reading a little: only a real change counts, and none of an answer that waited in a sleeping page.
      store.setState((s) => ({ daemon: h, clockSkewMs: skew !== undefined && Math.abs(tookMs) <= 10_000 && Math.abs(skew - s.clockSkewMs) > 1000 ? skew : s.clockSkewMs }))
    },
    cursor: () => store.getState().cursor,
    log: (text: string) =>
      store.setState((s) => ({ log: [...s.log.slice(-(MAX_LOG - 1)), { at: Date.now(), text }] })),
  }
}
