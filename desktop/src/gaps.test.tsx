import { create, fromJson } from '@bufbuild/protobuf'
import { ValueSchema, timestampFromMs } from '@bufbuild/protobuf/wkt'
import { Code, ConnectError } from '@connectrpc/connect'
import { act, cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { DesktopApi } from '../shared/api'
import { ProjectSidebar } from './components/project-sidebar'
import { NewRunDialog } from './components/spawn-dialogs'
import { SidePanel } from './components/side-panel'
import { DropEdges } from './components/panes'
import { TabBar } from './components/tab-bar'
import { WaitingList } from './components/waiting-list'
import { WatchAll } from './components/watch-all'
import { AppContext } from './context'
import { ReadTranscriptResponseSchema } from './gen/agentmesh/v1/chat_pb'
import { GetAgentResponseSchema, GetCostResponseSchema, GetUsageResponseSchema, ListProjectsResponseSchema, ModelSwapSchema, PendingPermissionSchema, PermissionKind, ProjectSchema, ViewRequestSchema, WaitingKind, WaitingSchema } from './gen/agentmesh/v1/mesh_pb'
import { AgentRole, AgentSchema, AgentState, MessageSchema, MessageType, RunSchema, RunStatus, SettingSchema$ as SettingDescriptor, SettingSchemaSchema } from './gen/agentmesh/v1/types_pb'
import { createAppModel, offerView, showView, type HostRuntime } from './model'
import { ViewToasts } from './components/view-toasts'
import { useShortcuts } from './shortcuts'
import { createHostStore } from './store'

afterEach(cleanup)

const agent = (id: string, o: Parameters<typeof create<typeof AgentSchema>>[1] = {}) => create(AgentSchema, { id, name: id, runId: 'r1', repo: '/p/app', kind: 'claude', createdAt: timestampFromMs(1000), state: AgentState.IDLE, ...o })
const list = (key: string, v: string[]) => create(SettingDescriptor, { key, value: fromJson(ValueSchema, v), isSet: true, schema: create(SettingSchemaSchema, { type: 'strings' }) })

function fixture() {
  const store = createHostStore()
  const agents = [agent('lead', { role: AgentRole.ROOT, name: 'app-lead' }), agent('w1', { role: AgentRole.WORKER, name: 'app-fix', parentId: 'lead', state: AgentState.NEEDS_INPUT, needsInput: 1 })]
  store.setState({
    conn: { kind: 'ready', hello: { capabilities: [] } as never },
    synced: true,
    runs: { r1: create(RunSchema, { id: 'r1', title: 'ship it', status: RunStatus.OPEN }) },
    agents: Object.fromEntries(agents.map((a) => [a.id, a])),
    messageLoad: { r1: 'loaded' },
  })
  const client = {
    startRun: vi.fn(async (_req: unknown) => ({ run: { id: 'r9' } })),
    renameRun: vi.fn(async (_req: unknown): Promise<unknown> => ({})),
    decidePermission: vi.fn(async (_req: unknown): Promise<unknown> => ({})),
    sendMessage: vi.fn(async (_req: unknown) => ({})),
    setSetting: vi.fn(async (_req: unknown) => ({})),
    listProjects: vi.fn(async (_req: unknown) => create(ListProjectsResponseSchema)),
    spawnAgent: vi.fn(async (_req: unknown) => ({ agent: { id: 'new' } })),
    getAgent: vi.fn(async (_req: unknown) => create(GetAgentResponseSchema)),
    getCost: vi.fn(async (_req: unknown) => create(GetCostResponseSchema)),
    getUsage: vi.fn(async (_req: unknown) => create(GetUsageResponseSchema)),
    readTranscript: vi.fn(async (_req: unknown) => create(ReadTranscriptResponseSchema, { supported: true })),
  }
  const host = { info: { id: 'h1', name: 'home', kind: 'state-dir', target: '/s' }, store, client, connection: { retryNow: vi.fn(), stop: vi.fn() }, loadMessages: vi.fn() } as unknown as HostRuntime
  const api = { hosts: { list: async () => [], add: vi.fn(), remove: vi.fn(), fixed: false }, request: vi.fn(), links: { take: async () => undefined, onOpen: vi.fn(() => () => {}) }, shell: { notify: vi.fn(), setWaiting: vi.fn(), configure: vi.fn(), onNotificationClick: vi.fn(() => () => {}) } } as unknown as DesktopApi
  const model = createAppModel(api)
  model.store.setState({ loaded: true, hosts: [host], hostId: 'h1' })
  const wrap = (ui: React.ReactNode) => <AppContext.Provider value={model}>{ui}</AppContext.Provider>
  return { host, client, model, wrap }
}

const lastReq = <T,>(fn: { mock: { calls: unknown[][] } }) => fn.mock.calls.at(-1)![0] as T

describe('rows under "Waiting on you" jump to their thing', () => {
  it('opens a pull request to merge on its owner with the side panel, and a question at its card', async () => {
    const { host, model, wrap } = fixture()
    const q = create(MessageSchema, { id: 'q1', runId: 'r1', type: MessageType.QUESTION, toId: 'user', body: 'ok?', from: { $typeName: 'agentmesh.v1.Actor', id: 'lead', name: 'app-lead', class: 0, runId: 'r1' } })
    host.store.setState({
      waiting: [
        create(WaitingSchema, { kind: WaitingKind.PR, runId: 'r1', agentId: 'w1', detail: '#12', prUrl: 'https://github.com/o/r/pull/12', forUser: true }),
        create(WaitingSchema, { kind: WaitingKind.QUESTION, runId: 'r1', agentId: 'lead', message: q, forUser: true }),
      ],
    })
    render(wrap(<WaitingList host={host} />))
    const list = screen.getByRole('region', { name: 'Waiting on you' })
    expect(list).toHaveTextContent('app-fix has a pull request to merge')
    expect(list).toHaveTextContent('#12')
    await userEvent.click(screen.getByRole('button', { name: /app-lead asked a question/ }))
    expect(model.store.getState()).toMatchObject({ agentId: 'lead', focusMessage: { hostId: 'h1', id: 'q1' } })
    await userEvent.click(screen.getByRole('button', { name: /app-fix has a pull request/ }))
    expect(model.store.getState()).toMatchObject({ agentId: 'w1', panelOpen: true })
  })
})

describe('permission prompts under "Waiting on you"', () => {
  const prompt = create(PendingPermissionSchema, { id: 'p1', runId: 'r1', agentId: 'w1', agentName: 'app-fix', parentId: 'lead', forUser: true, tool: 'Bash', summary: 'rm -rf build' })
  const held = (host: HostRuntime) =>
    host.store.setState({ waiting: [create(WaitingSchema, { kind: WaitingKind.INPUT, runId: 'r1', agentId: 'w1' })], permissions: [prompt] })

  it('replaces the "needs you in its terminal" row of the agent with the tool, what it touches and who it is held for', () => {
    const { host, wrap } = fixture()
    held(host)
    render(wrap(<WaitingList host={host} />))
    const list = screen.getByRole('region', { name: 'Waiting on you' })
    expect(list).toHaveTextContent('app-fix asks to use Bash')
    expect(list).toHaveTextContent('rm -rf build')
    expect(list).toHaveTextContent('held for app-lead')
    expect(list).not.toHaveTextContent('needs you in its terminal')
    expect(within(list).getByText('1')).toBeInTheDocument()
  })

  it('leaves out and does not count a prompt held for the lead, which answers it itself', () => {
    const { host, wrap } = fixture()
    host.store.setState({ permissions: [create(PendingPermissionSchema, { id: 'p2', runId: 'r1', agentId: 'w1', agentName: 'app-fix', parentId: 'lead', tool: 'Bash', summary: 'ls' })] })
    render(wrap(<WaitingList host={host} />))
    expect(screen.queryByRole('region', { name: 'Waiting on you' })).toBeNull()
  })

  it('lists a question or a plan as something to answer in the agent\'s chat, with no Allow to press', async () => {
    const { host, wrap } = fixture()
    host.store.setState({
      permissions: [
        create(PendingPermissionSchema, { id: 'p7', runId: 'r1', agentId: 'lead', agentName: 'app-lead', forUser: true, kind: PermissionKind.QUESTION, tool: 'AskUserQuestion' }),
        create(PendingPermissionSchema, { id: 'p8', runId: 'r1', agentId: 'w1', agentName: 'app-fix', forUser: true, kind: PermissionKind.PLAN, tool: 'ExitPlanMode' }),
      ],
    })
    render(wrap(<WaitingList host={host} />))
    const list = screen.getByRole('region', { name: 'Waiting on you' })
    expect(list).toHaveTextContent('app-lead asks you a question')
    expect(list).toHaveTextContent('app-fix has a plan for you')
    expect(list).toHaveTextContent('answer it in its chat')
    expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull()
  })

  it('allows it, and drops the row', async () => {
    const { host, client, wrap } = fixture()
    held(host)
    render(wrap(<WaitingList host={host} />))
    await userEvent.click(screen.getByRole('button', { name: 'Allow' }))
    expect(lastReq<{ id: string; decision: string; meta: { mutationId: string } }>(client.decidePermission)).toMatchObject({ id: 'p1', decision: 'allow' })
    expect(host.store.getState().permissions).toEqual([])
  })

  it('denies only with a reason, which the agent reads', async () => {
    const { host, client, wrap } = fixture()
    held(host)
    render(wrap(<WaitingList host={host} />))
    await userEvent.click(screen.getByRole('button', { name: 'Deny…' }))
    const deny = screen.getByRole('button', { name: 'Deny' })
    expect(deny).toBeDisabled()
    await userEvent.type(screen.getByLabelText('Why app-fix may not'), 'use make clean instead')
    await userEvent.click(deny)
    expect(lastReq(client.decidePermission)).toMatchObject({ id: 'p1', decision: 'deny', why: 'use make clean instead' })
  })

  it('says a prompt someone answered first is already answered, and takes the buttons away until the host lists again', async () => {
    const { host, client, wrap } = fixture()
    held(host)
    client.decidePermission.mockRejectedValue(new ConnectError('no pending permission', Code.NotFound))
    render(wrap(<WaitingList host={host} />))
    await userEvent.click(screen.getByRole('button', { name: 'Allow' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Already answered')
    expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull()
  })
})

describe('Watch all answers a plan or question in the tile', () => {
  it('approves a plan, and sends an answer to a question, to the agent that asked', async () => {
    const { host, client, wrap, model } = fixture()
    const plan = create(MessageSchema, { id: 'm1', runId: 'r1', type: MessageType.PLAN, body: 'Add a retry', from: { id: 'w1', name: 'app-fix' } as never, toId: 'lead' })
    host.store.setState({ waiting: [create(WaitingSchema, { kind: WaitingKind.PLAN, runId: 'r1', agentId: 'w1', message: plan })] })
    model.store.setState({ watchOpen: true })
    render(wrap(<WatchAll />))
    const tile = screen.getByRole('listitem', { name: 'app-fix in the grid' })
    expect(within(tile).getByRole('region', { name: 'Plan from app-fix' })).toHaveTextContent('Add a retry')
    await userEvent.click(within(tile).getByRole('button', { name: 'Approve' }))
    await waitFor(() => expect(client.sendMessage).toHaveBeenCalledTimes(1))
    expect(lastReq(client.sendMessage)).toMatchObject({ to: 'w1', type: MessageType.ANSWER, body: 'approved' })
    // The other tile has nothing to answer.
    expect(within(screen.getByRole('listitem', { name: 'app-lead in the grid' })).queryByRole('region')).toBeNull()
  })
})

describe('the sidebar rows', () => {
  it('opens a row\'s menu on Shift+F10, and folds the open worker\'s lead when told', async () => {
    const { host, model, wrap } = fixture()
    model.selectAgent(host.info.id, 'w1')
    render(wrap(<ProjectSidebar />))
    // The open worker's lead is unfolded, and its chevron folds it all the same.
    expect(screen.getByRole('button', { name: 'app-fix', exact: true })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Fold ship it' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'app-fix', exact: true })).toBeNull())
    screen.getByRole('button', { name: /^ship it, lead/ }).focus()
    await userEvent.keyboard('{Shift>}{F10}{/Shift}')
    expect(await screen.findByRole('menuitem', { name: /Rename/ })).toBeInTheDocument()
  })
})

describe('the sidebar tree', () => {
  /** A host with a super project `shop` of two repos that no run is in, and a plain project that has one. */
  const withGroup = () => {
    const f = fixture()
    const jsonSetting = (key: string, v: unknown) => create(SettingDescriptor, { key, value: fromJson(ValueSchema, v as never), isSet: true })
    f.host.store.setState({
      daemon: { capabilities: ['clis'], clis: ['claude', 'agy'] } as never,
      settings: { 'projects.groups': jsonSetting('projects.groups', { shop: ['/p/web', '/p/api'] }) },
    })
    return f
  }

  it('says nothing for an empty repo and gives it the three buttons', async () => {
    const { wrap, model } = withGroup()
    render(wrap(<ProjectSidebar />))
    expect(screen.queryByText(/No runs here yet/)).toBeNull()
    const web = screen.getByRole('listitem', { name: 'web' })
    // A super project's repo with no run starts folded; opening it gives the buttons.
    expect(within(web).queryByRole('button', { name: /Lead/ })).toBeNull()
    await userEvent.click(within(web).getByRole('button', { name: 'web' }))
    const open = vi.spyOn(model, 'openDraft')
    await userEvent.click(within(web).getByRole('button', { name: /Lead/ }))
    expect(open).toHaveBeenCalledWith('h1', { role: 'lead', repo: '/p/web' })
  })

  it("gives a super project's row its own Agent, Lead and Terminal, starting on the group", async () => {
    const { wrap, model } = withGroup()
    const shell = vi.spyOn(model, 'newShell').mockResolvedValue()
    const open = vi.spyOn(model, 'openDraft')
    render(wrap(<ProjectSidebar />))
    const group = screen.getByRole('listitem', { name: 'Super project shop' })
    await userEvent.click(within(group).getAllByRole('button', { name: /Agent/ })[0]!)
    expect(open).toHaveBeenLastCalledWith('h1', { role: 'agent', kind: 'claude', group: 'shop' })
    await userEvent.click(within(group).getAllByRole('button', { name: /Lead/ })[0]!)
    expect(open).toHaveBeenLastCalledWith('h1', { role: 'lead', group: 'shop' })
    await userEvent.click(within(group).getAllByRole('button', { name: /Terminal/ })[0]!)
    expect(shell).toHaveBeenCalledWith('h1', '', 'shop')
  })

  it("hangs a super project's own runs straight off its header, with no row for its scratch folder, and its repos after them", () => {
    const { wrap, host } = withGroup()
    host.store.setState({
      runs: { ...host.store.getState().runs, g1: create(RunSchema, { id: 'g1', title: 'plan the fleet', status: RunStatus.OPEN }) },
      agents: { ...host.store.getState().agents, g: agent('g', { role: AgentRole.ROOT, name: 'shop-lead', runId: 'g1', repo: '/state/groups/shop' }) },
    })
    render(wrap(<ProjectSidebar />))
    const group = screen.getByRole('listitem', { name: 'Super project shop' })
    expect(within(group).getByText('plan the fleet')).toBeInTheDocument()
    // The runs hang off the group: the scratch folder is no project row, and the "start" buttons give way to them.
    expect(within(group).queryByRole('listitem', { name: 'shop' })).toBeNull()
    expect(within(group).queryByRole('button', { name: /Terminal/ })).toBeNull()
    const rows = within(group).getAllByRole('listitem').map((li) => li.getAttribute('aria-label') ?? li.textContent)
    expect(rows.findIndex((r) => r?.includes('plan the fleet'))).toBeLessThan(rows.indexOf('web'))
  })

  it("opens a super project's repo by itself when a run starts in it", async () => {
    const { wrap, host } = withGroup()
    render(wrap(<ProjectSidebar />))
    const web = screen.getByRole('listitem', { name: 'web' })
    expect(within(web).getByRole('button', { name: 'web' })).toHaveAttribute('aria-expanded', 'false')
    act(() => host.store.setState({
      runs: { ...host.store.getState().runs, w1: create(RunSchema, { id: 'w1', title: 'fix the web', status: RunStatus.OPEN }) },
      agents: { ...host.store.getState().agents, wl: agent('wl', { role: AgentRole.ROOT, name: 'web-lead', runId: 'w1', repo: '/p/web' }) },
    }))
    expect(await within(screen.getByRole('listitem', { name: 'web' })).findByText('fix the web')).toBeInTheDocument()
  })

  it('finds a project taken off the sidebar while filtering, in its place', async () => {
    const { wrap, model } = withGroup()
    model.store.setState({ hidden: { h1: ['/p/app'] } })
    render(wrap(<ProjectSidebar />))
    expect(screen.queryByRole('listitem', { name: 'app' })).toBeNull()
    await userEvent.type(screen.getByRole('searchbox', { name: 'Filter projects' }), 'app')
    expect(screen.getByRole('listitem', { name: 'app' })).toBeInTheDocument()
  })

  it('filters the projects and the repos of a super project as one types, and Esc clears it', async () => {
    const { wrap } = withGroup()
    render(wrap(<ProjectSidebar />))
    const box = screen.getByRole('searchbox', { name: 'Filter projects' })
    await userEvent.type(box, 'api')
    expect(screen.getByRole('listitem', { name: 'api' })).toBeInTheDocument()
    expect(screen.queryByRole('listitem', { name: 'web' })).toBeNull()
    expect(screen.queryByRole('listitem', { name: 'app' })).toBeNull()
    await userEvent.clear(box)
    await userEvent.type(box, 'zzz')
    expect(screen.getByText('Nothing matches.')).toBeInTheDocument()
    await userEvent.keyboard('{Escape}')
    expect(box).toHaveValue('')
    expect(screen.getByRole('listitem', { name: 'web' })).toBeInTheDocument()
  })
})

describe('renaming a run', () => {
  it('edits the title in place on F2, of the focused row\'s run and not the open agent\'s: Enter saves it through the registry', async () => {
    const { host, model, client, wrap } = fixture()
    const s = host.store.getState()
    host.store.setState({
      runs: { ...s.runs, r2: create(RunSchema, { id: 'r2', title: 'other run', status: RunStatus.OPEN }) },
      agents: { ...s.agents, l2: agent('l2', { runId: 'r2', role: AgentRole.ROOT, name: 'app-other' }) },
    })
    model.selectAgent(host.info.id, 'l2')
    function Keys() {
      useShortcuts()
      return null
    }
    render(wrap(<><Keys /><ProjectSidebar /></>))
    screen.getByRole('button', { name: /^ship it, lead/ }).focus()
    await userEvent.keyboard('{F2}')
    const box = screen.getByLabelText('Run title')
    expect(box).toHaveValue('ship it')
    await userEvent.clear(box)
    await userEvent.type(box, 'the checkout{Enter}')
    expect(lastReq(client.renameRun)).toMatchObject({ runId: 'r1', title: 'the checkout' })
    await waitFor(() => expect(screen.queryByLabelText('Run title')).toBeNull())
  })

  it('keeps the form open with the host\'s reason when the rename fails', async () => {
    const { host, client, wrap } = fixture()
    client.renameRun.mockRejectedValue(new ConnectError('give the run a title', Code.InvalidArgument))
    render(wrap(<ProjectSidebar />))
    await userEvent.click(screen.getByRole('button', { name: 'Menu of ship it' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /Rename/ }))
    await userEvent.type(screen.getByLabelText('Run title'), ' now{Enter}')
    expect(await screen.findByRole('alert')).toHaveTextContent('give the run a title')
  })
})

describe('why no pull request is read', () => {
  it('says the GitHub CLI is missing or not logged in, and nothing when it works', () => {
    const { host, wrap } = fixture()
    host.store.setState({ githubProblem: 'no_gh' })
    render(wrap(<ProjectSidebar />))
    expect(screen.getByRole('note')).toHaveTextContent("isn't installed on the host")
    act(() => host.store.setState({ githubProblem: 'not_logged_in' }))
    expect(screen.getByRole('note')).toHaveTextContent('gh auth login')
    act(() => host.store.setState({ githubProblem: '' }))
    expect(screen.queryByRole('note')).toBeNull()
  })
})

describe('a new run with autonomy of its own', () => {
  it('starts with the level and the ask-before lines chosen, and with none when left on the host\'s settings', async () => {
    const { host, client, wrap } = fixture()
    host.store.setState({ settings: { 'autonomy.ask_before': list('autonomy.ask_before', ['migrations']) } })
    render(wrap(<NewRunDialog host={host} />))
    await userEvent.click(screen.getByRole('button', { name: /New run/ }))
    expect(screen.getByText(/Always asked, from the host's settings: migrations/)).toBeInTheDocument()
    await userEvent.type(screen.getByLabelText('Title'), 'careful')
    await userEvent.click(screen.getByRole('button', { name: 'Start run' }))
    await waitFor(() => expect(client.startRun).toHaveBeenCalledTimes(1))
    expect((lastReq(client.startRun) as { autonomy?: unknown }).autonomy).toBeUndefined()

    await userEvent.click(screen.getByRole('button', { name: /New run/ }))
    await userEvent.type(screen.getByLabelText('Title'), 'careful')
    await userEvent.selectOptions(screen.getByLabelText('What the lead may do on its own'), 'plans')
    await userEvent.type(screen.getByLabelText('Ask me before (one per line)'), 'deploys{Enter}{Enter}migrations')
    await userEvent.click(screen.getByRole('button', { name: 'Start run' }))
    await waitFor(() => expect(client.startRun).toHaveBeenCalledTimes(2))
    expect(lastReq(client.startRun)).toMatchObject({ autonomy: { userApprovesPlans: true, userMerges: true, askBefore: ['deploys', 'migrations'], keepRepoLists: false } })
  })
})

describe('the side panel', () => {
  it('lists the models the agent ran on, once it ran on more than one', async () => {
    const { host, client, wrap } = fixture()
    client.getAgent.mockResolvedValue(create(GetAgentResponseSchema, { modelHistory: [create(ModelSwapSchema, { model: 'opus', effort: 'high', why: 'spawned' }), create(ModelSwapSchema, { model: 'sonnet', effort: 'medium', why: 'plan approved' })] }))
    render(wrap(<SidePanel host={host} agentId="w1" />))
    // Folded to its count until opened.
    await userEvent.click(await screen.findByRole('button', { name: /Model history/ }))
    const history = await screen.findByRole('list', { name: 'Model history' })
    expect(within(history).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['opus · highspawned', 'sonnet · mediumplan approved'])
    expect(lastReq(client.getAgent)).toMatchObject({ agent: 'w1' })
  })

  it('shows no history for a single model', async () => {
    const { host, client, wrap } = fixture()
    client.getAgent.mockResolvedValue(create(GetAgentResponseSchema, { modelHistory: [create(ModelSwapSchema, { model: 'opus', why: 'spawned' })] }))
    render(wrap(<SidePanel host={host} agentId="w1" />))
    await waitFor(() => expect(client.getAgent).toHaveBeenCalled())
    expect(screen.queryByRole('list', { name: 'Model history' })).toBeNull()
  })
})

describe('OpenView', () => {
  it('shows an agent\'s chat or terminal, a run\'s lead, or the settings, and nothing for what the host lacks', () => {
    const { model } = fixture()
    const view = (v: string, target: string) => showView(model, 'h1', create(ViewRequestSchema, { view: v, target }))
    view('agent', 'w1')
    expect(model.store.getState()).toMatchObject({ agentId: 'w1', tab: 'chat' })
    view('terminal', 'lead')
    expect(model.store.getState()).toMatchObject({ agentId: 'lead', tab: 'terminal' })
    view('run', 'r1')
    expect(model.store.getState().agentId).toBe('lead')
    view('settings', 'tiers.')
    expect(model.store.getState()).toMatchObject({ settingsOpen: true, settingsQuery: 'tiers.' })
    const before = model.store.getState()
    view('agent', 'nobody')
    view('run', 'nope')
    expect(model.store.getState()).toBe(before)
  })
})

describe('OpenView: messages, a plan and a pull request', () => {
  it("opens an agent's chat for its messages, marks a plan's card, and selects the owner of a pull request with the side panel", () => {
    const { model } = fixture()
    const view = (v: string, target: string, more: { messageId?: string; agentId?: string } = {}) => showView(model, 'h1', create(ViewRequestSchema, { view: v, target, ...more }))
    view('messages', 'w1')
    expect(model.store.getState()).toMatchObject({ agentId: 'w1', tab: 'chat' })
    expect(model.store.getState().focusMessage).toBeUndefined()
    view('plan', 'w1', { messageId: 'm9' })
    expect(model.store.getState()).toMatchObject({ agentId: 'w1', tab: 'chat', focusMessage: { hostId: 'h1', id: 'm9' } })
    model.clearFocusMessage()
    model.setPanel(false)
    view('pr', 'https://github.com/acme/repo/pull/7', { agentId: 'lead' })
    expect(model.store.getState()).toMatchObject({ agentId: 'lead', panelOpen: true })
    const before = model.store.getState()
    view('plan', 'nobody', { messageId: 'm1' })
    view('pr', 'https://github.com/acme/repo/pull/8', { agentId: 'nobody' })
    expect(model.store.getState()).toBe(before)
  })

  it('forgets a plan whose card never showed, so a later load does not jump to it', () => {
    vi.useFakeTimers()
    try {
      const { model } = fixture()
      showView(model, 'h1', create(ViewRequestSchema, { view: 'plan', target: 'w1', messageId: 'm9' }))
      expect(model.store.getState().focusMessage).toMatchObject({ id: 'm9' })
      vi.advanceTimersByTime(10_100)
      expect(model.store.getState().focusMessage).toBeUndefined()
    } finally {
      vi.useRealTimers()
    }
  })

  it("leaves the card's own 3 s mark alone once the card claims the focus, however late the messages loaded", () => {
    vi.useFakeTimers()
    try {
      const { model } = fixture()
      showView(model, 'h1', create(ViewRequestSchema, { view: 'plan', target: 'w1', messageId: 'm9' }))
      vi.advanceTimersByTime(9_000)
      model.claimFocusMessage()
      vi.advanceTimersByTime(2_000)
      expect(model.store.getState().focusMessage).toMatchObject({ id: 'm9' })
      model.clearFocusMessage()
      expect(model.store.getState().focusMessage).toBeUndefined()
    } finally {
      vi.useRealTimers()
    }
  })

  it('names them in the toast', async () => {
    const { model, wrap } = fixture()
    render(wrap(<ViewToasts />))
    offerView(model, 'h1', create(ViewRequestSchema, { view: 'plan', target: 'w1', from: 'lead' }), false)
    expect(await screen.findByRole('status')).toHaveTextContent("lead wants to show you app-fix's plan.")
    offerView(model, 'h1', create(ViewRequestSchema, { view: 'pr', target: 'https://github.com/acme/repo/pull/7', from: 'lead' }), false)
    expect(await screen.findByText(/pull request #7/)).toBeInTheDocument()
  })
})

describe('an agent asking to show a view', () => {
  const req = (view: string, target: string, from = 'agent-mesh-lead') => create(ViewRequestSchema, { view, target, from })

  it('is a toast naming who asks and what, which the user opens or dismisses; nothing switches by itself', async () => {
    const { model, wrap } = fixture()
    render(wrap(<ViewToasts />))
    offerView(model, 'h1', req('agent', 'w1'), false)
    expect(model.store.getState().agentId).toBeUndefined()
    const toast = await screen.findByRole('status')
    expect(toast).toHaveTextContent("agent-mesh-lead wants to show you app-fix's chat.")
    await userEvent.click(within(toast).getByRole('button', { name: 'Open' }))
    expect(model.store.getState()).toMatchObject({ agentId: 'w1', tab: 'chat', viewRequests: [] })
    offerView(model, 'h1', req('settings', ''), false)
    await userEvent.click(await screen.findByRole('button', { name: 'Dismiss' }))
    expect(model.store.getState().viewRequests).toEqual([])
    expect(model.store.getState().settingsOpen).toBe(false)
  })

  it('switches at once only when the user allowed it, and never while they type', () => {
    const { model } = fixture()
    offerView(model, 'h1', req('agent', 'w1'), true)
    expect(model.store.getState()).toMatchObject({ agentId: 'w1', viewRequests: [] })
    const box = document.createElement('input')
    document.body.append(box)
    box.focus()
    offerView(model, 'h1', req('agent', 'lead'), true)
    expect(model.store.getState().agentId).toBe('w1')
    expect(model.store.getState().viewRequests).toHaveLength(1)
    box.remove()
  })

  it('keeps at most three toasts, and one for the same thing asked twice', () => {
    const { model } = fixture()
    for (const t of ['a', 'b', 'c', 'd']) offerView(model, 'h1', req('agent', t), false)
    offerView(model, 'h1', req('agent', 'd'), false)
    expect(model.store.getState().viewRequests.map((r) => r.request.target)).toEqual(['b', 'c', 'd'])
  })

  it('drops a removed host\'s toasts, and keeps another host\'s', async () => {
    const { model, host } = fixture()
    const other = { ...host, info: { ...host.info, id: 'h2' } } as HostRuntime
    ;(host as unknown as { stop: () => void }).stop = () => {}
    model.store.setState({ hosts: [host, other] })
    offerView(model, 'h1', req('agent', 'a'), false)
    offerView(model, 'h2', req('agent', 'b'), false)
    await model.removeHost('h1')
    expect(model.store.getState().viewRequests.map((r) => r.hostId)).toEqual(['h2'])
  })
})

describe('dragging a tab to an edge of the main pane', () => {
  it('shows the edges only during a drag, and a drop on one opens the tab as a split', async () => {
    const { host, wrap, model } = fixture()
    model.selectAgent('h1', 'lead')
    model.selectAgent('h1', 'w1')
    model.selectAgent('h1', 'lead')
    render(wrap(<><TabBar /><div className="relative"><DropEdges /></div></>))
    expect(document.querySelector('[data-edge]')).toBeNull()
    const tab = screen.getByRole('tab', { name: /app-fix/ })
    const draggable = tab.parentElement!
    expect(draggable).toHaveAttribute('draggable', 'true')
    const { fireEvent } = await import('@testing-library/react')
    fireEvent.dragStart(draggable, { dataTransfer: { setData: vi.fn(), effectAllowed: '' } })
    expect(model.store.getState().dragTab).toEqual({ hostId: 'h1', agentId: 'w1' })
    const bottom = document.querySelector('[data-edge="bottom"]')!
    fireEvent.dragOver(bottom, { dataTransfer: { dropEffect: '' } })
    fireEvent.drop(bottom, { dataTransfer: {} })
    expect(model.store.getState()).toMatchObject({ splitDir: 'column', dragTab: undefined, agentId: 'lead' })
    expect(model.store.getState().side.map((p) => p.agentId)).toEqual(['w1'])
    void host
  })

  it('takes the main pane when dropped on the left, and clears the edges when the drag ends without a drop', async () => {
    const { wrap, model } = fixture()
    model.selectAgent('h1', 'lead')
    model.selectAgent('h1', 'w1')
    model.selectAgent('h1', 'lead')
    render(wrap(<><TabBar /><div className="relative"><DropEdges /></div></>))
    const { fireEvent } = await import('@testing-library/react')
    const draggable = screen.getByRole('tab', { name: /app-fix/ }).parentElement!
    fireEvent.dragStart(draggable, { dataTransfer: { setData: vi.fn(), effectAllowed: '' } })
    fireEvent.drop(document.querySelector('[data-edge="left"]')!, { dataTransfer: {} })
    expect(model.store.getState()).toMatchObject({ splitDir: 'row', agentId: 'w1' })
    expect(model.store.getState().side.map((p) => p.agentId)).toEqual(['lead'])
    fireEvent.dragStart(draggable, { dataTransfer: { setData: vi.fn(), effectAllowed: '' } })
    fireEvent.dragEnd(draggable)
    expect(model.store.getState().dragTab).toBeUndefined()
  })
})
