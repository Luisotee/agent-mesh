import { create } from '@bufbuild/protobuf'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { DesktopApi } from '../../shared/api'
import { AppContext } from '@/context'
import { createHostStore } from '@/store'
import { createAppModel, type HostRuntime } from '@/model'
import { AgentSchema, AgentRole, AgentState, RunSchema, RunStatus } from '@/gen/agentmesh/v1/types_pb'
import { GetRunOverviewResponseSchema, OverviewAgentSchema, RunOverviewSchema, SetModeResponseSchema } from '@/gen/agentmesh/v1/mesh_pb'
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
  const client = {
    getRunOverview: vi.fn(async () => create(GetRunOverviewResponseSchema, { overview: create(RunOverviewSchema, { runId: 'r1', seq: 1n, headline: 'Fixing the parser', working: [create(OverviewAgentSchema, { agentId: 'w1', name: 'app-fix', now: 'Running the tests' })] }) })),
    getCost: vi.fn(async () => create(GetCostResponseSchema, { plans: [create(PlanCostSchema, { plan: 'claude', label: 'Claude', tokens: 1000n, percent: 4, percentBasis: 'estimated', roles: [create(RoleCostSchema, { role: 'root', tokens: 600n }), create(RoleCostSchema, { role: 'worker', tokens: 400n })] }), create(PlanCostSchema, { plan: 'opencode-go', label: 'OpenCode Go', tokens: 5000n, roles: [create(RoleCostSchema, { role: 'worker', tokens: 5000n })] })] })),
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
  return { host, client, model, wrap }
}

describe('RunPanel', () => {
  it('shows what the run does now, with a working agent that opens its chat', async () => {
    const { host, wrap, model } = fixture()
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    expect(screen.getByRole('status', { name: 'Reading the run' })).toBeInTheDocument()
    expect(await screen.findByTestId('run-headline')).toHaveTextContent('Fixing the parser')
    await userEvent.click(within(screen.getByRole('list', { name: 'Working now' })).getByRole('button', { name: /app-fix/ }))
    expect(model.store.getState()).toMatchObject({ hostId: 'h1', agentId: 'w1' })
  })

  it('switches the run\'s mode with one SetMode call and shows where the mode comes from', async () => {
    const { host, client, wrap } = fixture()
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    const group = await screen.findByRole('group', { name: 'Mode of this run' })
    expect(screen.getByText('From the host default')).toBeInTheDocument()
    await userEvent.click(within(group).getByRole('button', { name: 'Quality' }))
    expect(client.setMode).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r1', mode: 'quality' }))
    expect(await screen.findByText('Set for this run')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Follow the project' }))
    expect(client.setMode).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r1', mode: 'inherit' }))
    await waitFor(() => expect(screen.getByText('From the host default')).toBeInTheDocument())
  })

  it("sets the project's mode for new runs from its select, and reads again when the host says it changed", async () => {
    const { host, client, wrap } = fixture()
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    const select = await screen.findByRole('combobox', { name: 'Mode of new runs of app' })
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
    expect(screen.getByTestId('plan-opencode-go')).toHaveTextContent('5k tokens')
    expect(screen.getByRole('img', { name: 'Where it went: Lead 60%, Workers 40%' })).toBeInTheDocument()
  })

  it('says so when the usage can\'t be read, in place of the skeleton', async () => {
    const { host, client, wrap } = fixture()
    client.getCost.mockRejectedValue(new Error('no cost data'))
    render(wrap(<RunPanel host={host} runId="r1" repo="/w/app" />))
    expect(await screen.findByText(/Couldn't read the usage: no cost data/)).toBeInTheDocument()
  })
})
