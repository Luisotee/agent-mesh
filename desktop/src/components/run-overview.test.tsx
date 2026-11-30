import { create } from '@bufbuild/protobuf'
import { timestampFromMs } from '@bufbuild/protobuf/wkt'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { DesktopApi } from '../../shared/api'
import { AppContext } from '@/context'
import { createAppModel, type HostRuntime } from '@/model'
import { createHostStore } from '@/store'
import { AgentRole, AgentState, AgentSchema, MessageType, RunDecisionSchema, RunSchema, RunStatus } from '@/gen/agentmesh/v1/types_pb'
import { GetRunOverviewResponseSchema, OverviewAgentSchema, OverviewPRSchema, OverviewSinceSchema, RunOverviewSchema, WaitingKind, WaitingSchema } from '@/gen/agentmesh/v1/mesh_pb'
import { PullRequestSchema } from '@/gen/agentmesh/v1/pr_pb'
import { GetCostResponseSchema } from '@/gen/agentmesh/v1/report_pb'
import { RunOverview } from './run-overview'

const agent = (id: string, about: string, role = AgentRole.WORKER) => create(AgentSchema, { id, name: id, runId: 'r1', repo: '/p/app', kind: 'claude', role, state: AgentState.IDLE, about })

function fixture() {
  const setRunHeadline = vi.fn(async () => ({}))
  const setAgentAbout = vi.fn(async () => ({}))
  const client = {
    getRunOverview: vi.fn(async () =>
      create(GetRunOverviewResponseSchema, {
        overview: create(RunOverviewSchema, {
          runId: 'r1',
          title: 'ship it',
          seq: 20n,
          headline: 'Building the desktop tab.\nThen Android.',
          headlineAt: timestampFromMs(Date.now() - 120_000),
          eventsSinceHeadline: 3,
          needsYou: [create(WaitingSchema, { kind: WaitingKind.PLAN, runId: 'r1', agentId: 'w1', forUser: true, message: { $typeName: 'agentmesh.v1.Message', id: 'm1', body: 'Please approve this plan', type: MessageType.PLAN } as never })],
          working: [create(OverviewAgentSchema, { agentId: 'w1', name: 'w1', role: AgentRole.WORKER, state: AgentState.WORKING, about: 'The desktop half', now: 'Working' })],
          donePrs: [create(OverviewPRSchema, { agentName: 'w2', about: 'The daemon half', pullRequest: create(PullRequestSchema, { agentId: 'w2', number: 42, state: 'merged', checks: 'pass' }) })],
          decisions: [create(RunDecisionSchema, { id: 1n, at: timestampFromMs(Date.now() - 60_000), text: 'Cut the Catch me up button' })],
          since: create(OverviewSinceSchema, { merged: 2, failed: 1 }),
        }),
      }),
    ),
    getCost: vi.fn(async () => create(GetCostResponseSchema, { totalTokens: 1_200_000n })),
    setRunHeadline,
    setAgentAbout,
  }
  const store = createHostStore()
  store.setState({
    synced: true,
    runs: { r1: create(RunSchema, { id: 'r1', title: 'ship it', status: RunStatus.OPEN, headline: 'Building the desktop tab.\nThen Android.' }) },
    agents: { lead: agent('lead', 'The run', AgentRole.ROOT), w1: agent('w1', 'The desktop half') },
  })
  const host = { info: { id: 'h1', name: 'home', kind: 'state-dir', target: '/s' }, store, client } as unknown as HostRuntime
  const api = { request: vi.fn(), links: { take: async () => undefined, onOpen: vi.fn(() => () => {}) }, shell: { notify: vi.fn(), setWaiting: vi.fn(), configure: vi.fn(), onNotificationClick: vi.fn(() => () => {}) } } as unknown as DesktopApi
  const model = createAppModel(api)
  model.store.setState({ loaded: true, hosts: [host], hostId: 'h1' })
  return { host, client, setRunHeadline, setAgentAbout, wrap: (ui: React.ReactNode) => <AppContext.Provider value={model}>{ui}</AppContext.Provider> }
}

describe('RunOverview', () => {
  it('shows every section the host derived, and what happened since the device last looked', async () => {
    localStorage.setItem('agentmesh.overviewSeen', JSON.stringify({ 'h1/r1': ['5', Date.now() - 600_000] }))
    const { host, wrap } = fixture()
    render(wrap(<RunOverview host={host} runId="r1" />))
    const region = await screen.findByRole('article', { name: 'Run overview of ship it' })
    const headline = await within(region).findByTestId('overview-headline')
    expect(headline).toHaveTextContent('Building the desktop tab.')
    expect(headline).toHaveTextContent('Then Android.')
    expect(within(region).getByTestId('overview-since')).toHaveTextContent('2 merged, 1 failed')
    expect(within(region).getByRole('region', { name: 'Needs you' })).toHaveTextContent('Please approve this plan')
    expect(within(region).getByRole('region', { name: 'Working now' })).toHaveTextContent('The desktop half')
    expect(within(region).getByRole('region', { name: 'Done' })).toHaveTextContent('#42')
    expect(within(region).getByRole('region', { name: 'Decisions' })).toHaveTextContent('Cut the Catch me up button')
    expect(within(region).getByText('3 events since the headline')).toBeInTheDocument()
  })

  it('writes the headline and an agent about in place', async () => {
    localStorage.clear()
    const { host, wrap, setRunHeadline, setAgentAbout } = fixture()
    render(wrap(<RunOverview host={host} runId="r1" />))
    await screen.findByTestId('overview-headline')
    await userEvent.click(screen.getByRole('button', { name: 'Write the headline' }))
    const field = screen.getByRole('textbox', { name: 'Run headline' })
    await userEvent.clear(field)
    await userEvent.type(field, 'Now on Android')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(setRunHeadline).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r1', text: 'Now on Android' }))

    await userEvent.click(await screen.findByRole('button', { name: 'Edit the about of w1' }))
    const about = screen.getByRole('textbox', { name: 'What the agent is for' })
    await userEvent.clear(about)
    await userEvent.type(about, 'The Android half')
    await userEvent.click(screen.getByRole('button', { name: 'Save the about' }))
    expect(setAgentAbout).toHaveBeenCalledWith(expect.objectContaining({ agent: 'w1', text: 'The Android half' }))
  })
})
