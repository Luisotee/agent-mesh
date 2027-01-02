import { archiveAgent, deleteAgent, deleteRun, openInEditor, renameRun, retireAgent, ringAgent, sendMessage, startSetup, stopRun, switchToNextModel } from '@/actions'
import type { MenuEntry } from '@/components/ui/menu'
import { leadEntries, resume, stopped } from '@/components/hand-over'
import { isAsleep, isLead, repoName } from '@/derive'
import { AgentRole, AgentState, MessageType, RunStatus, type Agent } from '@/gen/agentmesh/v1/types_pb'
import type { WorktreeOutcome } from '@/gen/agentmesh/v1/mesh_pb'
import type { AppModel } from '@/model'
import { t, tr } from '@/lang'
import { refusal } from '@/models'
import { ask } from './ask'
import { finding } from './chat/find'
import { isAlive, isOperator, shortName, type Lead } from './lists'
import { PANELS, showRight } from './right/state'
import { openForm } from './pages/form'
import { go, projectRoute, routeNow, type Route } from './router'
import type { HostLists } from './use'
import { leadTitle } from './words'
import { RewindWhat } from '@/gen/agentmesh/v1/chat_pb'

/** What can be done to a lead or an agent, in the desktop app's words (`app/crates/app/src/entries.rs`): the menus of the lists and of the chat read it here. */

const agentRoute = (hostId: string, a: Agent, view?: 'terminal' | 'changes'): Route => ({ at: 'agent', host: hostId, agent: a.id, view })
const page = (id: string, sub: string) => () => go({ at: 'page', page: id, sub })
const projectOf = (at: HostLists, runId: string) => at.lists.projects.find((p) => [...p.leads, ...p.earlier].some((l) => l.run.id === runId))

const count = (running: number, working: number): string => {
  if (running === 0) return t('Nothing is running.')
  if (running === 1) return working ? t('1 agent stops, and it is working now.') : t('1 agent stops.')
  if (working === 0) return t('{n} agents stop.', { n: running })
  if (working === running) return t('{n} agents stop, all of them working now.', { n: running })
  return working === 1 ? t('{n} agents stop, one of them working now.', { n: running }) : t('{n} agents stop, {working} of them working now.', { n: running, working })
}

/** The one way anything here ends: its agents stop, then the chats are deleted. Work that is not in git stays on the disk. */
export function deleteOne(app: AppModel, at: HostLists, a: Agent): void {
  const { client, store, info } = at.host
  const s = store.getState()
  const lead = isLead(a) && !a.parentId
  const run = s.runs[a.runId]
  const under = (x: Agent | undefined): boolean => !!x && (x.id === a.id || under(s.agents[x.parentId]))
  const members = Object.values(s.agents).filter((x) => x.runId === a.runId && (lead || under(x)))
  const running = members.filter(isAlive)
  const working = running.filter((x) => at.lists.views[x.id]?.bucket === 'working').length
  const name = (lead && run?.title) || (lead ? t('New run') : shortName(a))
  const home = projectOf(at, a.runId)
  ask({
    title: t('Delete “{name}”?', { name }),
    text: [count(running.length, working), members.length > 1 ? t('The chats are gone for good.') : t('The chat is gone for good.'), t('Work not saved in git is kept.')].join(' '),
    action: t('Delete'),
    danger: true,
    run: async () => {
      let kept: WorktreeOutcome[]
      if (lead) {
        if (run?.status === RunStatus.OPEN) await stopRun(client, a.runId)
        kept = (await deleteRun(client, a.runId)).worktrees
      } else {
        // One that already stopped with its parent refuses: the delete says whether anything still runs.
        for (const x of running) await retireAgent(client, x.id).catch(() => {})
        kept = (await deleteAgent(client, a.id)).worktrees
      }
      const open = routeNow()
      if (open.at === 'agent' && members.some((x) => x.id === open.agent)) {
        const up = !lead && Object.values(store.getState().agents).find((x) => x.runId === a.runId && isLead(x))
        go(up ? agentRoute(info.id, up) : home ? projectRoute(home) : { at: 'home' }, true)
      }
      const stay = kept.filter((w) => !w.worktreeRemoved && w.worktree)
      if (stay.length > 0) app.notify(t('Still on disk: {paths}', { paths: stay.map((w) => `${w.worktree}${w.reason ? ` (${tr(w.reason)})` : ''}`).join(', ') }))
    },
  })
}

const remove = (app: AppModel, at: HostLists, a: Agent): MenuEntry =>
  at.host.store.getState().daemon?.capabilities.includes('delete_run') ? { label: t('Delete'), destructive: true, onSelect: () => deleteOne(app, at, a) } : { label: t('Delete'), hint: t('update the host first'), disabled: true, onSelect: () => {} }

const rename = (at: HostLists, l: Lead): MenuEntry => ({ label: t('Rename'), onSelect: () => ask({ title: t('Rename'), action: t('Rename'), line: { label: t('Title'), value: l.run.title || leadTitle(l, at.lists) }, run: (line) => renameRun(at.host.client, l.run.id, line) }) })
const addTo = (at: HostLists, l: Lead): MenuEntry => ({ label: t('Add an agent'), onSelect: () => go({ at: 'new', host: at.host.info.id, run: l.run.id }) })
const pulls = (at: HostLists, runId: string): MenuEntry => ({ label: t('Pull requests'), onSelect: page('pulls', `${at.host.info.id}:run:${runId}`) })

/** A mesh message, as an agent sends one: it arrives at the next turn, a task or an answer brings a stopped agent back, and a task can put a worker back into planning. */
const message = (app: AppModel, at: HostLists, a: Agent): MenuEntry => ({
  label: t('Send a message'),
  onSelect: () => {
    const settings = Object.keys(at.host.store.getState().settings)
    const tiers = [...new Set(settings.flatMap((k) => (k.startsWith(`tiers.${a.kind}.`) ? [k.split('.')[2]!] : [])))]
    const task = (kind: string) => kind === String(MessageType.TASK) && a.role === AgentRole.WORKER
    openForm({
      title: t('Message {name}', { name: shortName(a) }),
      verb: t('Send'),
      fields: [
        { kind: 'segments', key: 'type', label: t('Kind'), options: [[String(MessageType.TASK), t('Task')], [String(MessageType.ANSWER), t('Answer')], [String(MessageType.INFO), t('Info')]] },
        { kind: 'switch', key: 'plan', label: t('Plan first'), when: (v) => task(v.raw('type')) },
        { kind: 'pick', key: 'tier', label: t('Planning tier'), value: tiers.includes(a.tier) ? a.tier : 'strong', options: tiers.map((x) => [x, x] as const), when: (v) => task(v.raw('type')) && v.on('plan') },
        { kind: 'text', key: 'body', label: t('Message') },
      ],
      run: async (v) => {
        if (!v.text('body')) throw new Error(t('Write the message first'))
        const r = await sendMessage(at.host.client, a.id, Number(v.raw('type')), v.text('body'), task(v.raw('type')) && v.on('plan') ? { tier: v.raw('tier') } : undefined)
        // It is stored either way: the form closes, so that a second Send can't store it twice.
        if (r.resumeError) app.notify(t('Sent, but it couldn’t be brought back: {why}', { why: r.resumeError }), 'error')
      },
    })
  },
})

/** The Operator ends by starting over: its chat ends and a new one begins. */
const startOver = (app: AppModel, at: HostLists, a: Agent): MenuEntry => ({
  label: t('Start over'),
  onSelect: () => ask({
    title: t('Start the operator over?'), text: t('This chat ends and a new one starts.'), action: t('Start over'),
    run: async () => {
      const fresh = !!at.host.store.getState().daemon?.capabilities.includes('setup_fresh')
      if (!fresh) await retireAgent(at.host.client, a.id) // an older host: the best it can do
      const { agent, run, note } = await startSetup(at.host.client, '', '', fresh)
      if (note) app.notify(tr(note))
      if (!agent) return
      at.host.store.setState((s) => ({ agents: { ...s.agents, [agent.id]: agent }, runs: run ? { ...s.runs, [run.id]: run } : s.runs }))
      go(agentRoute(at.host.info.id, agent), true)
    },
  }),
})

/** A builder's way to the conversation that planned its work, which has no row of its own while it stands by. */
function plannerChat(at: HostLists, a: Agent): MenuEntry[] {
  const planner = Object.values(at.host.store.getState().agents).find((x) => x.executorId === a.id)
  return planner ? [{ label: t('Planner’s chat'), onSelect: () => go(agentRoute(at.host.info.id, planner)) }] : []
}

/** Whether an agent's terminal can be opened: opening a sleeping one's wakes it. */
export const hasTerminal = (a: Agent) => !!a.terminalId || isAsleep(a)

/** The menu of a row in a list. */
export function rowMenu(app: AppModel, at: HostLists, a: Agent | undefined, lead?: Lead): MenuEntry[] {
  const id = at.host.info.id
  if (lead) return [...(a ? [{ label: t('Terminal'), onSelect: () => go(agentRoute(id, a, 'terminal')) }] : []), rename(at, lead), addTo(at, lead), pulls(at, lead.run.id), ...(a ? ['separator' as const, remove(app, at, a)] : [])]
  if (!a) return []
  return [
    ...(hasTerminal(a) ? [{ label: t('Terminal'), onSelect: () => go(agentRoute(id, a, 'terminal')) }] : []),
    { label: t('Details'), onSelect: page('details', `${id}:${a.id}`) },
    ...plannerChat(at, a),
    message(app, at, a),
    'separator',
    remove(app, at, a),
  ]
}

/** The "…" of an open chat. */
export function chatMenu(app: AppModel, at: HostLists, a: Agent, lead: Lead | undefined, wide: boolean): MenuEntry[] {
  const { client, info, store } = at.host
  const s = store.getState()
  const mine = lead && isLead(a) ? lead : undefined
  const project = projectOf(at, a.runId)
  const key = project?.general ? undefined : (project?.key ?? (a.repo ? `${info.id}:${a.repo}` : undefined))
  const operator = isOperator(s, mine?.run)
  const say = (e: unknown) => app.notify(refusal(e), 'error')
  return [
    ...(wide ? [] : (['overview', 'agents', 'changes'] as const).filter((v) => lead || v === 'changes').map((view) => ({ label: tr(PANELS.find((p) => p.id === view)!.name), onSelect: () => go({ ...agentRoute(info.id, a), view } as Route) }))),
    { label: t('Details'), onSelect: page('details', `${info.id}:${a.id}`) },
    ...plannerChat(at, a),
    { label: t('Find in chat'), onSelect: () => finding.setState({ agent: a.id }) },
    ...(!operator ? [message(app, at, a)] : []),
    ...(key && !operator ? [{ label: t('Project shell'), hint: a.repo ? repoName(a.repo) : undefined, onSelect: page('shell', key) }] : []),
    ...(!operator ? [pulls(at, a.runId)] : []),
    ...(s.daemon?.capabilities.includes('editor') && a.worktree ? [{ label: t('Open in editor'), onSelect: () => void openInEditor(client, a.id).catch(say) }] : []),
    ...(wide && a.terminalId ? [{ label: t('Split view'), onSelect: () => showRight('terminal') }] : []),
    'separator',
    { label: t('Go back'), disabled: a.adoptedPid > 0, onSelect: () => {
      // The card is in the chat: from the terminal view it goes there first.
      const r = routeNow()
      if (r.at === 'agent' && r.view === 'terminal') go({ ...r, view: undefined })
      app.setGoBack({ hostId: info.id, agentId: a.id, entry: '', what: RewindWhat.CONVERSATION, keyboard: false })
    } },
    ...(mine && !operator ? [addTo(at, mine), ...leadEntries(app, info.id, mine.run).map((e) => ({ ...e, label: e.label.replace(/ to…$|…$/, '') })), rename(at, mine)] : []),
    ...(stopped(a) && !a.archived ? [{ label: t('Resume'), onSelect: () => void resume(app, info.id, a) }, { label: t('Archive'), onSelect: () => void archiveAgent(client, a.id).catch(say) }] : []),
    // At a model's limit, the next one of its chain; else its doorbell again, for unread mail it has not picked up.
    ...(a.state === AgentState.LIMITED ? [{ label: t('Switch to next model'), onSelect: () => void switchToNextModel(client, a.id).catch(say) }] : isAlive(a) && !operator ? [{ label: t('Ring'), onSelect: () => void ringAgent(client, a.id).catch(say) }] : []),
    'separator',
    operator ? startOver(app, at, a) : remove(app, at, a),
  ]
}
