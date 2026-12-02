import { create } from '@bufbuild/protobuf'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { DesktopApi } from '../../shared/api'
import { AppContext } from '@/context'
import { createHostStore } from '@/store'
import { createAppModel, type HostRuntime } from '@/model'
import { ActorClass, ActorSchema } from '@/gen/agentmesh/v1/actor_pb'
import { AgentSchema, AgentRole, AgentStage, AgentState, RunDecisionSchema, RunSchema, RunStatus } from '@/gen/agentmesh/v1/types_pb'
import { BacklogItemSchema, GetRunOverviewResponseSchema, ListBacklogResponseSchema, OverviewAgentSchema, RunOverviewSchema, SetModeResponseSchema, WaitingSchema, SetReserveResponseSchema } from '@/gen/agentmesh/v1/mesh_pb'
import { GetCostResponseSchema, PlanCostSchema, RoleCostSchema } from '@/gen/agentmesh/v1/report_pb'
import { RunPanel } from './run-panel'

function fixture(opts: { setup?: boolean; mode?: string } = {}) {
  const store = createHostStore()
  store.setState({
    synced: true,
    runs: { r1: create(RunSchema, { id: 'r1', title: 'ship it', status: RunStatus.OPEN, setup: opts.setup, mode: opts.mode ?? '' }) },
    agents: { lead: create(AgentSchema, { id: 'lead', runId: 'r1', role: AgentRole.ROOT, name: 'app-lead', repo: '/w/app', state: AgentState.WORKING }) },
  })
  const modes = { run: opts.mode ?? '', project: '' }
  const held = { items: [] as ReturnType<typeof create<typeof BacklogItemSchema>>[], over: false }
  const client = {
    getRunOverview: vi.fn(async () => create(GetRunOverviewResponseSchema, { overview: create(RunOverviewSchema, { runId: 'r1', seq: 1n, headline: 'Fixing the parser', working: [create(OverviewAgentSchema, { agentId: 'w1', name: 'app-fix', role: AgentRole.WORKER, stage: AgentStage.BUILDING, now: 'Running the tests' })] }) })),
    getCost: vi.fn(async () => create(GetCostResponseSchema, { plans: [create(PlanCostSchema, { plan: 'claude', label: 'Claude', tokens: 1000n, percent: 4, percentBasis: 'estimated', percentNote: 'Estimated from the window.', tokensBasis: 'measured', tokensNote: 'Exact counts.', roles: [create(RoleCostSchema, { role: 'root', tokens: 600n }), create(RoleCostSchema, { role: 'worker', tokens: 400n })] }), create(PlanCostSchema, { plan: 'opencode-go', label: 'OpenCode Go', tokens: 5000n, percentNote: 'Not known yet.', tokensBasis: 'measured', roles: [create(RoleCostSchema, { role: 'worker', tokens: 5000n })] })] })),
    listBacklog: vi.fn(async () => create(ListBacklogResponseSchema, { items: held.items })),
    removeBacklogItem: vi.fn(async (req: { id: string }) => {
      held.items = held.items.filter((i) => i.id !== req.id)
      return {}
    }),
    requestBacklogStart: vi.fn(async (req: { id: string }) => {
      held.items = held.items.map((i) => (i.id === req.id ? { ...i, requestedAt: { seconds: BigInt(Math.floor(Date.now() / 1000)), nanos: 0 } } as typeof i : i))
      return {}
    }),
    setReserve: vi.fn(async (req: { mode: string }) => {
      if (req.mode) held.over = req.mode === 'off'
      return create(SetReserveResponseSchema, { overReserve: held.over, summary: held.over ? 'reserve off: new tasks allowed past the plan reserves' : 'reserve on: new tasks stop at claude 80%/90%' })
    }),
    setMode: vi.fn(async (req: { mode: string; runId: string; repo: string }) => {
      if (req.mode) {
        if (req.repo) modes.project = req.mode === 'inherit' ? '' : req.mode
        else modes.run = req.mode === 'inherit' ? '' : req.mode
      }
      return create(SetModeResponseSchema, { mode: modes.run || modes.project || 'balanced', source: modes.run ? 'run' : modes.project ? `project ${'/w/app'}` : 'host', projectMode: modes.project })
    }),
  }
  const host = { info: { id: 'h1', name: 'home', kind: 'state-dir', target: '/s' }, store, client, connection: { retryNow: vi.fn(), stop: vi.fn() }, loadMessages: vi.fn() } as unknown as HostRuntime
  const api = { hosts: { list: async () => [], add: vi.fn(), remove: vi.fn(), fixed: false }, request: vi.fn(), shell: { notify: vi.fn(), setWaiting: vi.fn(), configure: vi.fn(), onNotificationClick: vi.fn(() => () => {}) } } as unknown as DesktopApi
  const model = createAppModel(api)
  model.store.setState({ loaded: true, hosts: [host], hostId: 'h1' })
  const wrap = (ui: React.ReactNode) => <AppContext.Provider value={model}>{ui}</AppContext.Provider>
  return { host, client, model, wrap, held }
}

describe('RunPanel', () => {
  it('shows the run\'s progress and each worker\'s road to merged, and a worker opens its chat', async () => {
    const { host, wrap, model } = fixture()
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    expect(screen.getByRole('status', { name: 'Reading the run' })).toBeInTheDocument()
    expect(await screen.findByTestId('run-headline')).toHaveTextContent('Fixing the parser')
    expect(screen.getByTestId('run-progress')).toHaveTextContent('0 of 1 merged')
    const rows = screen.getByRole('list', { name: 'Workers of the run' })
    expect(within(rows).getByRole('list', { name: /now at Build/ })).toBeInTheDocument()
    expect(rows).toHaveTextContent('Running the tests')
    await userEvent.click(within(rows).getByRole('button', { name: /Fix/ }))
    expect(model.store.getState()).toMatchObject({ hostId: 'h1', agentId: 'w1' })
  })

  it('says how stale the lead\'s headline is, and what waits on the user opens its agent', async () => {
    const { host, client, wrap, model } = fixture()
    client.getRunOverview.mockResolvedValue(create(GetRunOverviewResponseSchema, { overview: create(RunOverviewSchema, { runId: 'r1', seq: 2n, headline: 'Parser fixed', eventsSinceHeadline: 3, needsYou: [create(WaitingSchema, { forUser: true, agentId: 'w1', detail: 'approve the schema plan' })] }) }))
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    expect(await screen.findByTestId('run-headline')).toHaveTextContent('Parser fixed (3 events since)')
    await userEvent.click(within(screen.getByRole('region', { name: 'Needs you' })).getByRole('button', { name: /approve the schema plan/ }))
    expect(model.store.getState()).toMatchObject({ hostId: 'h1', agentId: 'w1' })
  })

  it('does not say nothing runs while a worker with no pull request works', async () => {
    const { host, client, wrap } = fixture()
    client.getRunOverview.mockResolvedValue(create(GetRunOverviewResponseSchema, { overview: create(RunOverviewSchema, { runId: 'r1', seq: 3n, working: [create(OverviewAgentSchema, { agentId: 'w2', name: 'app-research', role: AgentRole.WORKER, state: AgentState.WORKING, now: 'Reading the docs' })] }) }))
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    expect(await screen.findByTestId('run-progress')).toHaveTextContent('No changes yet')
    expect(screen.queryByText('Nothing is running.')).not.toBeInTheDocument()
  })

  it('switches the run\'s mode with one SetMode call and shows where the mode comes from', async () => {
    const { host, client, wrap } = fixture()
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    const group = await screen.findByRole('group', { name: 'Mode of this run' })
    expect(screen.getByText('This run: the lead and its workers')).toBeInTheDocument()
    expect(screen.getByText(/from the host default$/)).toBeInTheDocument()
    expect(screen.getByText("app project's default")).toBeInTheDocument()
    expect(screen.getByText('All its runs without their own mode')).toBeInTheDocument()
    await userEvent.click(within(group).getByRole('button', { name: 'Quality' }))
    expect(client.setMode).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r1', mode: 'quality' }))
    expect(await screen.findByText('Set for this run')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Follow the project' }))
    expect(client.setMode).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r1', mode: 'inherit' }))
    await waitFor(() => expect(screen.getByText(/from the host default$/)).toBeInTheDocument())
  })

  it("sets the project's mode for new runs from its select, and reads again when the host says it changed", async () => {
    const { host, client, wrap } = fixture()
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    const select = await screen.findByRole('combobox', { name: 'Default mode of the app project' })
    expect(select).toHaveValue('inherit')
    await userEvent.selectOptions(select, 'budget')
    expect(client.setMode).toHaveBeenCalledWith(expect.objectContaining({ repo: '/w/app', mode: 'budget' }))
    await waitFor(() => expect(select).toHaveValue('budget'))
    const reads = client.setMode.mock.calls.length
    act(() => host.store.setState({ modeEpoch: 1 }))
    await waitFor(() => expect(client.setMode.mock.calls.length).toBeGreaterThan(reads))
  })

  it('has no mode section for the setup run', async () => {
    const { host, wrap } = fixture({ setup: true })
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    await screen.findByTestId('run-headline')
    expect(screen.queryByRole('region', { name: 'Mode' })).toBeNull()
  })

  it('shows each subscription with its share (an estimate with ≈) or its tokens, and where it went', async () => {
    const { host, wrap } = fixture()
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    expect(await screen.findByTestId('plan-claude')).toHaveTextContent('≈ 4%')
    expect(screen.getByTestId('plan-tokens-claude')).toHaveTextContent('1k tokens')
    expect(screen.getByTestId('plan-tokens-opencode-go')).toHaveTextContent('5k tokens')
    expect(screen.getByTestId('plan-opencode-go')).toHaveTextContent('n/a') // no share yet: the tokens stay, the share says so
    expect(screen.getByRole('img', { name: 'Where it went: Lead 60%, Workers 40%' })).toBeInTheDocument()
  })

  it('shows a note on hover when a figure has one, and no empty box when it has none (an older daemon)', async () => {
    const { host, wrap } = fixture()
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    await userEvent.hover(await screen.findByTestId('plan-tokens-opencode-go')) // sent with no tokens note
    await new Promise((r) => setTimeout(r, 1200))
    expect(document.querySelector('.bg-popover')).toBeNull()
    await userEvent.hover(screen.getByTestId('plan-tokens-claude'))
    expect(await screen.findByText('Exact counts.')).toBeInTheDocument()
  })

  it('says so when the usage can\'t be read, in place of the skeleton', async () => {
    const { host, client, wrap } = fixture()
    client.getCost.mockRejectedValue(new Error('no cost data'))
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    expect(await screen.findByText(/Couldn't read the usage: no cost data/)).toBeInTheDocument()
  })

  it('lists the held work, asks the lead to start a piece now, and removes one after a confirmation', async () => {
    const { host, client, wrap, held } = fixture()
    held.items.push(create(BacklogItemSchema, { id: 'b1', runId: 'r1', repo: '/w/app', area: 'api', body: 'Split the parser', why: 'after the release', from: create(ActorSchema, { name: 'app-lead' }) }))
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    const row = await screen.findByTestId('backlog-b1')
    expect(row).toHaveTextContent('Split the parser')
    expect(row).toHaveTextContent('app · api')
    await userEvent.click(within(row).getByRole('button', { name: 'Start now' }))
    expect(client.requestBacklogStart).toHaveBeenCalledWith(expect.objectContaining({ id: 'b1' }))
    expect(await within(await screen.findByTestId('backlog-b1')).findByText(/Asked to start/)).toBeInTheDocument()
    expect(within(screen.getByTestId('backlog-b1')).getByRole('button', { name: 'Start now' })).toBeDisabled()
    await userEvent.click(within(screen.getByTestId('backlog-b1')).getByRole('button', { name: /^Remove/ }))
    expect(client.removeBacklogItem).not.toHaveBeenCalled()
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(screen.queryByTestId('backlog-b1')).toBeNull())
    expect(client.removeBacklogItem).toHaveBeenCalledWith(expect.objectContaining({ id: 'b1' }))
  })

  it('lists the held work to a read-only device with no buttons', async () => {
    const { host, client, wrap, held } = fixture()
    host.store.setState({ daemon: { actor: { class: ActorClass.READ_ONLY_DEVICE } } as never })
    held.items.push(create(BacklogItemSchema, { id: 'b1', runId: 'r1', repo: '/w/app', body: 'Split the parser' }))
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    expect(await screen.findByTestId('backlog-b1')).toHaveTextContent('Split the parser')
    expect(within(screen.getByTestId('backlog-b1')).queryByRole('button')).toBeNull()
  })

  it('says so when a re-read of an empty backlog fails, in place of an empty section', async () => {
    const { host, client, wrap } = fixture()
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    await waitFor(() => expect(client.listBacklog).toHaveBeenCalled())
    expect(screen.queryByRole('region', { name: 'Held work' })).toBeNull()
    client.listBacklog.mockRejectedValueOnce(new Error('[unavailable] host busy'))
    act(() => host.store.setState({ runEpoch: { r1: 1 } }))
    expect(await screen.findByText(/Couldn't read the held work: host busy/)).toBeInTheDocument()
  })

  it('shows no held-work section while nothing is held', async () => {
    const { host, wrap } = fixture()
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    await screen.findByTestId('run-headline')
    expect(screen.queryByRole('region', { name: 'Held work' })).toBeNull()
  })

  it('has no quota reserve block: it is on Usage and cost', async () => {
    const { host, client, wrap } = fixture()
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    await screen.findByTestId('run-headline')
    expect(screen.queryByText('Quota reserve')).toBeNull()
    expect(client.setReserve).not.toHaveBeenCalled()
  })

  it("lists the lead's decisions in a folded, read-only section", async () => {
    const { host, client, wrap } = fixture()
    const ov = (await client.getRunOverview()).overview!
    client.getRunOverview.mockResolvedValue(create(GetRunOverviewResponseSchema, { overview: create(RunOverviewSchema, { ...ov, decisions: [create(RunDecisionSchema, { id: 1n, text: 'Keep the old parser', by: create(ActorSchema, { name: 'app-lead' }) })] }) }))
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    const fold = await screen.findByRole('region', { name: 'Decisions' })
    await userEvent.click(within(fold).getByRole('button', { name: /Decisions/ }))
    expect(within(fold).getByText('Keep the old parser')).toBeInTheDocument()
    expect(within(fold).queryByRole('button', { name: /remove|edit|add/i })).toBeNull()
  })
})
