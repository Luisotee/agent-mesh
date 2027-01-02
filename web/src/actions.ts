import { create, fromJson, type JsonValue, type MessageInitShape } from '@bufbuild/protobuf'
import { ValueSchema, timestampFromMs, type Timestamp } from '@bufbuild/protobuf/wkt'
import { createClient, type Client } from '@connectrpc/connect'
import type { Transport } from '@connectrpc/connect'
import type { KnowledgeOwner, SetKnowledgeHostRequestSchema, SetKnowledgeNoteRequestSchema } from './gen/agentmesh/v1/knowledge_pb'
import type { Event } from './gen/agentmesh/v1/types_pb'
import { MeshService, SetupStep, type PlaceSource, type SpawnAgentRequest, type SpawnAgentRequestSchema } from './gen/agentmesh/v1/mesh_pb'
import { PROTOCOL_VERSION } from './connection'
import { AccountPlan } from './gen/agentmesh/v1/types_pb'
import type { DecideSecretUseRequestSchema, RevokeSecretGrantRequestSchema, SetSecretPolicyRequestSchema } from './gen/agentmesh/v1/secrets_pb'
import type { SetConnectorAccessRequestSchema } from './gen/agentmesh/v1/connectors_pb'
import type { RecordingTrack } from './gen/agentmesh/v1/voice_pb'
import { RequestMetaSchema, MessageType as MT, type AgentRole, type MessageType, type RunAutonomy } from './gen/agentmesh/v1/types_pb'
import type { RewindWhat } from './gen/agentmesh/v1/chat_pb'

export type MeshClient = Client<typeof MeshService>

export function createMeshClient(transport: Transport): MeshClient {
  return createClient(MeshService, transport)
}

/**
 * Every call the UI makes to a host, by registry method name. A test checks each is an action a device may call:
 * the UI can do nothing an agent can't do through the same registry.
 */
export const UI_ACTIONS = ['hello', 'transcribeAudio', 'setLanguage', 'addRecordingFile', 'nameRecordingSpeakers', 'startRecording', 'addRecordingSegment', 'finishRecording', 'discardRecording', 'listRecordings', 'reopenRecording', 'startRun', 'listRuns', 'spawnAgent', 'listAgents', 'getAgent', 'stopAgent', 'retireAgent', 'stopRun', 'handOverRun', 'deleteRun', 'ringAgent', 'approveAgent', 'switchAgent', 'sendMessage', 'subscribeEvents', 'openTerminal', 'listMessages', 'readTranscript', 'listAgentCommands', 'getPromptSuggestion', 'promptAgent', 'listPrompts', 'withdrawPrompt', 'sendPromptAnyway', 'interruptAgent', 'rewindAgent', 'previewRewind', 'listRewinds', 'undoRewind', 'addAttachment', 'listWaiting', 'listAgentWaits', 'listLeadLastMessages', 'listSettings', 'listProfiles', 'listHosts', 'setSetting', 'resetSetting', 'createPairing', 'listDevices', 'revokeDevice', 'listPullRequests', 'getUsage', 'getCost', 'listProjects', 'holdPullRequest', 'clearModelHold', 'listModelChoices', 'routeModel', 'tailnetStatus', 'startSetup', 'renameRun', 'openView', 'listPermissions', 'decidePermission', 'getAgentChanges', 'getAgentProgress', 'getAttachment', 'pairBrowser', 'archiveAgent', 'resumeAgent', 'openInEditor', 'setTailnet', 'openShell', 'listShells', 'closeShell', 'getRunOverview', 'setMode', 'listBacklog', 'removeBacklogItem', 'requestBacklogStart', 'listPlugins', 'installPlugin', 'removePlugin', 'listKnowledge', 'registerPush', 'unregisterPush', 'testPush', 'setKnowledgeHost', 'setKnowledgeHostOwner', 'deleteKnowledgeHost', 'setKnowledgeNote', 'deleteKnowledgeNote', 'setHostOwned', 'listSecrets', 'setSecret', 'deleteSecret', 'setSecretPolicy', 'decideSecretUse', 'revokeSecretGrant', 'listConnectors', 'connectConnector', 'finishConnector', 'disconnectConnector', 'renameConnectorAccount', 'setConnectorAccess', 'listConnectorRequests', 'decideConnectorRequest', 'disallowConnector', 'getGuidance', 'knowledgeLog', 'revertKnowledge', 'guidanceLog', 'setGuidance', 'revertGuidance', 'updateDaemon', 'listAccounts', 'addAccount', 'updateAccount', 'removeAccount', 'setAccountKey', 'loginAccount', 'markRead', 'listPlaces', 'checkPlace', 'startProject', 'listProjectStarts', 'endProjectStart', 'getAgentFileDiff', 'deleteAgent', 'sendHeldTask', 'cancelHeldTask', 'openSetupTerminal', 'listSchedules', 'enableSchedule', 'disableSchedule', 'deleteSchedule'] as const

/** A write's idempotency and expiry: a retried or delayed call neither runs twice nor runs late. */
export function meta(now = Date.now()) {
  return create(RequestMetaSchema, {
    mutationId: crypto.randomUUID(),
    expiresAt: timestampFromMs(now + 60_000),
  })
}

/** Starts a run; `autonomy` is what the user lets its root do without asking, for this run alone (unset: the host's settings apply). */
export const startRun = (c: MeshClient, title: string, autonomy?: Pick<RunAutonomy, 'userApprovesPlans' | 'userMerges' | 'askBefore' | 'keepRepoLists'>, autoTitle = false) =>
  c.startRun({ meta: meta(), title, autoTitle, autonomy: autonomy ? { userApprovesPlans: autonomy.userApprovesPlans, userMerges: autonomy.userMerges, askBefore: autonomy.askBefore, keepRepoLists: autonomy.keepRepoLists } : undefined })

/** Registers a browser's push subscription with the host (`vapid`: the host signs its pushes to it, as a browser's push service wants). */
export const registerPush = (c: MeshClient, sub: { endpoint: string; p256dh: string; auth: string }) => c.registerPush({ meta: meta(), ...sub, events: [], vapid: true })

/** Removes this device's push endpoint. */
export const unregisterPush = (c: MeshClient) => c.unregisterPush({ meta: meta(), deviceId: '' })

/** Sends this device a test notification; answers once the push service took it. */
export const testPush = (c: MeshClient) => c.testPush({ meta: meta(), deviceId: '' })

/** Changes who leads a run: hands it `to` another lead, gives it `back` to its own, or answers the take-over it waits on (`decision`: `accept` or `decline`). */
export const handOverRun = (c: MeshClient, runId: string, o: { to?: string; back?: boolean; decision?: 'accept' | 'decline' }) => c.handOverRun({ meta: meta(), runId, to: o.to ?? '', back: o.back ?? false, decision: o.decision ?? '' })

/** Changes a run's title. */
/** Notes how far the user has read, for all their devices: a run's news or, with no run, the notices. */
export const markRead = (c: MeshClient, runId: string, seq: bigint) => c.markRead({ meta: meta(), runId, seq })
/** The same for these notices alone: what the user opened or cleared. */
export const markNotices = (c: MeshClient, notices: bigint[]) => c.markRead({ meta: meta(), notices })
/** A person is, or is no longer, at this computer: the phone's notifications wait meanwhile. */
export const setPresence = (c: MeshClient, present: boolean) => c.setPresence({ present })
/** Tells that these were seen, not read: the phone's notification of them goes. */
export const markSeen = (c: MeshClient, seen: bigint[]) => c.markRead({ meta: meta(), seen })

export const renameRun = (c: MeshClient, runId: string, title: string) => c.renameRun({ meta: meta(), runId, title })

/** Asks the user's apps to show a view (`agent`, `terminal`, `messages`, `plan`, `pr`, `settings` or `run`): the same call an agent's CLI makes. */
export const openView = (c: MeshClient, view: 'agent' | 'terminal' | 'settings' | 'run' | 'messages' | 'plan' | 'pr', target = '', runId = '') => c.openView({ meta: meta(), view, target, runId })

/** The permission prompts held for agents' parents now (the host keeps them in memory only). */
export const listPermissions = (c: MeshClient) => c.listPermissions({})

/** How a run's held prompts were answered. */
export const listAnswers = (c: MeshClient, runId: string) => c.listPermissions({ runId, answered: true })

/** Answers a held permission prompt: `allow`, or `deny` with the reason the agent reads. */
export const decidePermission = (c: MeshClient, id: string, decision: 'allow' | 'deny', why = '', extra: { answers?: Array<{ question: string; labels: string[]; other: string }>; mode?: string; values?: Array<{ name: string; values: string[] }> } = {}) =>
  c.decidePermission({ meta: meta(), id, decision, why, answers: extra.answers ?? [], mode: extra.mode ?? '', values: extra.values ?? [] })

export type SpawnInput = Omit<Pick<SpawnAgentRequest, 'runId' | 'repo' | 'slug' | 'kind' | 'tier' | 'model' | 'effort' | 'task' | 'account'>, 'profile'> & {
  /** A host profile to run on; empty for the tier. */
  profile?: string
  role: AgentRole
  /** The branch or commit the new worktree starts from; empty: the repo's default branch. */
  base?: string
  /** A plain agent: the user's own conversation with the CLI, a root with no task that the mesh never resets or briefs. */
  plain?: boolean
  /** With no room for it yet, the host keeps the start and runs it once there is (the answer's `start`). */
  wait?: boolean
  /** A plain agent's first message, sent by the host when the start waited. */
  prompt?: string
  /** Extra CLI arguments (`mesh spawn --launch`); unset takes the project's or the host's, empty means none. */
  launch?: string[]
  /** A super project's name: the agent runs at the group, not in `repo`. */
  group?: string
  /** A paired host's name or id: the worker runs there, in a guest run this run leads; empty: on this host. */
  host?: string
}
export const spawnAgent = (c: MeshClient, { launch, ...input }: SpawnInput) => c.spawnAgent({ meta: meta(), ...input, profile: input.profile ?? '', launch: launch ? { args: launch } : undefined })

/**
 * Starts the setup agent, or lands on the one that runs: a lead agent in a run of its own that helps connect repos,
 * machines and devices (the host's `protocol/SETUP.md`). Asked again it returns the same agent.
 */
/** `fresh`: a new chat whatever there is, on a host whose capabilities list `setup_fresh`. `message`: the user's first words, on one that lists `setup_message`. */
export const startSetup = (c: MeshClient, kind = '', tier = '', fresh = false, message = '') => c.startSetup({ meta: meta(), kind, tier, fresh, message })

/** Asks the host again what it has: an install or sign-in shows at once rather than at the next heartbeat. */
export const hello = (c: MeshClient) => c.hello({ client: 'agent-mesh-desktop', protocolVersion: PROTOCOL_VERSION })

/** Runs a vendor's install or login command in a terminal of the host's; asked again, the one that runs. */
export const openSetupTerminal = (c: MeshClient, target: string, step: 'install' | 'login') => c.openSetupTerminal({ meta: meta(), target, step: step === 'install' ? SetupStep.INSTALL : SetupStep.LOGIN })

export const stopAgent = (c: MeshClient, agent: string) => c.stopAgent({ meta: meta(), agent })

/** Stops an agent's process on purpose and keeps its conversation: a task or an answer to it brings it back. */
export const retireAgent = (c: MeshClient, agent: string) => c.retireAgent({ meta: meta(), agent })

/** Stops a run: every agent in it is retired and the run is closed; a clean worktree goes, one with changes stays. */
export const stopRun = (c: MeshClient, runId: string) => c.stopRun({ meta: meta(), runId })

/**
 * Deletes an ended run: the host forgets its agents, messages and files (a live one is refused), and a worktree or branch that
 * holds work stays on disk. The answer lists what became of each worktree.
 */
export const deleteRun = (c: MeshClient, runId: string) => c.deleteRun({ meta: meta(), runId })

/** Rings an agent that has unread messages again (the host says why when it can't). */
export const ringAgent = (c: MeshClient, agent: string) => c.ringAgent({ meta: meta(), agent })

/**
 * Approves an agent's plan: it goes on at its execution tier, in its own conversation, or, with `kind` (another CLI), the host
 * hands the work to an executor on that CLI.
 */
export const approveAgent = (c: MeshClient, agent: string, kind = '', pick: { tier?: string; model?: string; effort?: string; keepModel?: boolean } = {}) => c.approveAgent({ meta: meta(), agent, kind, ...pick })

/**
 * Moves an agent to another tier, model or effort, in its own conversation (the host reopens it: `mesh switch`). Another
 * `kind` hands the work to a successor on that CLI: a worker's is retired behind it, and a run's lead is replaced by a new
 * lead of the same run. The response names that successor as `executor`. The host refuses what it can't do and says why
 * (already on it, an unavailable CLI, a free model of a repo that wants none).
 */
export const switchAgent = (c: MeshClient, agent: string, to: { tier?: string; model?: string; effort?: string; profile?: string; kind?: string; /** An `Account.id` or name, or `default`: the account it reopens on. */ account?: string; /** New launch options: the same conversation reopens with them. */ launch?: string[]; /** Move a mid-turn worker to another CLI now: its turn stops and its tracked changes are committed as WIP. */ now?: boolean }) =>
  c.switchAgent({ meta: meta(), agent, tier: to.tier ?? '', model: to.model ?? '', effort: to.effort ?? '', profile: to.profile ?? '', kind: to.kind ?? '', account: to.account ?? '', next: false, why: '', launch: to.launch ? { args: to.launch } : undefined, now: to.now ?? false })

/** Whose choices to list: a live agent's, or a new one's by its role (`lead`, `worker`, `agent`) and repo. */
export type ChoicesFor = { agent?: string; role?: 'lead' | 'worker' | 'agent'; repo?: string }

/**
 * What the model changer offers (`mesh model-choices`): every CLI's models with their pools, efforts and why one can't be
 * picked, what a pick naming no model runs on, and the CLI moves the agent may make.
 */
export const listModelChoices = (c: MeshClient, which: ChoicesFor) => c.listModelChoices({ agent: which.agent ?? '', role: which.role ?? '', repo: which.repo ?? '', kind: '', check: false })

/** What a job would run on now, without starting anything (`mesh route`): the same pick a spawn makes. */
export const routeModel = (c: MeshClient, job: string, repo = '', mode = '', pace = '') => c.routeModel({ job, tier: '', kind: '', model: '', effort: '', repo, question: '', mode, pace, size: '', author: '', webapp: '', images: false })

/** Moves an agent to the next model of its chain (its model hit a quota), in its own conversation. */
export const switchToNextModel = (c: MeshClient, agent: string) => c.switchAgent({ meta: meta(), agent, next: true })

/** `plan` puts the agent back into planning with this task (a task only): on `tier`, else the tier it planned on. */
export const sendMessage = (c: MeshClient, to: string, type: MessageType, body: string, plan?: { tier?: string }) =>
  c.sendMessage({ meta: meta(), to, type, body, ...(plan ? { plan: true, tier: plan.tier ?? '' } : {}) })

/** A one-time ticket for an agent's terminal stream; `input` asks for the right to type (the host decides). */
export const openTerminal = (c: MeshClient, agent: string, input: boolean) => c.openTerminal({ agent, input })

/** A one-time ticket for a login terminal's stream (the same stream an agent's terminal uses): it shows an account's sign-in. */
export const openLoginTerminal = (c: MeshClient, login: string, input: boolean) => c.openTerminal({ login, input })

/** A project shell: a login shell in the project's folder on the host. `repo` must be a project the host lists. */
/** A shell in a project's folder, or (`group`) in a super project's own folder. */
export const openShell = (c: MeshClient, repo: string, group = '') => c.openShell({ meta: meta(), repo, group })
export const listShells = (c: MeshClient) => c.listShells({})
/** Ends the shell (the host stops it and forgets it). */
export const closeShell = (c: MeshClient, id: string) => c.closeShell({ meta: meta(), id })
/** A one-time ticket for a shell's terminal stream, the same stream as an agent's. */
export const openShellTerminal = (c: MeshClient, shell: string, input: boolean) => c.openTerminal({ shell, input })

/** One page of a run's messages, oldest first, after the message with `afterId` (empty: from the start). */
export const listMessages = (c: MeshClient, runId: string, afterId: string) => c.listMessages({ runId, afterId, limit: 500 })

/**
 * A page of an agent's conversation as its CLI recorded it: backward from `offset` (-1: the end), or on from it. The
 * host says `supported: false` for a CLI whose record it doesn't read.
 */
export const readTranscript = (c: MeshClient, agent: string, offset: bigint, backward: boolean, maxBytes = 0, signal?: AbortSignal) => c.readTranscript({ agent, offset, backward, maxBytes: BigInt(maxBytes) }, { signal })

/** The commands the agent's CLI accepts at its prompt, with descriptions and argument hints, for the composer's `/` completion. */
export const listAgentCommands = (c: MeshClient, agent: string) => c.listAgentCommands({ agent })

/** The prompt Claude Code suggests next (grey text in its empty box); empty when there is none or the CLI has no such feature. */
export const getPromptSuggestion = (c: MeshClient, agent: string) => c.getPromptSuggestion({ agent })

/**
 * Types a prompt into the agent's running CLI as the user would (the chat composer): one process, one conversation.
 * `sendNow` puts it in ahead of the turn at once instead of queueing it (Claude: its send-now chord, which sends the
 * running commands to the background and cuts the reply; agy: Alt+M, which joins the turn; OpenCode interrupts the turn
 * first); where the host can't (a draft, a prompt it waits at, a CLI with no key) it queues the prompt, as without it.
 */
export const promptAgent = (c: MeshClient, agent: string, text: string, sendNow = false, composed = false) => c.promptAgent({ meta: meta(), agent, text, sendNow, composed })

/** The prompts sent to an agent's chat that wait to be typed at its next idle, oldest first, with what they wait for. */
export const listPrompts = (c: MeshClient, agent: string) => c.listPrompts({ agent })

/** Takes back a queued prompt before it is typed (the newest when `promptId` is empty); refused once it is being typed. */
export const withdrawPrompt = (c: MeshClient, agent: string, promptId = '') => c.withdrawPrompt({ meta: meta(), agent, promptId })

/**
 * Types a held queued prompt now over the draft in the agent's input box: `draft` is the text the user was shown
 * (`QueuedPrompt.heldText`) and confirmed; the host refuses when the box holds anything else by now, when someone is typing in
 * the terminal, or when the agent is not at its prompt.
 */
export const sendPromptAnyway = (c: MeshClient, agent: string, promptId: string, draft: string) => c.sendPromptAnyway({ meta: meta(), agent, promptId, draft })

/** Interrupts an agent's turn, as Esc does in its terminal. */
export const interruptAgent = (c: MeshClient, agent: string) => c.interruptAgent({ meta: meta(), agent })

/** Takes an agent back to before one of its prompts (a transcript entry's id and time): its conversation, whose text comes back, its files, or both. */
export const rewindAgent = (c: MeshClient, agent: string, entryId: string, what: RewindWhat, at: Timestamp | undefined, include: string[]) => c.rewindAgent({ meta: meta(), agent, entryId, what, at, include })

/** What going back to before a prompt would change. Changes nothing. */
export const previewRewind = (c: MeshClient, agent: string, entryId: string, at: Timestamp | undefined) => c.previewRewind({ agent, entryId, at })

/** The times an agent was taken back, oldest first. */
export const listRewinds = (c: MeshClient, agent: string) => c.listRewinds({ agent })

/** Puts back what a rewind took. */
export const undoRewind = (c: MeshClient, agent: string, rewindId: string) => c.undoRewind({ meta: meta(), agent, rewindId })

/** Stores an image on the agent's host for a prompt; the path it returns goes in the prompt. Its expiry is long: the host checks it after the whole image arrived. */
export const addAttachment = (c: MeshClient, agent: string, name: string, data: Uint8Array) => c.addAttachment({ meta: meta(Date.now() + 9 * 60_000), agent, name, data })

/** Reads a stored image attachment of an agent from its host so another device or a restarted app can render its thumbnail. */
export const getAttachment = (c: MeshClient, agent: string, path: string) => c.getAttachment({ agent, path })

/** Turns a voice message into text with the host's transcription service; the audio is sent on and dropped, never kept. */
export const transcribeAudio = (c: MeshClient, name: string, data: Uint8Array, opts: { language?: string; agentId?: string; runId?: string; signal?: AbortSignal } = {}) =>
  c.transcribeAudio({ name, data, language: opts.language ?? '', agentId: opts.agentId ?? '', runId: opts.runId ?? '' }, { signal: opts.signal })

/** Sets the language the user dictates in for a run or one agent (an ISO code, `auto`, or empty to follow the next level up: the run's, then the host's `transcribe.dictation_language`). */
export const setLanguage = (c: MeshClient, target: { runId?: string; agent?: string }, language: string) =>
  c.setLanguage({ meta: meta(), runId: target.runId ?? '', agent: target.agent ?? '', language })

/** One chunk (at most 10 MB) of an audio file imported into a recording; the last one has the host cut it into segments. */
export const addRecordingFile = (c: MeshClient, id: string, track: RecordingTrack, name: string, offset: number, data: Uint8Array, last: boolean) =>
  c.addRecordingFile({ meta: meta(Date.now() + 9 * 60_000), id, track, name, offset: BigInt(offset), data, last })

/** Names the speakers of an opened recording's transcript: each label (`Speaker A`, `Them`) to the name written in its place. */
export const nameRecordingSpeakers = (c: MeshClient, runId: string, names: Record<string, string>) => c.nameRecordingSpeakers({ meta: meta(), runId, names })

/** Starts a recording on the host: its segments follow as the page captures them. */
export const startRecording = (c: MeshClient, title: string, tracks: RecordingTrack[]) => c.startRecording({ meta: meta(), title, tracks })

/** One segment of a recording; the host transcribes it at once and deletes its audio. Its expiry is long: the host checks it after the audio arrived. */
export const addRecordingSegment = (c: MeshClient, id: string, track: RecordingTrack, index: number, startMs: number, name: string, data: Uint8Array) =>
  c.addRecordingSegment({ meta: meta(Date.now() + 9 * 60_000), id, track, index, startMs: BigInt(startMs), name, data })

/** Ends a recording (or tries a failed one again): the host merges the transcript and opens an agent on it. */
export const finishRecording = (c: MeshClient, id: string) => c.finishRecording({ meta: meta(), id })

/** Throws a recording away: its audio, its transcripts and its folder. */
export const discardRecording = (c: MeshClient, id: string) => c.discardRecording({ meta: meta(), id })

/** The recordings still being captured, transcribed, or failed on the host. */
/** With `opened`, the finished ones and where each was opened; with a run, that one alone, with its transcript. */
export const listRecordings = (c: MeshClient, o: { opened?: boolean; runId?: string } = {}) => c.listRecordings(o)
export const reopenRecording = (c: MeshClient, runId: string, to: { project?: string; group?: string }) => c.reopenRecording({ meta: meta(), runId, project: to.project ?? '', group: to.group ?? '' })

/** The user's reply to what an agent sent: its plan approved, or a question answered, as an `answer` to its author. */
export const answer = (c: MeshClient, to: string, body: string) => sendMessage(c, to, MT.ANSWER, body)

/** The plan approved with a tap: the word is the app's, which the host does not count as written by the user. */
export const answerApproved = (c: MeshClient, to: string) => c.sendMessage({ meta: meta(), to, type: MT.ANSWER, body: 'approved', composed: true })

/** What waits on the user across the host's open runs: plans and questions nobody answered, agents at a prompt. */
/** What an agent's worktree holds that no remote has: the files changed since its branch started, uncommitted work, commits not pushed. */
/** `withIgnored` also lists the git-ignored files archiving would delete (a walk of the worktree: for the Archive dialog, not the side panel's poll). */
export const getAgentChanges = (c: MeshClient, agent: string, withIgnored = false) => c.getAgentChanges({ agent, withIgnored })

/** An agent's plan (its todo list) and how much context its conversation holds, from its CLI's record (Claude Code only). */
export const getAgentProgress = (c: MeshClient, agent: string) => c.getAgentProgress({ agent })

/**
 * Retires an agent and removes its worktree, keeping its branch. The host refuses while the worktree has uncommitted
 * changes, and (without `force`) while the branch has commits no remote branch has.
 */
export const archiveAgent = (c: MeshClient, agent: string, force = false) => c.archiveAgent({ meta: meta(), agent, force })

/** Brings a stopped, retired or archived agent back as it was: an archived agent's worktree is made again from its branch. */
/** Brings a stopped agent back as it was; `launch` replaces its extra CLI arguments (an empty list clears them), unset keeps them. */
/** `wait`: with no room for it yet, the host resumes it once there is (`Agent.waits`). */
export const resumeAgent = (c: MeshClient, agent: string, launch?: string[]) => c.resumeAgent({ meta: meta(), agent, wait: true, launch: launch ? { args: launch } : undefined })

/** Opens a path of an agent's worktree (empty: the worktree) in the host's editor. Only the host's own device may: it runs a program on the host. */
export const openInEditor = (c: MeshClient, agent: string, path = '') => c.openInEditor({ meta: meta(), agent, path })

/** Turns the host's Tailscale node on or off; meshd restarts for it to take effect (itself, under a service manager). Only the host's own device may. */
export const setTailnet = (c: MeshClient, enabled: boolean) => c.setTailnet({ meta: meta(), enabled })

/** Asks a released, service-managed host about a newer version (`check`) or installs it (`force` skips waiting for idle agents); meshd restarts itself for it. Only the host's own device may. */
export const updateDaemon = (c: MeshClient, { check = false, force = false }: { check?: boolean; force?: boolean } = {}) =>
  c.updateDaemon({ meta: meta(), check, force })

/** One agent, with the models it ran on (its spawn and each reopen that moved it). */
export const getAgent = (c: MeshClient, agent: string) => c.getAgent({ agent })

export const listWaiting = (c: MeshClient) => c.listWaiting({})

/** What every idle agent of the open runs waits on: its background job, a wait it declared, an answer owed, a report, or a message. */
export const listAgentWaits = (c: MeshClient) => c.listAgentWaits({})

/** Each lead's last completed chat entry: its first line and when it was said. */
export const listLeadLastMessages = (c: MeshClient) => c.listLeadLastMessages({})

/** One run's change workers' pull requests with their state and checks, as GitHub was last read (the host caches it for two minutes). A device must name the run. */
export const listPullRequests = (c: MeshClient, runId: string, refresh = false) => c.listPullRequests({ runId, refresh })

/** The repos the host can start work in (quick, from git); with `repo`, that one fetched, with its branches and open pull requests. */
export const listProjects = (c: MeshClient, repo = '', quick = false) => c.listProjects(quick ? { repo, quick } : { repo })

/** Holds a pull request's merge, or releases it: a root never merges a held one. */
export const holdPullRequest = (c: MeshClient, url: string, release = false) => c.holdPullRequest({ meta: meta(), url, release })

/** Lifts a usage-limit hold now instead of at its reset, the same as `mesh clear-hold --kind <kind> --model <model>`; an empty model lifts every hold of the kind, and an empty account every account's. A device's call: an agent cannot lift its own limit. */
export const clearModelHold = (c: MeshClient, kind: string, model = '', account = '') => c.clearModelHold({ meta: meta(), kind, model, account })

export const listSettings = (c: MeshClient, prefix = '') => c.listSettings({ prefix })

export const listProfiles = (c: MeshClient) => c.listProfiles({})

/** Each installed CLI's accounts, in pick order, the implicit `default` account (the user's own login) first. */
export const listAccounts = (c: MeshClient) => c.listAccounts({})

/** Adds an account of a CLI: a home login or an API key (`provider` for OpenCode's key). The host refuses a method its CLI cannot use. */
export const addAccount = (c: MeshClient, input: { cli: string; name: string; paid?: boolean; method?: string; provider?: string }) =>
  c.addAccount({ meta: meta(), cli: input.cli, name: input.name, paid: input.paid ?? false, method: input.method ?? '', provider: input.provider ?? '' })

/** Renames an account, moves it in the pick order (`position`, 1 is first and 0 keeps it), or marks it paid or free. */
export const updateAccount = (c: MeshClient, input: { cli: string; id: string; name?: string; position?: number; plan?: AccountPlan }) =>
  c.updateAccount({ meta: meta(), cli: input.cli, id: input.id, name: input.name ?? '', position: input.position ?? 0, plan: input.plan ?? AccountPlan.UNSPECIFIED })

/** Removes an account and its private dir; a refused answer names the agents still bound to it (`inUse`). */
export const removeAccount = (c: MeshClient, cli: string, id: string) => c.removeAccount({ meta: meta(), cli, id })

/** Stores an account's API key: the host checks it before saving it, and never returns it. */
export const setAccountKey = (c: MeshClient, cli: string, id: string, key: string) => c.setAccountKey({ meta: meta(), cli, id, key })

/** Opens the terminal that logs an account in; the answer carries the terminal's id and the first https URL its screen showed. */
export const loginAccount = (c: MeshClient, cli: string, id: string) => c.loginAccount({ meta: meta(), cli, id })

/** The hosts paired to this one, newest first (a phone on another machine picks where a worker runs). */
export const listHosts = (c: MeshClient) => c.listHosts({})

/** Set a setting to a JSON value; the host checks it against the setting's schema and says what's wrong. */
export const setSetting = (c: MeshClient, key: string, value: JsonValue) => c.setSetting({ meta: meta(), key, value: fromJson(ValueSchema, value) })

export const resetSetting = (c: MeshClient, key: string) => c.resetSetting({ meta: meta(), key })

/**
 * A one-time pairing token and its `agentmesh://pair` link, for a new device (a QR code and a link to copy). Only
 * the host's own device may ask: a paired device is refused.
 */
export const createPairing = (c: MeshClient, input: { name: string; readOnly: boolean; ttlSeconds: number; directUrl: string; web?: boolean }) =>
  c.createPairing({ meta: meta(), name: input.name, readOnly: input.readOnly, ttlSeconds: BigInt(input.ttlSeconds), directUrl: input.directUrl, web: input.web ?? false })

/**
 * Signs a browser in to the host through its relay with a code (docs/relay.md, "Pairing drops"): with no code the
 * host makes one for the browser to enter; with a browser's code (or its `agentmesh://browser` link) it approves that
 * browser. The host's own device or a paired device may ask, never a read-only one.
 */
export const pairBrowser = (c: MeshClient, input: { code: string; readOnly: boolean }) => c.pairBrowser({ meta: meta(), code: input.code, name: '', readOnly: input.readOnly })

export const listDevices = (c: MeshClient) => c.listDevices({ includeRevoked: false })

/** Ends a device's access: its token stops working and its open streams close. */
export const revokeDevice = (c: MeshClient, deviceId: string) => c.revokeDevice({ meta: meta(), deviceId })

/** The host's built-in Tailscale node (`meshd --tailscale`). Only the host's own device may ask: a paired device is refused. */
export const tailnetStatus = (c: MeshClient) => c.tailnetStatus({})

/** Quota usage (Claude's windows, agy's rows and tiers) and the reserve line, the same as `mesh usage`; `refresh` skips the host's cache. */
export const getUsage = (c: MeshClient, refresh = false) => c.getUsage({ refresh })

/**
 * Spend from the session files, the same as `mesh cost`. A device names a run, or a window back from now (`24h`, `7d`):
 * the host refuses a request that names neither.
 */
export const getCost = (c: MeshClient, scope: { runId: string } | { since: string }, agents = false) => c.getCost({ agents, runId: '', since: '', ...scope })


/** A run's mode, or a project's (`repo`): `economy`, `balanced`, `quality`, `inherit`, or empty to read what applies. */
export const setMode = (c: MeshClient, scope: { runId: string } | { repo: string }, mode = '') => c.setMode({ meta: meta(), mode, pace: '', runId: '', repo: '', ...scope })
/** Reads or sets the pace alone (an empty mode leaves the mode as it is). */
export const setPace = (c: MeshClient, scope: { runId: string } | { repo: string }, pace = '') => c.setMode({ meta: meta(), mode: '', pace, runId: '', repo: '', ...scope })
/** One run as the user who comes back to it needs it; `sinceSeq` is what the device last saw, so the host counts what happened since. */
export const getRunOverview = (c: MeshClient, runId: string, sinceSeq = 0n) => c.getRunOverview({ runId, sinceSeq })

/** The run's held work: pieces the lead set aside for later. */
export const listBacklog = (c: MeshClient, runId: string) => c.listBacklog({ runId })

export const removeBacklogItem = (c: MeshClient, id: string) => c.removeBacklogItem({ meta: meta(), id })

/** What starts by itself on the host: its schedules. */
export const listSchedules = (c: MeshClient) => c.listSchedules({})

export const switchSchedule = (c: MeshClient, id: string, on: boolean) => (on ? c.enableSchedule({ meta: meta(), id }) : c.disableSchedule({ meta: meta(), id }))

/** Deletes a schedule with its history; the runs it started stay. */
export const deleteSchedule = (c: MeshClient, id: string) => c.deleteSchedule({ meta: meta(), id })

/** Asks the lead to start a held piece of work now. */
export const requestBacklogStart = (c: MeshClient, id: string) => c.requestBacklogStart({ meta: meta(), id })

export const listPlugins = (c: MeshClient) => c.listPlugins({})

/** Installs a plugin from a folder or a git URL (at `ref`, when given). */
export const installPlugin = (c: MeshClient, source: string, ref = '') => c.installPlugin({ meta: meta(), source, ref })

export const removePlugin = (c: MeshClient, name: string) => c.removePlugin({ meta: meta(), name })

/** The knowledge store (hosts and notes) of the host's home: the same as `mesh knowledge`. */
export const listKnowledge = (c: MeshClient) => c.listKnowledge({})

export const setKnowledgeHost = (c: MeshClient, h: Omit<MessageInitShape<typeof SetKnowledgeHostRequestSchema>, 'meta' | '$typeName'>) => c.setKnowledgeHost({ meta: meta(), ...h })

/** Says whether a host of the store is the user's own or an organisation's, leaving the rest of its entry. */
export const setKnowledgeHostOwner = (c: MeshClient, name: string, owner: KnowledgeOwner, org: string) => c.setKnowledgeHostOwner({ meta: meta(), name, owner, org })

export const deleteKnowledgeHost = (c: MeshClient, name: string) => c.deleteKnowledgeHost({ meta: meta(), name })

export const setKnowledgeNote = (c: MeshClient, n: Omit<MessageInitShape<typeof SetKnowledgeNoteRequestSchema>, 'meta' | '$typeName'>) => c.setKnowledgeNote({ meta: meta(), ...n })

export const deleteKnowledgeNote = (c: MeshClient, name: string) => c.deleteKnowledgeNote({ meta: meta(), name })

/** Says whether a paired host's link (a device of class host) belongs to the user and so may use this host's store. */
export const setHostOwned = (c: MeshClient, device: string, owned: boolean) => c.setHostOwned({ meta: meta(), device, owned })

/** The secrets' metadata: what each is and what may use it, never a value. */
export const listSecrets = (c: MeshClient) => c.listSecrets({})

/** Stores or replaces a secret's value (typed in a password field; the host keeps it encrypted and returns none). */
export const setSecret = (c: MeshClient, name: string, kind: string, about: string, value: string) =>
  c.setSecret({ meta: meta(), name, kind, about, value: new TextEncoder().encode(value) })

export const deleteSecret = (c: MeshClient, name: string) => c.deleteSecret({ meta: meta(), name })

/** Replaces a secret's whole policy: give every field (it is read first with `listSecrets`). */
export const setSecretPolicy = (c: MeshClient, p: Omit<MessageInitShape<typeof SetSecretPolicyRequestSchema>, 'meta' | '$typeName'>) => c.setSecretPolicy({ meta: meta(), ...p })

/** Approves or declines a pending secret use request (a device of the home host only). */
export const decideSecretUse = (c: MeshClient, p: Omit<MessageInitShape<typeof DecideSecretUseRequestSchema>, 'meta' | '$typeName'>) => c.decideSecretUse({ meta: meta(), ...p })

/** The user's connected services: which accounts are signed in, never a sign-in. */
export const listConnectors = (c: MeshClient) => c.listConnectors({})

/** Starts a sign-in; the answer is the page to open. Google's client secret is typed in a password field. */
export const connectConnector = (c: MeshClient, p: { provider: string; clientId?: string; clientSecret?: string; name?: string }) => c.connectConnector({ meta: meta(), ...p })

/** Finishes a sign-in with the address its browser ended on, when that browser is not on the host; with none, says how it stands. */
export const finishConnector = (c: MeshClient, id: string, url: string) => c.finishConnector({ meta: meta(), id, url })

/** Signs an account out; `forget` also drops it and which projects may use it. */
export const disconnectConnector = (c: MeshClient, provider: string, forget = false) => c.disconnectConnector({ meta: meta(), provider, forget })

export const renameConnectorAccount = (c: MeshClient, account: string, name: string) => c.renameConnectorAccount({ meta: meta(), account, name })

/** Says what one project's agents may do as an account, or takes it away from them. */
export const setConnectorAccess = (c: MeshClient, p: Omit<MessageInitShape<typeof SetConnectorAccessRequestSchema>, 'meta' | '$typeName'>) => c.setConnectorAccess({ meta: meta(), ...p })

/** The calls of this host's agents that wait for the user. */
export const listConnectorRequests = (c: MeshClient) => c.listConnectorRequests({})

/** Makes a waiting call, once, or drops it; `forAgent` also lets its agent keep changing that one shared file. */
export const decideConnectorRequest = (c: MeshClient, p: { id: string; decline?: boolean; forAgent?: boolean; forProject?: boolean; forEveryProject?: boolean }) => c.decideConnectorRequest({ meta: meta(), ...p })
/** Take back a permission to act without asking. */
export const disallowConnector = (c: MeshClient, id: string) => c.disallowConnector({ meta: meta(), id })

/** Revokes one approved (program, host, dir) pair of a secret (a device of the home host only). */
export const revokeSecretGrant = (c: MeshClient, p: Omit<MessageInitShape<typeof RevokeSecretGrantRequestSchema>, 'meta' | '$typeName'>) => c.revokeSecretGrant({ meta: meta(), ...p })

/** What a knowledge entry (`host` or `note`) was before, newest first. */
export const knowledgeLog = (c: MeshClient, entry: string, name: string) => c.knowledgeLog({ entry, name })

/** Puts a knowledge entry back to an earlier version, as a new version. */
export const revertKnowledge = (c: MeshClient, entry: string, name: string, version: number) => c.revertKnowledge({ meta: meta(), entry, name, version })

/** A project folder's own scopes of guidance, general ones first: the host names them. */
export const projectGuidance = (c: MeshClient, dir: string) => c.getGuidance({ dir, part: 'project' })

/** Every scope that has guidance, the `topic:` ones included (the user only). */
export const listGuidance = (c: MeshClient) => c.getGuidance({ list: true })

/** A scope's guidance versions, newest first (the first one's text is the guidance now). `scope` is `all`, `group:<name>`, `repo:<key>`, or `repo` with the repo's `dir`. */
export const guidanceLog = (c: MeshClient, scope: string, dir = '', limit = 20) => c.guidanceLog({ scope, dir, limit })

/** Replaces a scope's guidance (an empty text clears it); every change is a version. `changed` false: it was that already. */
export const setGuidance = (c: MeshClient, scope: string, body: string, dir = '') => c.setGuidance({ meta: meta(), scope, body, dir })

/** Puts a scope back to an earlier version's text, as a new version. */
export const revertGuidance = (c: MeshClient, scope: string, version: bigint, dir = '') => c.revertGuidance({ meta: meta(), scope, version, dir })

/** Where a lead could work, for what was typed: the host's repos and folders, or the user's GitHub. */
export const listPlaces = (c: MeshClient, query: string, source: PlaceSource) => c.listPlaces({ query, source })

/** What starting in a folder, a git URL or a new project would do there, and why it can't. */
export const checkPlace = (c: MeshClient, at: { path?: string; url?: string; name?: string; task?: string; github?: boolean }) => c.checkPlace(at)

/** Clones, makes or readies the project, then starts the lead in it (`listProjectStarts` follows it). */
export const startProject = (c: MeshClient, at: { path?: string; url?: string; name?: string; expectedPath?: string; github?: boolean; firstCommitSeen?: string; lead: MessageInitShape<typeof SpawnAgentRequestSchema> }) => c.startProject({ meta: meta(), ...at })

export const listProjectStarts = (c: MeshClient) => c.listProjectStarts({})

/** Cancels a project start, or forgets one that is over. */
export const endProjectStart = (c: MeshClient, id: string, keepRun = false) => c.endProjectStart({ meta: meta(), id, keepRun })

/** What one file of an agent's change is, as a diff. */
export const getAgentFileDiff = (c: MeshClient, agent: string, path: string) => c.getAgentFileDiff({ agent, path })

/** Ends an agent for good, with the ones it started: its conversation and its clean worktree go. */
export const deleteAgent = (c: MeshClient, agent: string) => c.deleteAgent({ meta: meta(), agent })

/** Work its lead holds for an agent until something else is done: sends it now, or drops it. */
export const sendHeldTask = (c: MeshClient, id: string) => c.sendHeldTask({ meta: meta(), id })
export const cancelHeldTask = (c: MeshClient, id: string) => c.cancelHeldTask({ meta: meta(), id })

/** The host's log after an event, up to `last`: only `runId`'s events, all when it is empty. A quiet stream is a read log. */
export async function readLog(c: MeshClient, at: { generation: string; after: bigint; last: bigint; runId: string }, signal: AbortSignal): Promise<Event[]> {
  const out: Event[] = []
  const ctl = new AbortController()
  const stop = () => ctl.abort()
  signal.addEventListener('abort', stop)
  let quiet = setTimeout(stop, 15_000)
  try {
    for await (const { frame } of c.subscribeEvents({ cursor: { generation: at.generation, seq: at.after }, runId: at.runId }, { signal: ctl.signal })) {
      clearTimeout(quiet)
      quiet = setTimeout(stop, 3000)
      if (frame.case !== 'event') continue
      if (frame.value.seq > at.last) break
      out.push(frame.value)
      if (frame.value.seq === at.last) break
    }
  } catch (e) {
    if (!ctl.signal.aborted) throw e
  } finally {
    clearTimeout(quiet)
    signal.removeEventListener('abort', stop)
    stop()
  }
  return out
}

/** The host's runs, the closed ones too. */
export const listRuns = (c: MeshClient) => c.listRuns({ all: true })
/** A run's agents, a closed run's too. */
export const listAgents = (c: MeshClient, runId: string) => c.listAgents({ runId })
