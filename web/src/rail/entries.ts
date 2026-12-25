import { archiveAgent, deleteAgent, deleteRun, openInEditor, renameRun, retireAgent, ringAgent, sendMessage, startSetup, stopRun, switchToNextModel } from '@/actions'
import type { MenuEntry } from '@/components/ui/menu'
import { leadEntries, resume, stopped } from '@/components/hand-over'
import { isLead, repoName } from '@/derive'
import { AgentRole, AgentState, MessageType, RunStatus, type Agent } from '@/gen/agentmesh/v1/types_pb'
import type { WorktreeOutcome } from '@/gen/agentmesh/v1/mesh_pb'
import type { AppModel } from '@/model'
import { tr } from '@/lang'
import { refusal } from '@/models'
import { ask } from './ask'
import { finding } from './chat/find'
import { isAlive, shortName, type Lead } from './lists'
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
  if (running === 0) return 'Nothing is running.'
  if (running === 1) return working ? '1 agent stops, and it is working now.' : '1 agent stops.'
  return `${running} agents stop${working === 0 ? '' : working === running ? ', all of them working now' : working === 1 ? ', one of them working now' : `, ${working} of them working now`}.`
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
  const name = (lead && run?.title) || (lead ? 'New run' : shortName(a))
  const home = projectOf(at, a.runId)
  ask({
    title: `Delete “${name}”?`,
    text: `${count(running.length, working)} ${members.length > 1 ? 'The chats are gone for good.' : 'The chat is gone for good.'} Work not saved in git is kept.`,
    action: 'Delete',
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
      if (stay.length > 0) app.notify(`Still on disk: ${stay.map((w) => `${w.worktree}${w.reason ? ` (${w.reason})` : ''}`).join(', ')}`)
    },
  })
}

const remove = (app: AppModel, at: HostLists, a: Agent): MenuEntry =>
  at.host.store.getState().daemon?.capabilities.includes('delete_run') ? { label: 'Delete', destructive: true, onSelect: () => deleteOne(app, at, a) } : { label: 'Delete', hint: 'update the host first', disabled: true, onSelect: () => {} }

const rename = (at: HostLists, l: Lead): MenuEntry => ({ label: 'Rename', onSelect: () => ask({ title: 'Rename', action: 'Rename', line: { label: 'Title', value: l.run.title || leadTitle(l, at.lists) }, run: (line) => renameRun(at.host.client, l.run.id, line) }) })
const addTo = (at: HostLists, l: Lead): MenuEntry => ({ label: 'Add an agent', onSelect: () => go({ at: 'new', host: at.host.info.id, run: l.run.id }) })
const pulls = (at: HostLists, runId: string): MenuEntry => ({ label: 'Pull requests', onSelect: page('pulls', `${at.host.info.id}:run:${runId}`) })

/** A mesh message, as an agent sends one: it arrives at the next turn, a task or an answer brings a stopped agent back, and a task can put a worker back into planning. */
const message = (app: AppModel, at: HostLists, a: Agent): MenuEntry => ({
  label: 'Send a message',
  onSelect: () => {
    const settings = Object.keys(at.host.store.getState().settings)
    const tiers = [...new Set(settings.flatMap((k) => (k.startsWith(`tiers.${a.kind}.`) ? [k.split('.')[2]!] : [])))]
    const task = (kind: string) => kind === String(MessageType.TASK) && a.role === AgentRole.WORKER
    openForm({
      title: `Message ${shortName(a)}`,
      verb: 'Send',
      fields: [
        { kind: 'segments', key: 'type', label: 'Kind', options: [[String(MessageType.TASK), 'Task'], [String(MessageType.ANSWER), 'Answer'], [String(MessageType.INFO), 'Info']] },
        { kind: 'switch', key: 'plan', label: 'Plan first', when: (v) => task(v.raw('type')) },
        { kind: 'pick', key: 'tier', label: 'Planning tier', value: tiers.includes(a.tier) ? a.tier : 'strong', options: tiers.map((t) => [t, t] as const), when: (v) => task(v.raw('type')) && v.on('plan') },
        { kind: 'text', key: 'body', label: 'Message' },
      ],
      run: async (v) => {
        if (!v.text('body')) throw new Error('Write the message first')
        const r = await sendMessage(at.host.client, a.id, Number(v.raw('type')), v.text('body'), task(v.raw('type')) && v.on('plan') ? { tier: v.raw('tier') } : undefined)
        // It is stored either way: the form closes, so that a second Send can't store it twice.
        if (r.resumeError) app.notify(`Sent, but it couldn’t be brought back: ${r.resumeError}`, 'error')
      },
    })
  },
})

/** The Operator ends by starting over: its chat ends and a new one begins. */
const startOver = (app: AppModel, at: HostLists, a: Agent): MenuEntry => ({
  label: 'Start over',
  onSelect: () => ask({
    title: 'Start the operator over?', text: 'This chat ends and a new one starts.', action: 'Start over',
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

/** The menu of a row in a list. */
export function rowMenu(app: AppModel, at: HostLists, a: Agent | undefined, lead?: Lead): MenuEntry[] {
  const id = at.host.info.id
  if (lead) return [...(a ? [{ label: 'Terminal', onSelect: () => go(agentRoute(id, a, 'terminal')) }] : []), rename(at, lead), addTo(at, lead), pulls(at, lead.run.id), ...(a ? ['separator' as const, remove(app, at, a)] : [])]
  if (!a) return []
  return [
    ...(a.terminalId ? [{ label: 'Terminal', onSelect: () => go(agentRoute(id, a, 'terminal')) }] : []),
    { label: 'Details', onSelect: page('details', `${id}:${a.id}`) },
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
  const key = projectOf(at, a.runId)?.key ?? (a.repo ? `${info.id}:${a.repo}` : undefined)
  const operator = mine?.run.setup
  const say = (e: unknown) => app.notify(refusal(e), 'error')
  return [
    ...(wide ? [] : (['overview', 'agents', 'changes'] as const).filter((v) => lead || v === 'changes').map((view) => ({ label: PANELS.find((p) => p.id === view)!.name, onSelect: () => go({ ...agentRoute(info.id, a), view } as Route) }))),
    { label: 'Details', onSelect: page('details', `${info.id}:${a.id}`) },
    { label: 'Find in chat', onSelect: () => finding.setState({ agent: a.id }) },
    ...(!operator ? [message(app, at, a)] : []),
    ...(key && !operator ? [{ label: 'Project shell', hint: a.repo ? repoName(a.repo) : undefined, onSelect: page('shell', key) }] : []),
    ...(!operator ? [pulls(at, a.runId)] : []),
    ...(s.daemon?.capabilities.includes('editor') && a.worktree ? [{ label: 'Open in editor', onSelect: () => void openInEditor(client, a.id).catch(say) }] : []),
    ...(wide && a.terminalId ? [{ label: 'Split view', onSelect: () => showRight('terminal') }] : []),
    'separator',
    { label: 'Go back', disabled: a.adoptedPid > 0, onSelect: () => {
      // The card is in the chat: from the terminal view it goes there first.
      const r = routeNow()
      if (r.at === 'agent' && r.view === 'terminal') go({ ...r, view: undefined })
      app.setGoBack({ hostId: info.id, agentId: a.id, entry: '', what: RewindWhat.CONVERSATION, keyboard: false })
    } },
    ...(mine && !operator ? [addTo(at, mine), ...leadEntries(app, info.id, mine.run).map((e) => ({ ...e, label: e.label.replace(/ to…$|…$/, '') })), rename(at, mine)] : []),
    ...(stopped(a) && !a.archived ? [{ label: 'Resume', onSelect: () => void resume(app, info.id, a) }, { label: 'Archive', onSelect: () => void archiveAgent(client, a.id).catch(say) }] : []),
    // At a model's limit, the next one of its chain; else its doorbell again, for unread mail it has not picked up.
    ...(a.state === AgentState.LIMITED ? [{ label: 'Switch to next model', onSelect: () => void switchToNextModel(client, a.id).catch(say) }] : isAlive(a) && !operator ? [{ label: 'Ring', onSelect: () => void ringAgent(client, a.id).catch(say) }] : []),
    'separator',
    operator ? startOver(app, at, a) : remove(app, at, a),
  ]
}
