import { AgentRole, type Agent, type Run } from '@/gen/agentmesh/v1/types_pb'
import { PlaceKind, type FirstCommit, type Place } from '@/gen/agentmesh/v1/mesh_pb'
import { addAttachment, listModelChoices, promptAgent, setLanguage, setMode, setPace, setSetting, spawnAgent, startProject, startRun, stopRun } from '@/actions'
import { attachRef } from '@/attachments'
import { askLines, runAutonomyOf, type RunLevel } from '@/autonomy'
import { choiceKey, saveChoice, slugOf, titleOf } from '@/drafts'
import { withProjectLaunch } from '@/launch-flags'
import type { AppModel, HostRuntime } from '@/model'
import { refusal } from '@/models'
import { jsonOf } from '@/prefs'
import { repoName } from '@/derive'
import type { Project } from '../lists'
import { hiddenKey } from '../menus'
import type { Tile } from './box'
import { followStarts } from './starts'
import { t } from '@/lang'

/** What a new agent runs on; empty is the host's own pick. */
export interface Pick { kind: string; model: string; effort: string; account: string }
export const AUTOMATIC: Pick = { kind: '', model: '', effort: '', account: '' }

/** What a new agent starts with beyond its message, behind "More". */
export interface More {
  /** The branch or commit its worktree starts from; empty: the default branch. */
  base: string
  /** Extra arguments for its CLI, when they were changed here. */
  launch?: { kind: string; args: string[] }
  remember: boolean
  level: RunLevel
  ask: string
  /** The computer it runs on; empty: this one. */
  host: string
  language: string
  /** The user's own conversation with the CLI, outside the mesh. */
  plain: boolean
}
export const NO_MORE: More = { base: '', remember: false, level: 'inherit', ask: '', host: '', language: '', plain: false }
export const moreCount = (m: More, kind: string) => [m.base, m.launch?.kind === kind, m.level !== 'inherit', askLines(m.ask).length > 0, m.host, m.language, m.plain].filter(Boolean).length

/** Where a lead starts: a project the host has, or a place that becomes one. */
export type Where = { project: Project } | { place: Place; firstCommit?: FirstCommit; /** The name the user gave it, if they did. */ name?: string; /** A new project also gets a private GitHub repo. */ github?: boolean }

export interface Start {
  text: string
  files: Tile[]
  /** The CLI that starts, also when the pick was the host's. */
  kind: string
  pick: Pick
  more: More
  mode: string
  pace: string
  /** The run of a start taken back to be edited: its files are there. */
  run?: string
}

export async function upload(host: HostRuntime, to: string, files: Tile[]): Promise<string[]> {
  const paths: string[] = []
  for (const f of files) paths.push(f.path ?? (await addAttachment(host.client, to, f.name, new Uint8Array(await f.file!.arrayBuffer()))).path)
  return paths
}
export const withFiles = (paths: string[], text: string) => [...paths.map(attachRef), text].filter(Boolean).join('\n')

export function keep(host: HostRuntime, agent: Agent, run?: Run) {
  // In the host's state now, so that its address finds it before the event comes.
  host.store.setState((s) => ({ agents: { ...s.agents, [agent.id]: agent }, runs: run ? { ...s.runs, [run.id]: run } : s.runs }))
}

async function remember(host: HostRuntime, repo: string, { more, kind }: Start) {
  if (!more.remember || !repo || more.launch?.kind !== kind) return
  await setSetting(host.client, 'launch.projects', withProjectLaunch(jsonOf(host.store.getState().settings['launch.projects']), repo, kind, more.launch.args))
}

const launchOf = ({ more, kind }: Start) => (more.launch?.kind === kind ? more.launch.args : undefined)
/** Arguments chosen for a CLI, or a conversation with it, start the agent on it, also when the pick was the host's to make. */
const kindOf = (s: Start) => s.pick.kind || (launchOf(s) || s.more.plain ? s.kind : '')

/** Starts a lead, or the user's own agent. Answers with the agent, or with nothing when the host goes on by itself: its project has to be made first, or there is no room yet (`starts.tsx` follows that). */
export async function startLead(app: AppModel, host: HostRuntime, where: Where, s: Start): Promise<Agent | undefined> {
  const { client } = host
  const project = 'project' in where ? where.project : undefined
  const made = s.run ? undefined : (await startRun(client, titleOf(s.text || s.files[0]?.name || ''), s.more.plain ? undefined : runAutonomyOf(s.more.level, s.more.ask), true)).run
  const runId = s.run ?? made?.id
  if (!runId) throw new Error(t('the host started no run'))
  let agent: Agent | undefined
  try {
    if (s.mode) await setMode(client, { runId: runId }, s.mode)
    if (s.pace) await setPace(client, { runId: runId }, s.pace)
    const task = withFiles(await upload(host, runId, s.files), s.text)
    // What the last lead of a project started with is where its next one starts.
    const choice = { kind: s.pick.kind, model: s.pick.model, effort: s.pick.effort }
    const lead = { runId: runId, slug: s.more.plain ? s.kind : 'lead', role: AgentRole.ROOT, kind: kindOf(s), tier: '', model: s.pick.model, effort: s.pick.effort, account: s.pick.account, task: s.more.plain ? '' : task, prompt: s.more.plain ? task : '', wait: true, plain: s.more.plain, base: s.more.base || undefined }
    if (!project) {
      const { place, firstCommit, name, github } = where as Exclude<Where, { project: Project }>
      const launch = launchOf(s)
      const at = place.kind === PlaceKind.REMOTE ? { url: place.url, name } : place.kind === PlaceKind.NEW ? { name: name || place.name, github: !!github, expectedPath: place.path } : { path: place.path }
      const { start } = await startProject(client, { ...at, firstCommitSeen: firstCommit?.seen, lead: { ...lead, launch: launch && { args: launch } } })
      if (start) followStarts(host, start, { language: s.more.language, choice })
      return undefined
    }
    const spawned = await spawnAgent(client, { ...lead, repo: project.group ? '' : project.repo, group: project.group, launch: launchOf(s) })
    if (spawned.start) {
      followStarts(host, spawned.start, { language: s.more.language })
      saveChoice(choiceKey(project), choice)
      app.toggleHidden(project.hostId, hiddenKey(project), false)
      await remember(host, project.repo, s).catch(() => {})
      return undefined
    }
    agent = spawned.agent
    if (!agent) throw new Error(t('the host started no agent'))
    // A lead in the operator's own folder is the operator, which has a run: the one made here is empty.
    if (agent.runId && agent.runId !== runId) void stopRun(client, runId).catch(() => {})
    if (s.more.language) agent = await setLanguage(client, { agent: agent.id }, s.more.language).then((r) => r.agent ?? agent!, () => agent!)
    keep(host, agent, made)
    if (s.more.plain && task) await promptAgent(client, agent.id, task).catch((e: unknown) => app.notify(t('It started, but its first message was not sent: {error}', { error: refusal(e) }), 'error'))
    saveChoice(choiceKey(project), choice)
    app.toggleHidden(project.hostId, hiddenKey(project), false)
    await remember(host, project.repo, s).catch(() => {})
    return agent
  } catch (e) {
    // A run with no agent is nothing to keep.
    if (!agent && made) await stopRun(client, runId).catch(() => {})
    throw e
  }
}

/** Adds an agent to a run. */
/** Answers with nothing when there is no room yet: the host starts it once there is. */
export async function startWorker(host: HostRuntime, runId: string, repo: string, s: Start): Promise<Agent | undefined> {
  const { client } = host
  let kind = kindOf(s)
  let tier = ''
  if (!s.pick.model) {
    // A worker has no default model: it starts on the tier the host's automatic pick has. Another computer has other CLIs and picks its own.
    const { clis } = await listModelChoices(client, { role: 'worker', repo: repo || undefined })
    const pick = clis.find((c) => (kind ? c.kind === kind : !s.more.host && !c.unavailable && c.default))
    if (pick?.default) [kind, tier] = [pick.kind, pick.default.tier]
  }
  const task = withFiles(await upload(host, runId, s.files), s.text)
  const { agent, start } = await spawnAgent(client, {
    wait: true,
    runId, role: AgentRole.WORKER, slug: slugOf(s.text || s.files[0]?.name || '', 'worker'), kind, tier, model: s.pick.model, effort: s.pick.effort, account: s.pick.account, task,
    // Another computer looks a bare name up among its own repos: this path is ours.
    repo: s.more.host ? repoName(repo) : repo, host: s.more.host || undefined, base: s.more.base || undefined, launch: launchOf(s),
  })
  if (start) {
    followStarts(host, start, { language: s.more.language })
    await remember(host, repo, s).catch(() => {})
    return undefined
  }
  if (!agent) throw new Error(t('the host started no agent'))
  if (s.more.language) await setLanguage(client, { agent: agent.id }, s.more.language).catch(() => {})
  keep(host, agent)
  await remember(host, repo, s).catch(() => {})
  return agent
}
