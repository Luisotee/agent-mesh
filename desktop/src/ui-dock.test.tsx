import { useEffect, useState } from 'react'
import { create } from '@bufbuild/protobuf'
import { timestampFromMs } from '@bufbuild/protobuf/wkt'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { DesktopApi } from '../shared/api'
import { App } from './App'
import { AgentPanel, SendMessageDialog } from './components/agent-panel'
import { Markdown } from './components/markdown'
import { MarkdownField } from './components/ui/markdown-field'
import { ConnectionBanner } from './components/connection-banner'
import { addPrompt } from './store'
import { ChatView } from './components/chat-view'
import { SettingsPanel } from './components/settings-panel'
import { CommandPalette } from './components/command-palette'
import { Dock } from './components/dock'
import { Panes } from './components/panes'
import { SidePanel } from './components/side-panel'
import { WatchAll } from './components/watch-all'
import { LiveRow } from './components/live-row'
import { ModelControl } from './components/model-control'
import { ModelPicker } from './components/model-picker'
import { VendorIcon } from './components/vendor-icon'
import { modelVendor } from './vendor'
import { ShortcutField } from './components/shortcut-field'
import { useShortcuts } from './shortcuts'
import { TabBar } from './components/tab-bar'
import { Notices } from './components/notices'
import { ShellCloseDialog } from './components/shell-panel'
import { keyedCommands } from './commands'
import { Code, ConnectError } from '@connectrpc/connect'
import { pruneHost } from './layout'
import { MessageCard } from './components/messages-panel'
import { ProjectSidebar, stepSidebar } from './components/project-sidebar'
import { ProjectSettingsDialog } from './components/project-settings'
import { SidebarFooter } from './components/sidebar-footer'
import { FindBar } from './components/find-bar'
import { WaitingList } from './components/waiting-list'
import type { ConnState } from './connection'
import { AppContext, useApp, useHostState } from './context'
import { messagesOf } from './derive'
import { SettingSchema$ as SettingDescriptor, SettingSchemaSchema, AgentPhase, AgentRole, AgentStage, AgentSchema, AgentState, ReopenSchema, MessageSchema, MessageType, RunSchema, RunStatus, QueuedPromptSchema, UserNoticeSchema, ProfileSchema, type QueuedPrompt } from './gen/agentmesh/v1/types_pb'
import { fromJson } from '@bufbuild/protobuf'
import { ValueSchema } from '@bufbuild/protobuf/wkt'
import { createAppModel, type HostRuntime } from './model'
import { AgentWaitKind, AgentWaitSchema, AgyUsageRowSchema, GetAgentProgressResponseSchema, PlanItemSchema, PendingPermissionSchema, PermissionKind, WaitingKind, WaitingSchema } from './gen/agentmesh/v1/mesh_pb'
import { PromptOptionSchema, PromptQuestionSchema, ReadTranscriptResponseSchema, TranscriptEntrySchema, TranscriptKind } from './gen/agentmesh/v1/chat_pb'
import { ActorClass } from './gen/agentmesh/v1/actor_pb'
import { createHostStore } from './store'
import { AgentPullRequestsSchema, PullRequestSchema } from './gen/agentmesh/v1/pr_pb'
import { AgentCostSchema, GetCostResponseSchema, PlanCostSchema, RoleCostSchema } from './gen/agentmesh/v1/report_pb'
import { GetRunOverviewResponseSchema, ListBacklogResponseSchema, RunOverviewSchema, OverviewAgentSchema, SetModeResponseSchema } from './gen/agentmesh/v1/mesh_pb'
import { CheckModelsResponseSchema, KindModelsSchema, ModelFamilyEntrySchema } from './gen/agentmesh/v1/report_pb'
import { ShellSchema, ListShellsResponseSchema, OpenShellResponseSchema, CloseShellResponseSchema } from './gen/agentmesh/v1/mesh_pb'
import { type ListProjectsResponse, ClaudeUsageSchema, ClaudeUsageWindowSchema, FreeModelLimitSchema, GetUsageResponseSchema, ListProjectsResponseSchema, ProjectPullRequestSchema, ProjectSchema } from './gen/agentmesh/v1/mesh_pb'
import { type AgentInit, noLinks, noLocal, manually, agent, fixture, msg, putMessages, waitOn, Cards, addProject } from './ui-fixture'

// The terminal needs a real canvas and fonts: its mount is what is checked here, not xterm.
vi.mock('./components/terminal-view', () => ({ TerminalView: ({ active }: { active: boolean }) => <div data-testid="terminal-view" hidden={!active} /> }))

const noTiers = vi.hoisted(() => ({ on: false }))
vi.mock('./components/spawn-dialogs', async (importOriginal) => {
  const m = await importOriginal<typeof import('./components/spawn-dialogs')>()
  return { ...m, tiersOf: (settings: Record<string, unknown>, kind: string) => (noTiers.on ? [] : m.tiersOf(settings, kind)) }
})

describe('Dock resting agents', () => {
  it('lists the live agents of the run and keeps the idle ones behind a count, until asked', async () => {
    const { host, wrap, model } = fixture()
    model.selectAgent('h1', 'lead')
    host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.IDLE }, w2: agent('w2', { name: 'app-docs', role: AgentRole.WORKER, parentId: 'lead', state: AgentState.WORKING }) } }))
    render(wrap(<Dock />))
    const dock = screen.getByRole('region', { name: 'Live dock' })
    expect(within(dock).getAllByRole('listitem').map((l) => l.getAttribute('aria-label')).sort()).toEqual(['app-docs in the dock', 'app-lead in the dock'])
    expect(screen.queryByRole('listitem', { name: 'app-fix in the dock' })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Show 1 resting' }))
    expect(screen.getByRole('listitem', { name: 'app-fix in the dock' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Hide resting' }))
    expect(screen.queryByRole('listitem', { name: 'app-fix in the dock' })).toBeNull()
  })
})

describe('Dock resting: idle on its own', () => {
  it('keeps the tile of an idle worker on its background job or a declared wait, words it so, and rests it when the wait is over', async () => {
    const { host, wrap, model } = fixture()
    model.selectAgent('h1', 'lead')
    host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.IDLE } }, waitingAll: [], waiting: [] }))
    render(wrap(<Dock />))
    expect(screen.queryByRole('listitem', { name: 'app-fix in the dock' })).toBeNull()
    act(() => host.store.setState({ agentWaits: { w1: create(AgentWaitSchema, { kind: AgentWaitKind.BACKGROUND, detail: 'make test' }) } }))
    const tile = await screen.findByRole('listitem', { name: 'app-fix in the dock' })
    // A background wait with no pull request yet is still building ("only then is a background command its checks").
    expect(tile).toHaveTextContent('Building · running checks')
    act(() => host.store.setState({ agentWaits: { w1: create(AgentWaitSchema, { kind: AgentWaitKind.DECLARED, detail: 'the review' }) } }))
    await waitFor(() => expect(screen.getByRole('listitem', { name: 'app-fix in the dock' })).toHaveTextContent('Building · the review'))
    // A report or a message to wait for is rest.
    act(() => host.store.setState({ agentWaits: { w1: create(AgentWaitSchema, { kind: AgentWaitKind.REPORTED, from: 'app-lead' }) } }))
    await waitFor(() => expect(screen.queryByRole('listitem', { name: 'app-fix in the dock' })).toBeNull())
  })
})

describe('Dock resting: helpers and scope', () => {
  it('keeps the tile of an idle worker while a reviewer folded into it works, and counts the agents it hides', async () => {
    const { host, wrap, model } = fixture()
    model.selectAgent('h1', 'lead')
    host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.IDLE }, rv: agent('rv', { name: 'app-rev', role: AgentRole.REVIEWER, parentId: 'w1', state: AgentState.WORKING }) } }))
    render(wrap(<Dock />))
    expect(screen.getByRole('listitem', { name: 'app-fix in the dock' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /resting/ })).toBeNull()
    // The reviewer is done: the worker, idle again, rests with it. The count is of tiles: a folded helper is not counted.
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, rv: { ...s.agents.rv!, state: AgentState.IDLE } } })))
    expect(await screen.findByRole('button', { name: 'Show 1 resting' })).toBeInTheDocument()
  })

  it('keeps the open agent when it is a helper folded into an idle worker, and a helper that waits on an answer', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState((s) => ({
      agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.IDLE }, rv: agent('rv', { name: 'app-rev', role: AgentRole.REVIEWER, parentId: 'w1', state: AgentState.IDLE }) },
    }))
    model.selectAgent('h1', 'rv')
    render(wrap(<Dock />))
    expect(screen.getByRole('listitem', { name: 'app-fix in the dock' })).toBeInTheDocument() // the open agent's tile, with it as a chip
    act(() => model.selectAgent('h1', 'lead'))
    expect(await screen.findByRole('button', { name: 'Show 1 resting' })).toBeInTheDocument()
    // The reviewer asked a question that waits for an answer: its tile comes back.
    act(() => host.store.setState({ waitingAll: [create(WaitingSchema, { kind: WaitingKind.QUESTION, runId: 'r1', agentId: 'rv' })] }))
    await waitFor(() => expect(screen.getByRole('listitem', { name: 'app-fix in the dock' })).toBeInTheDocument())
  })

  it('folds the resting agents again in another run', async () => {
    const { host, wrap, model } = fixture()
    model.selectAgent('h1', 'lead')
    host.store.setState((s) => ({
      runs: { ...s.runs, r2: create(RunSchema, { id: 'r2', title: 'web', status: RunStatus.OPEN }) },
      agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.IDLE }, o1: agent('o1', { runId: 'r2', role: AgentRole.ROOT, name: 'web-lead' }), o2: agent('o2', { runId: 'r2', role: AgentRole.WORKER, parentId: 'o1', name: 'web-fix', state: AgentState.IDLE }) },
    }))
    render(wrap(<Dock />))
    await userEvent.click(screen.getByRole('button', { name: 'Show 1 resting' }))
    expect(screen.getByRole('listitem', { name: 'app-fix in the dock' })).toBeInTheDocument()
    act(() => model.selectAgent('h1', 'o1'))
    expect(screen.queryByRole('listitem', { name: 'web-fix in the dock' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Show 1 resting' })).toBeInTheDocument()
  })
})

describe('Splits', () => {
  it('shows an agent beside the open one from its tab or the dock, stacks and unstacks, swaps and closes a pane', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState({ daemon: { capabilities: [] } as never })
    model.store.setState({ hostId: 'h1' })
    model.selectAgent('h1', 'lead')
    model.selectAgent('h1', 'w1')
    model.selectAgent('h1', 'lead')
    render(wrap(<><TabBar /><Panes host={host} agentId="lead" /><Dock /></>))
    const tabs = screen.getByRole('tablist', { name: 'Open agents' })
    // The tab's menu (right click) has it; the tab shows no button of its own, so hovering changes nothing.
    expect(within(tabs).queryByRole('button', { name: 'Show app-fix beside' })).toBeNull()
    fireEvent.contextMenu(within(tabs).getByRole('tab', { name: /app-fix/ }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Show beside' }))
    expect(model.store.getState().side).toEqual([{ hostId: 'h1', agentId: 'w1', tab: 'chat' }])
    const split = screen.getByRole('region', { name: 'Split pane' })
    expect(within(split).getByRole('article', { name: 'app-fix' })).toBeInTheDocument()
    expect(within(screen.getByRole('region', { name: 'Main pane' })).getByRole('article', { name: 'app-lead' })).toBeInTheDocument()
    expect(screen.getByRole('group', { name: 'Panes' }).className).toContain('flex-row')

    await userEvent.click(screen.getByRole('button', { name: 'Stack the panes' }))
    expect(screen.getByRole('group', { name: 'Panes' }).className).toContain('flex-col')

    // A pane has its own view (its CLI toggle sets it; jsdom has no terminal to show).
    act(() => model.setPaneTab({ hostId: 'h1', agentId: 'w1' }, 'terminal'))
    expect(model.store.getState().side[0]!.tab).toBe('terminal')
    expect(model.store.getState().tab).toBe('chat')

    await userEvent.click(within(split).getByRole('button', { name: 'Make this the main pane' }))
    expect(model.store.getState()).toMatchObject({ agentId: 'w1', tab: 'terminal', side: [{ agentId: 'lead', tab: 'chat' }] })

    // A pane's title row names its agent.
    expect(within(screen.getByRole('region', { name: 'Split pane' })).getByRole('heading', { name: 'app-lead' })).toBeInTheDocument()
    act(() => model.setPanel(false))

    await userEvent.click(within(screen.getByRole('region', { name: 'Split pane' })).getByRole('button', { name: 'Close this pane' }))
    expect(model.store.getState().side).toEqual([])
    expect(model.store.getState().tabs).toHaveLength(2)

    // From the dock.
    await userEvent.click(screen.getByRole('button', { name: 'Pin app-lead as a split' }))
    expect(model.store.getState().side.map((p) => p.agentId)).toEqual(['lead'])
  })
})

describe('WatchAll tiles follow the host\'s store', () => {
  it('moves a tile to needing the user when a plan arrives for it', async () => {
    const { host, client, wrap } = fixture()
    Object.assign(client, { readTranscript: vi.fn(async () => create(ReadTranscriptResponseSchema, { supported: true })) })
    host.store.setState((s) => ({ agents: { ...s.agents, w2: agent('w2', { name: 'app-w2', role: AgentRole.WORKER, parentId: 'lead', state: AgentState.IDLE }) } }))
    render(wrap(<WatchAll />))
    const tile = await screen.findByRole('listitem', { name: 'app-w2 in the grid' })
    expect(tile).toHaveTextContent(/idle/i)
    const plan = create(WaitingSchema, { kind: WaitingKind.PLAN, runId: 'r1', agentId: 'w2', forUser: true, message: create(MessageSchema, { id: 'm9', type: MessageType.PLAN, runId: 'r1' }) })
    act(() => host.store.setState({ waiting: [plan], waitingAll: [plan] }))
    expect(screen.getByRole('listitem', { name: 'app-w2 in the grid' })).toHaveTextContent(/needs you/i)
  })
})

describe('SidePanel', () => {
  const costResp = create(GetCostResponseSchema, { usd: 7.5, plans: [create(PlanCostSchema, { plan: 'claude', label: 'Claude', tokens: 1000n, percent: 4, percentBasis: 'estimated', roles: [create(RoleCostSchema, { role: 'root', tokens: 600n }), create(RoleCostSchema, { role: 'worker', tokens: 400n })] })], agents: [create(AgentCostSchema, { name: 'app-fix', usd: 2 }), create(AgentCostSchema, { name: 'app-lead', usd: 5.5 })] })
  const usageResp = create(GetUsageResponseSchema, { quotaStop: 90, minQuota: 10, claude: create(ClaudeUsageSchema, { windows: [create(ClaudeUsageWindowSchema, { label: 'weekly window', used: 95 })], atReserve: ['weekly window'] }) })

  function panelFixture() {
    const f = fixture()
    Object.assign(f.client, { listBacklog: vi.fn(async () => create(ListBacklogResponseSchema, {})), getCost: vi.fn(async () => costResp), getUsage: vi.fn(async () => usageResp), getRunOverview: vi.fn(async () => create(GetRunOverviewResponseSchema, { overview: create(RunOverviewSchema, { runId: 'r1', seq: 1n, headline: 'Fixing the parser', working: [create(OverviewAgentSchema, { agentId: 'w1', name: 'app-fix', role: AgentRole.WORKER, stage: AgentStage.REVIEW, stageDetail: 'round 1 · 1 of 1 answered', pullRequests: [create(PullRequestSchema, { agentId: 'w1', number: 12, url: 'https://github.com/o/r/pull/12', state: 'open', checks: 'failing' })] })] }) })), setMode: vi.fn(async () => create(SetModeResponseSchema, { mode: 'balanced', source: 'host' })) })
    f.host.store.setState((s) => ({
      waiting: [create(WaitingSchema, { kind: WaitingKind.PLAN, runId: 'r1', agentId: 'w1', message: create(MessageSchema, { id: 'm1', type: MessageType.PLAN, runId: 'r1', toId: 'lead' }) })],
      pullRequests: { w1: create(AgentPullRequestsSchema, { agentId: 'w1', pullRequests: [create(PullRequestSchema, { agentId: 'w1', number: 12, url: 'https://github.com/o/r/pull/12', state: 'open', checks: 'failing' })] }) },
      agents: { ...s.agents },
    }))
    return f
  }

  it('lists the open pull requests and folds the merged and closed ones under a count', async () => {
    const { host, wrap } = panelFixture()
    const pr = (number: number, state: string) => create(PullRequestSchema, { agentId: 'w1', number, url: `https://github.com/o/r/pull/${number}`, state })
    host.store.setState({ pullRequests: { w1: create(AgentPullRequestsSchema, { agentId: 'w1', pullRequests: [pr(3, 'merged'), pr(12, 'open'), pr(2, 'closed')] }) } })
    render(wrap(<SidePanel host={host} agentId="lead" />))
    const prs = screen.getByRole('region', { name: 'Pull requests' })
    expect(within(within(prs).getByRole('list', { name: 'Open pull requests' })).getAllByRole('listitem')).toHaveLength(1)
    expect(prs).toHaveTextContent('#12')
    expect(prs).not.toHaveTextContent('#3')
    await userEvent.click(within(prs).getByRole('button', { name: /Merged and closed/ }))
    expect(within(within(prs).getByRole('list', { name: 'Merged and closed pull requests' })).getAllByRole('listitem').map((l) => l.textContent?.slice(0, 2))).toEqual(['#3', '#2'])
  })

  it('shows the run\'s pipeline first, then its PRs, with the run\'s progress on top', async () => {
    const { host, client, wrap, model } = panelFixture()
    host.store.setState((s) => ({ agents: { ...s.agents, rv: agent('rv', { role: AgentRole.REVIEWER, name: 'rev', parentId: 'w1' }) } }))
    render(wrap(<SidePanel host={host} agentId="lead" />))
    // Workers only, one row each with its road to merged; no tree, no resting count or toggle.
    const rows = await screen.findByRole('list', { name: 'Workers of the run' })
    expect(within(rows).getAllByRole('button')).toHaveLength(1)
    expect(within(rows).getByRole('list', { name: /Plan, Build, Review, Checks, Merged: now at Review/ })).toBeInTheDocument()
    expect(rows).toHaveTextContent('round 1 · 1 of 1 answered')
    expect(screen.getByTestId('run-progress')).toHaveTextContent('0 of 1 merged')
    expect(screen.queryByRole('list', { name: 'Agent tree' })).toBeNull()
    expect(screen.queryByRole('button', { name: /resting/ })).toBeNull()
    const prs = screen.getByRole('region', { name: 'Pull requests' })
    expect(prs).toHaveTextContent('#12')
    expect(within(prs).getByRole('img', { name: 'Checks failing' })).toBeInTheDocument()
    expect(prs).toHaveTextContent('app-fix')
    expect(await screen.findByTestId('run-headline')).toHaveTextContent('Fixing the parser')
    expect(await screen.findByTestId('plan-claude')).toHaveTextContent('≈ 4%')
    expect(client.getCost).toHaveBeenCalledWith({ agents: false, runId: 'r1', since: '' })
    // The quota is in the sidebar's footer, the autonomy in the project's settings.
    expect(screen.queryByRole('region', { name: 'Quota' })).toBeNull()
    expect(screen.queryByRole('region', { name: 'Autonomy' })).toBeNull()
    await userEvent.click(within(rows).getByRole('button', { name: /Fix/ }))
    expect(model.store.getState()).toMatchObject({ agentId: 'w1' })
  })

  it('shows another agent\'s run summary, its own PRs, and its details folded', async () => {
    const { host, wrap, model } = panelFixture()
    host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, branch: 'mesh/r1/fix', sessionId: 'sess-1' } } }))
    const open = vi.fn()
    ;(window as unknown as { desktop: unknown }).desktop = { openExternal: open }
    render(wrap(<SidePanel host={host} agentId="w1" />))
    expect(await screen.findByTestId('plan-claude')).toBeInTheDocument()
    const details = screen.getByRole('region', { name: 'Details' })
    await userEvent.click(within(details).getByRole('button', { name: /Details/ }))
    for (const t of ['app', 'home', 'mesh/r1/fix', 'sess-1', 'w1']) expect(details).toHaveTextContent(t)
    await userEvent.click(within(screen.getByRole('region', { name: 'Pull requests' })).getByRole('button', { name: /^#12/ }))
    expect(open).toHaveBeenCalledWith('https://github.com/o/r/pull/12')
    await userEvent.click(screen.getByRole('button', { name: 'Hide the side panel' }))
    expect(model.store.getState().panelOpen).toBe(false)
    delete (window as unknown as { desktop?: unknown }).desktop
  })

  it('sends a comment on an open PR to the agent that wrote it, as a task, and shows a refusal', async () => {
    const { host, client, wrap } = panelFixture()
    render(wrap(<SidePanel host={host} agentId="lead" />))
    await userEvent.click(await screen.findByRole('button', { name: 'Comment on #12' }))
    const box = screen.getByLabelText('Comment on #12 for app-fix')
    expect(screen.getByRole('button', { name: 'Send to app-fix' })).toBeDisabled()
    await userEvent.type(box, 'rename the helper')
    client.sendMessage.mockRejectedValueOnce(new Error('[failed_precondition] agent has exited'))
    await userEvent.click(screen.getByRole('button', { name: 'Send to app-fix' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('agent has exited')
    await userEvent.click(screen.getByRole('button', { name: 'Send to app-fix' }))
    await waitFor(() => expect(client.sendMessage).toHaveBeenCalledTimes(2))
    expect(client.sendMessage.mock.calls[1]![0]).toMatchObject({ to: 'w1', type: MessageType.TASK, body: 'Comment on https://github.com/o/r/pull/12:\n\nrename the helper' })
    await waitFor(() => expect(screen.queryByLabelText('Comment on #12 for app-fix')).toBeNull())
  })

  it('holds and releases a PR\'s merge, and shows it held', async () => {
    const { host, client, wrap } = panelFixture()
    render(wrap(<SidePanel host={host} agentId="lead" />))
    await userEvent.click(await screen.findByRole('button', { name: 'Hold the merge of #12' }))
    expect(client.holdPullRequest.mock.calls[0]![0]).toMatchObject({ url: 'https://github.com/o/r/pull/12', release: false })
    // The host's event says it is held: the button offers the release and a badge says so.
    act(() => host.store.setState((s) => ({ pullRequests: { ...s.pullRequests, w1: create(AgentPullRequestsSchema, { agentId: 'w1', pullRequests: [create(PullRequestSchema, { agentId: 'w1', number: 12, url: 'https://github.com/o/r/pull/12', state: 'open', held: true })] }) } })))
    expect(within(screen.getByRole('region', { name: 'Pull requests' })).getByText('held')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Release the merge of #12' }))
    expect(client.holdPullRequest.mock.calls[1]![0]).toMatchObject({ release: true })
  })

  it('says so when the usage can\'t be read, and when no agent is open', async () => {
    const { host, client, wrap } = panelFixture()
    client.getCost.mockRejectedValue(new Error('no cost data'))
    const { unmount } = render(wrap(<SidePanel host={host} agentId="lead" />))
    expect(await screen.findByText(/Couldn't read the usage: no cost data/)).toBeInTheDocument()
    unmount()
    render(wrap(<SidePanel host={host} />))
    expect(screen.getByText(/Open an agent to see/)).toBeInTheDocument()
  })
})

describe('FindBar', () => {
  it('finds as you type, steps with Enter and Shift+Enter, and closes on Escape wherever the focus is', async () => {
    const { wrap, model } = fixture()
    const find = { start: vi.fn(), stop: vi.fn(), onResult: vi.fn((cb: (r: { active: number; total: number }) => void) => ((find.cb = cb), () => {})), cb: undefined as undefined | ((r: { active: number; total: number }) => void) }
    ;(model.api as unknown as { find: unknown }).find = find
    model.openFind(true)
    render(wrap(<FindBar />))
    await userEvent.type(screen.getByRole('textbox', { name: 'Find' }), 'ab')
    expect(find.start).toHaveBeenLastCalledWith('ab', true, false)
    // Match 1 is the bar's own field: the count leaves it out, and landing on it steps on.
    act(() => find.cb!({ active: 3, total: 6 }))
    expect(screen.getByRole('status')).toHaveTextContent('2 of 5')
    find.start.mockClear()
    act(() => find.cb!({ active: 1, total: 6 }))
    expect(find.start).toHaveBeenLastCalledWith('ab', true, true)
    act(() => find.cb!({ active: 1, total: 1 }))
    expect(screen.getByRole('status')).toHaveTextContent('No match')
    await userEvent.keyboard('{Shift>}{Enter}{/Shift}')
    expect(find.start).toHaveBeenLastCalledWith('ab', false, true)
    act(() => (document.activeElement as HTMLElement).blur())
    // An Escape something else took (a dialog, the composer) leaves it open.
    const taken = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true })
    taken.preventDefault()
    window.dispatchEvent(taken)
    expect(model.store.getState().findOpen).toBe(true)
    fireEvent.keyDown(window, { key: 'Escape' })
    expect(find.stop).toHaveBeenCalled()
    expect(model.store.getState().findOpen).toBe(false)
  })
})

describe('ProjectSettingsDialog', () => {
  const list = (key: string, v: string[]) => create(SettingDescriptor, { key, value: fromJson(ValueSchema, v) })

  it('sets the autonomy level of a project in the host\'s two lists, only when the host has them, and its free models', async () => {
    const { host, client, wrap, model } = fixture()
    model.openProjectSettings({ hostId: 'h1', repo: '/p/app' })
    const { unmount } = render(wrap(<ProjectSettingsDialog />))
    expect(screen.queryByLabelText('Autonomy')).toBeNull()
    expect(screen.getByText(/no autonomy settings yet/)).toBeInTheDocument()
    unmount()
    host.store.setState({ settings: { 'repos.user_merges': list('repos.user_merges', ['/p/shop']), 'repos.user_approves_plans': list('repos.user_approves_plans', []), 'repos.no_free_models': list('repos.no_free_models', []) } })
    render(wrap(<ProjectSettingsDialog />))
    const select = screen.getByLabelText('Autonomy')
    expect(select).toHaveValue('default')
    await userEvent.selectOptions(select, 'plans')
    await waitFor(() => expect(client.setSetting).toHaveBeenCalledTimes(1))
    expect(client.setSetting.mock.calls[0]![0]).toMatchObject({ key: 'repos.user_approves_plans', value: { kind: { case: 'listValue' } } })
    await userEvent.click(screen.getByRole('checkbox', { name: 'Free models allowed' }))
    await waitFor(() => expect(client.setSetting).toHaveBeenCalledTimes(2))
    expect(client.setSetting.mock.calls[1]![0]).toMatchObject({ key: 'repos.no_free_models' })
    await userEvent.click(screen.getByRole('checkbox', { name: 'Pinned in the sidebar' }))
    expect(model.store.getState().pins).toEqual({ h1: ['/p/app'] })
  })

  it('puts the first autonomy write back when the second fails, so a repo is never left in neither list', async () => {
    const { host, client, wrap, model } = fixture()
    host.store.setState({ settings: { 'repos.user_merges': list('repos.user_merges', ['/p/shop']), 'repos.user_approves_plans': list('repos.user_approves_plans', ['/p/other']) } })
    client.setSetting.mockResolvedValueOnce({}).mockRejectedValueOnce(new Error('[invalid_argument] no'))
    model.openProjectSettings({ hostId: 'h1', repo: '/p/shop' })
    render(wrap(<ProjectSettingsDialog />))
    await userEvent.selectOptions(screen.getByLabelText('Autonomy'), 'plans')
    expect(await screen.findByRole('alert')).toHaveTextContent('no')
    const calls = client.setSetting.mock.calls.map((c) => c[0] as { key: string; value: { kind: { value: { values: Array<{ kind: { value: string } }> } } } })
    // merges written (without /p/shop), plans failed, then merges put back as it was.
    expect(calls.map((c) => c.key)).toEqual(['repos.user_merges', 'repos.user_approves_plans', 'repos.user_merges'])
    expect(calls[2]!.value.kind.value.values.map((v) => v.kind.value)).toEqual(['/p/shop'])
  })
})

describe('SidebarFooter', () => {
  it('has a bell with an Activity list: unread counted on this device, an entry opens its agent', async () => {
    localStorage.clear()
    const { host, wrap, model } = fixture()
    const notice = (seq: number, title: string, forUser: boolean) => ({ seq: BigInt(seq), at: Date.now(), notice: create(UserNoticeSchema, { kind: 'plan', title, body: 'Plan do x', agentId: 'w1', tab: 'chat', forUser }) })
    host.store.setState({ activity: [notice(5, 'app-fix sent a plan', false), notice(6, 'app-lead asks you', true)] })
    render(wrap(<SidebarFooter />))
    const bell = screen.getByRole('button', { name: 'Activity' })
    expect(bell).toHaveTextContent('2')
    await userEvent.click(bell)
    const list = await screen.findByRole('list', { name: 'Activity' })
    const items = within(list).getAllByRole('listitem')
    expect(items[0]).toHaveTextContent('app-lead asks you')
    expect(items[0]).toHaveTextContent('for you')
    expect(items[1]).not.toHaveTextContent('for you')
    // Opened: read, and kept on this device.
    await waitFor(() => expect(localStorage.getItem('agentmesh.activitySeen')).toContain('"h1":"6"'))
    await userEvent.click(within(items[0]!).getByRole('button'))
    expect(model.store.getState()).toMatchObject({ hostId: 'h1', agentId: 'w1', tab: 'chat' })
    await waitFor(() => expect(screen.getByRole('button', { name: 'Activity' })).not.toHaveTextContent('2'))
  })

  it('shows one row per CLI from its fullest window, amber at the reserve', async () => {
    const { client, wrap } = fixture()
    const usage = create(GetUsageResponseSchema, {
      quotaStop: 90,
      minQuota: 10,
      claude: create(ClaudeUsageSchema, { windows: [create(ClaudeUsageWindowSchema, { label: '5h', used: 42 }), create(ClaudeUsageWindowSchema, { label: '7d', used: 95 })], atReserve: ['7d'] }),
      // Free models have no percent: they are not drawn.
      freeLimits: [create(FreeModelLimitSchema, { model: 'opencode/big-pickle-free', hits: 2 })],
    })
    Object.assign(client, { getUsage: vi.fn(async () => usage) })
    render(wrap(<SidebarFooter />))
    // One ring per window column for Claude: 5h at 42%, 7d at 95%, each with its own value text, the reserve in its words.
    const week = await screen.findByRole('meter', { name: 'Claude 7d' })
    expect(week).toHaveAttribute('aria-valuenow', '95')
    expect(week).toHaveAttribute('aria-valuetext', expect.stringContaining('Claude 7d: 95% used'))
    expect(week).toHaveAttribute('aria-valuetext', expect.stringContaining('the host starts nothing new from 90%'))
    const short = screen.getByRole('meter', { name: 'Claude 5h' })
    expect(short).toHaveAttribute('aria-valuenow', '42')
    expect(short).toHaveAttribute('aria-valuetext', expect.stringContaining('Claude 5h: 42% used'))
    expect(screen.getAllByRole('meter')).toHaveLength(2)
    const row = screen.getByRole('listitem')
    expect(row).toHaveTextContent('95%')
    expect(row).toHaveTextContent('42%')
    expect(screen.queryByText('Free models')).toBeNull()
  })

  it('lists every window of a CLI in the row\'s tip', async () => {
    const { client, wrap } = fixture()
    Object.assign(client, { getUsage: vi.fn(async () => create(GetUsageResponseSchema, { quotaStop: 90, minQuota: 10, claude: create(ClaudeUsageSchema, { windows: [create(ClaudeUsageWindowSchema, { label: '5h', key: 'five_hour', used: 42 }), create(ClaudeUsageWindowSchema, { label: '7d', key: 'seven_day', used: 10 })] }) })) })
    render(wrap(<SidebarFooter />))
    const row = (await screen.findByRole('listitem'))
    await userEvent.hover(row)
    const tip = await screen.findByText(/Claude 7d: 10% used/)
    expect(tip.parentElement).toHaveTextContent('Claude 5h: 42% used')
  })

  it('shows bars where the quota will be while the first reading is on its way, then the meters', async () => {
    const { client, wrap } = fixture()
    let land: (u: unknown) => void = () => {}
    Object.assign(client, { getUsage: vi.fn(() => new Promise((r) => { land = r })) })
    render(wrap(<SidebarFooter />))
    expect(await screen.findByRole('status', { name: 'Reading the quota' })).toBeInTheDocument()
    land(create(GetUsageResponseSchema, { quotaStop: 90, minQuota: 10, claude: create(ClaudeUsageSchema, { windows: [create(ClaudeUsageWindowSchema, { label: '5h', used: 42 })] }) }))
    expect((await screen.findAllByRole('meter')).length).toBeGreaterThan(0)
    expect(screen.queryByRole('status', { name: 'Reading the quota' })).toBeNull()
  })

  it('draws nothing for a host with no quota reading', async () => {
    const { client, wrap } = fixture()
    Object.assign(client, { getUsage: vi.fn(async () => create(GetUsageResponseSchema, { quotaStop: 90 })) })
    render(wrap(<SidebarFooter />))
    await waitFor(() => expect(client.getUsage).toHaveBeenCalled())
    expect(screen.queryByRole('meter')).toBeNull()
    expect(screen.queryByRole('status', { name: 'Reading the quota' })).toBeNull()
  })

  it('says an agy reset as a span when it is one ("3h45m") and as given when it is a time, and draws nothing when the read failed', async () => {
    const { client, wrap } = fixture()
    Object.assign(client, { getUsage: vi.fn(async () => create(GetUsageResponseSchema, { quotaStop: 90, minQuota: 10, agyRows: [create(AgyUsageRowSchema, { group: 'Gemini 4 Neon', label: 'Neon', left: 40, resets: '3h45m' }), create(AgyUsageRowSchema, { group: 'Gemini 4 Neon', label: 'Neon', left: 70, resets: '12:00' })], agyTiers: [{ tier: 'strong', model: 'neon', hasLeft: true, left: 40, notes: [] }] })) })
    const { unmount } = render(wrap(<SidebarFooter />))
    // One bar, the fullest row (the 3h45m one, 60% used); its reset is a span in its value text.
    const meter = await screen.findByRole('meter')
    expect(meter).toHaveAttribute('aria-label', 'agy Gemini 4 Neon Neon')
    expect(meter).toHaveAttribute('aria-valuetext', expect.stringContaining('resets in 3h45m'))
    // The other window's reset, given as a time, is in the row's tip with every window.
    const row = screen.getByRole('listitem')
    await userEvent.hover(row)
    const tip = await screen.findByText(/resets 12:00/)
    expect(tip.parentElement).toHaveTextContent('resets in 3h45m')
    unmount()
    Object.assign(client, { getUsage: vi.fn(async () => { throw new Error('[unimplemented] no such action') }) })
    render(wrap(<SidebarFooter />))
    await waitFor(() => expect(client.getUsage).toHaveBeenCalled())
    expect(screen.queryByRole('meter')).toBeNull()
  })

  it('the quota bar tells a screen reader its window, reset and reserve', async () => {
    const { client, wrap } = fixture()
    Object.assign(client, { getUsage: vi.fn(async () => create(GetUsageResponseSchema, { quotaStop: 90, minQuota: 10, claude: create(ClaudeUsageSchema, { windows: [create(ClaudeUsageWindowSchema, { label: '5h', key: 'five_hour', used: 42, resetsAt: timestampFromMs(Date.now() + 2 * 3600_000 + 60_000) })] }) })) })
    render(wrap(<SidebarFooter />))
    const meter = await screen.findByRole('meter', { name: 'Claude 5h' })
    expect(meter).toHaveAttribute('aria-valuetext', expect.stringMatching(/42% used, resets in 2 h .*the host starts nothing new from 90%/))
  })

  it('adds a project by Enter on the path typed, and keeps one already pinned pinned', async () => {
    const { wrap, model, client } = fixture()
    client.listProjects.mockResolvedValue(create(ListProjectsResponseSchema, { projects: [create(ProjectSchema, { path: '/p/apple', name: 'apple' }), create(ProjectSchema, { path: '/p/app', name: 'app' })] }))
    model.togglePin('h1', '/p/app')
    render(wrap(<ProjectSidebar />))
    await addProject()
    await userEvent.type(await screen.findByRole('textbox'), '  /p/app {Enter}')
    expect(model.store.getState().pins).toEqual({ h1: ['/p/app'] })
  })

  it('says a name already in the sidebar is there, and that a ~ path is not taken', async () => {
    const { wrap, model, client } = fixture()
    client.listProjects.mockResolvedValue(create(ListProjectsResponseSchema, { projects: [create(ProjectSchema, { path: '/p/app', name: 'app' })] }))
    model.togglePin('h1', '/p/app')
    render(wrap(<ProjectSidebar />))
    await addProject()
    await userEvent.type(await screen.findByRole('textbox'), 'app{Enter}')
    expect(await screen.findByRole('alert')).toHaveTextContent('app is in the sidebar already')
    await userEvent.clear(screen.getByRole('textbox'))
    await userEvent.type(screen.getByRole('textbox'), '~/projects/foo{Enter}')
    expect(await screen.findByRole('alert')).toHaveTextContent('starting with /')
  })

  it('says so when a typed name matches no project', async () => {
    const { wrap, model } = fixture()
    render(wrap(<ProjectSidebar />))
    await addProject()
    await userEvent.type(await screen.findByRole('textbox'), 'nothing-like-it{Enter}')
    expect(await screen.findByRole('alert')).toHaveTextContent('matches "nothing-like-it"')
    expect(model.store.getState().pins).toEqual({})
  })

  it('shows rows where the host\'s projects will be while they are on their way', async () => {
    const { wrap, client } = fixture()
    let land: (r: ListProjectsResponse) => void = () => {}
    client.listProjects.mockImplementation(() => new Promise<ListProjectsResponse>((r) => { land = r }))
    render(wrap(<ProjectSidebar />))
    await addProject()
    expect(await screen.findByRole('status', { name: "Loading the host's projects" })).toBeInTheDocument()
    land(create(ListProjectsResponseSchema, { projects: [create(ProjectSchema, { path: '/p/apple', name: 'apple' })] }))
    expect(await screen.findByText('/p/apple')).toBeInTheDocument()
    expect(screen.queryByRole('status', { name: "Loading the host's projects" })).toBeNull()
  })

  it('checks a path typed with the host and refuses one that is not a repository, saying why, instead of pinning it', async () => {
    const { wrap, model, client } = fixture()
    client.listProjects.mockImplementation(async (req: unknown) => {
      if ((req as { repo?: string }).repo === '/tmp/plain') throw new Error('[invalid_argument] /tmp/plain is not a git repository')
      if ((req as { repo?: string }).repo === '/p/new') return create(ListProjectsResponseSchema, { projects: [create(ProjectSchema, { path: '/p/new', name: 'new' })] })
      return create(ListProjectsResponseSchema)
    })
    render(wrap(<ProjectSidebar />))
    await addProject()
    await userEvent.type(await screen.findByRole('textbox'), '/tmp/plain{Enter}')
    expect(await screen.findByRole('alert')).toHaveTextContent('/tmp/plain is not a git repository')
    // The quick check: the host fetches nothing and reads no pull requests for it.
    expect(client.listProjects).toHaveBeenCalledWith({ repo: '/tmp/plain', quick: true })
    expect(model.store.getState().pins).toEqual({})
    await userEvent.clear(screen.getByRole('textbox'))
    await userEvent.type(screen.getByRole('textbox'), '/p/new{Enter}')
    await waitFor(() => expect(model.store.getState().pins).toEqual({ h1: ['/p/new'] }))
  })

  it('has one way to each thing: the gear for the settings, Hosts for a host and pairing, and no + for a new lead', async () => {
    const { client, wrap, model } = fixture()
    render(wrap(<SidebarFooter />))
    expect(screen.queryByRole('button', { name: 'New' })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Hosts' }))
    // This fixture is a paired device, not the host's own: it may not make pairing links, so it asks the setup assistant.
    expect((await screen.findAllByRole('menuitem')).map((m) => m.textContent)).toEqual(['Connect a host…', 'Pair a device with the assistant', expect.stringMatching(/^Remove /)])
    const startSetup = vi.fn(async () => ({ agent: { id: 'setup-agent', runId: 'rs' } }))
    Object.assign(client, { startSetup })
    await userEvent.click(screen.getByRole('menuitem', { name: 'Pair a device with the assistant' }))
    await waitFor(() => expect(startSetup).toHaveBeenCalledTimes(1))
    await userEvent.click(screen.getByRole('button', { name: 'Hosts' }))
    await userEvent.keyboard('{Escape}')
    await userEvent.click(screen.getByRole('button', { name: 'Settings' }))
    expect(model.store.getState().settingsOpen).toBe(true)
  })
})

describe('WatchAll', () => {
  it('shows a tile per live agent with its recent conversation, needing-you first, and a click opens it', async () => {
    const { host, client, wrap, model } = fixture()
    Object.assign(client, {
      readTranscript: vi.fn(async (req: { agent: string }) =>
        create(ReadTranscriptResponseSchema, { supported: true, sessionId: 's', entries: [create(TranscriptEntrySchema, { id: `${req.agent}-1`, kind: TranscriptKind.ASSISTANT, text: `hello from ${req.agent}` })] }),
      ),
    })
    model.store.setState({ watchOpen: true })
    render(wrap(<WatchAll />))
    const grid = screen.getByRole('list', { name: 'Agents' })
    const tiles = within(grid).getAllByRole('listitem', { name: /in the grid/ })
    // The worker at a prompt comes before the idle lead.
    expect(tiles.map((t) => t.getAttribute('aria-label'))).toEqual(['app-fix in the grid', 'app-lead in the grid'])
    expect(await within(tiles[0]!).findByText(/hello from w1/)).toBeInTheDocument()
    expect(tiles[0]).toHaveTextContent('Needs you · Bash')
    await userEvent.click(within(tiles[0]!).getByRole('button', { name: 'Open app-fix' }))
    expect(model.store.getState()).toMatchObject({ agentId: 'w1', watchOpen: false })
  })

  it('pins a tile as a split, and says so when there is nobody to watch', async () => {
    const { host, client, wrap, model } = fixture()
    Object.assign(client, { readTranscript: vi.fn(async () => create(ReadTranscriptResponseSchema, { supported: false })) })
    model.selectAgent('h1', 'lead')
    model.store.setState({ watchOpen: true })
    render(wrap(<WatchAll />))
    await userEvent.click(await screen.findByRole('button', { name: 'Pin app-fix as a split' }))
    expect(model.store.getState().side.map((p) => p.agentId)).toEqual(['w1'])
    expect(await screen.findAllByText('No conversation record for this CLI.')).toHaveLength(2)
    act(() => host.store.setState({ agents: {} }))
    expect(screen.getByText('No live agents in the open runs.')).toBeInTheDocument()
  })
})

describe('The Live row and the agent card', () => {
  it('shows what runs and what needs the user, is pressed while Watch all is open, and toggles it', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState((s) => ({ agents: { ...s.agents, lead: { ...s.agents.lead!, state: AgentState.WORKING } } }))
    render(wrap(<LiveRow />))
    const row = screen.getByRole('button', { name: 'Live: 1 working, 1 need you' })
    expect(row).toHaveAttribute('aria-pressed', 'false')
    await userEvent.click(row)
    expect(model.store.getState().watchOpen).toBe(true)
    expect(row).toHaveAttribute('aria-pressed', 'true')
    await userEvent.click(row)
    expect(model.store.getState().watchOpen).toBe(false)
  })

  it('closes Watch all on Esc, but not while a field has the focus', async () => {
    const { client, wrap, model } = fixture()
    Object.assign(client, { readTranscript: vi.fn(async () => create(ReadTranscriptResponseSchema, { supported: false })) })
    model.store.setState({ watchOpen: true })
    render(wrap(<><input aria-label="field" /><WatchAll /></>))
    await userEvent.type(screen.getByLabelText('field'), '{Escape}')
    expect(model.store.getState().watchOpen).toBe(true)
    act(() => screen.getByLabelText('field').blur())
    await userEvent.keyboard('{Escape}')
    expect(model.store.getState().watchOpen).toBe(false)
  })

  it('has no Watch all button in the dock', () => {
    const { wrap } = fixture()
    render(wrap(<Dock />))
    expect(screen.queryByRole('button', { name: /Watch all/ })).toBeNull()
  })

  it('reads as a short name, the stage word as a link, and the model as one line, with no pills', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, repo: '/p/other', model: 'sonnet', effort: 'high' } } }))
    model.selectAgent('h1', 'lead')
    render(wrap(<Dock />))
    const tile = screen.getByRole('listitem', { name: 'app-fix in the dock' })
    expect(tile).toHaveTextContent('App fix')
    // The effort is its own span after the model (flex gap between them), so textContent joins them without a space before "·".
    expect(tile).toHaveTextContent(/Sonnet\s*· high/)
    expect(tile).toHaveTextContent('other') // its repo differs from the lead's
    expect(tile.querySelector('[class*="rounded-full"][class*="bg-muted"]')).toBeNull()
    // The lead wears a crown, the worker none.
    expect(within(screen.getByRole('listitem', { name: 'app-lead in the dock' })).getByRole('img', { name: 'Lead' })).toBeInTheDocument()
    expect(within(tile).queryByRole('img', { name: 'Lead' })).toBeNull()
    // The stage word is a link: a tool prompt goes to the agent's terminal.
    await userEvent.click(within(tile).getByRole('button', { name: 'Needs you' }))
    expect(model.store.getState()).toMatchObject({ hostId: 'h1', agentId: 'w1' })
  })

  it('lets a done tile leave the dock after a minute, while Watch all still lists it', async () => {
    const { host, client, wrap, model } = fixture()
    Object.assign(client, { readTranscript: vi.fn(async () => create(ReadTranscriptResponseSchema, { supported: false })) })
    const done = create(MessageSchema, { id: 'md', runId: 'r1', type: MessageType.DONE, createdAt: timestampFromMs(Date.now() - 5 * 60_000), from: { $typeName: 'agentmesh.v1.Actor', id: 'w1', name: 'app-fix', class: ActorClass.WORKER, runId: 'r1' } })
    host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.WORKING } }, messages: { md: done } }))
    model.selectAgent('h1', 'lead')
    render(wrap(<><Dock /><WatchAll /></>))
    // Reported done five minutes ago and working again would be building; make it idle so it stays done.
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.IDLE } }, waitingAll: [], waiting: [] })))
    await waitFor(() => expect(screen.queryByRole('listitem', { name: 'app-fix in the dock' })).toBeNull())
    expect(screen.getByRole('listitem', { name: 'app-fix in the grid' })).toHaveTextContent('Done')
  })

  it('shows the todo bar of a working agent whose todos the host reads, and none for one it cannot', async () => {
    const { host, client, wrap, model } = fixture()
    host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.WORKING, needsInput: 0 } }, waitingAll: [], waiting: [] }))
    model.selectAgent('h1', 'lead')
    const getAgentProgress = vi.fn(async () =>
      create(GetAgentProgressResponseSchema, { supported: true, plan: [create(PlanItemSchema, { content: 'Read', status: 'completed' }), create(PlanItemSchema, { content: 'Run the tests', status: 'in_progress' })] }),
    )
    Object.assign(client, { getAgentProgress })
    render(wrap(<Dock />))
    const tile = screen.getByRole('listitem', { name: 'app-fix in the dock' })
    // The dock's dense bar: "1/2" with a progress element; the current step ("Run the tests") is its title, on hover.
    const bar = await within(tile).findByRole('progressbar', { name: 'Plan progress' })
    expect(bar).toHaveAttribute('max', '2')
    expect(bar).toHaveAttribute('value', '1')
    expect(tile).toHaveTextContent('1/2')
    expect(bar.parentElement).toHaveAttribute('title', '1 of 2 · Run the tests')
  })

  it('reads no todos for an agent that does not work, and shows no bar for a CLI the host cannot read', async () => {
    const { host, client, wrap, model } = fixture()
    model.selectAgent('h1', 'lead')
    const getAgentProgress = vi.fn(async () => create(GetAgentProgressResponseSchema, { supported: false }))
    Object.assign(client, { getAgentProgress })
    render(wrap(<Dock />))
    expect(getAgentProgress).not.toHaveBeenCalled() // the worker waits at a prompt, the lead is idle
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.WORKING, needsInput: 0 } }, waitingAll: [], waiting: [] })))
    await waitFor(() => expect(getAgentProgress).toHaveBeenCalled())
    expect(screen.queryByRole('progressbar')).toBeNull()
  })
})

describe('ModelControl and vendor icons', () => {
  const kinds = create(CheckModelsResponseSchema, { kinds: [create(KindModelsSchema, { kind: 'claude', listed: [create(ModelFamilyEntrySchema, { family: 'opus' }), create(ModelFamilyEntrySchema, { family: 'sonnet' })] })] })

  function control(o: Parameters<typeof create<typeof AgentSchema>>[1] = {}) {
    const f = fixture()
    Object.assign(f.client, { switchAgent: vi.fn(async (_req: unknown) => ({})), checkModels: vi.fn(async (_req: unknown) => kinds) })
    const a = agent('c1', { name: 'app-c', kind: 'claude', model: 'sonnet', effort: 'high', tier: 'mid', ...o })
    f.host.store.setState((s) => ({ agents: { ...s.agents, c1: a } }))
    return { ...f, a, client: f.client as typeof f.client & { switchAgent: ReturnType<typeof vi.fn>; checkModels: ReturnType<typeof vi.fn> } }
  }

  it('shows the CLI, model and effort with the vendor\'s mark, and a reopen under way, read-only', () => {
    const { a, wrap } = control({ pendingReopen: create(ReopenSchema, { model: 'opus', effort: 'high', why: 'moved' }) })
    render(wrap(<ModelControl agent={a} />))
    expect(screen.getByTestId('runs-on')).toHaveTextContent('claude · Sonnet · high')
    expect(screen.getByRole('img', { name: 'Anthropic Claude' })).toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('Switching to opus (moved)…')
    expect(screen.queryByRole('button')).toBeNull() // the picker by the composer is the one place to change it
  })

  it('draws the agent in its billing plan even on another provider\'s model, while the model chip shows that provider', () => {
    // The Claude-via-Go case: the agent is billed OpenCode, its model chip is the Kimi model's vendor.
    const { host, a, wrap } = control({ model: 'kimi-k3.1-pro' })
    render(wrap(<><ModelControl agent={a} /><ModelPicker host={host} agent={a} /></>))
    expect(screen.getByRole('img', { name: 'OpenCode' })).toBeInTheDocument()
    expect(screen.getByRole('img', { name: 'Moonshot AI' })).toBeInTheDocument()
  })

  it('the picker\'s chip names the model and effort, and says what a reopen under way will switch to', () => {
    const { host, a, wrap } = control()
    const { unmount } = render(wrap(<ModelPicker host={host} agent={a} />))
    const chip = screen.getByTestId('model-chip')
    // One quiet line of text, no pills: the label and the effort.
    expect(chip).toHaveTextContent('Sonnet · high')
    expect(chip.querySelector('[class*="rounded-full"], [class*="bg-muted"]')).toBeNull()
    unmount()
    render(wrap(<ModelPicker host={host} agent={{ ...a, pendingReopen: create(ReopenSchema, { model: 'opus' }) }} />))
    expect(screen.getByTestId('model-chip')).toHaveTextContent('→ opus')
  })

  it('says "CLI default" for an agent on the CLI\'s own model, with the CLI\'s name', () => {
    const { host, a, wrap } = control({ model: '', effort: '' })
    render(wrap(<ModelPicker host={host} agent={a} />))
    expect(screen.getByTestId('model-chip')).toHaveTextContent('claude default')
  })
  it('switches from the picker: to a model of the list, or the effort alone, each one call', async () => {
    const { host, a, wrap, client } = control()
    render(wrap(<ModelPicker host={host} agent={a} />))
    await userEvent.click(screen.getByRole('button', { name: /^Model: / }))
    // One provider: its models are the top level, the current one marked; the effort is a submenu with its current one marked.
    expect(await screen.findByRole('menuitemradio', { name: 'Sonnet' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByRole('menuitem', { name: /^Effort/ })).toHaveTextContent('high')
    await userEvent.click(screen.getByRole('menuitemradio', { name: 'Opus' }))
    await waitFor(() => expect(client.switchAgent).toHaveBeenCalledTimes(1))
    expect(client.switchAgent.mock.calls[0]![0]).toMatchObject({ agent: 'c1', tier: '', model: 'opus', effort: '', next: false })

    await userEvent.click(screen.getByRole('button', { name: /^Model: / }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /^Effort/ }))
    expect(await screen.findByRole('menuitemradio', { name: 'high' })).toHaveAttribute('aria-checked', 'true')
    await userEvent.click(screen.getByRole('menuitemradio', { name: 'low' }))
    await waitFor(() => expect(client.switchAgent).toHaveBeenCalledTimes(2))
    expect(client.switchAgent.mock.calls[1]![0]).toMatchObject({ tier: '', model: '', effort: 'low' })
    // The effort already chosen is not sent again.
    await userEvent.click(screen.getByRole('button', { name: /^Model: / }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /^Effort/ }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: 'high' }))
    expect(client.switchAgent).toHaveBeenCalledTimes(2)
  })

  it('opens a provider\'s models in a second menu when the models come from more than one', async () => {
    const { host, a, wrap, client } = control({ kind: 'agy', model: 'neon', effort: '' })
    client.checkModels.mockResolvedValue(create(CheckModelsResponseSchema, { kinds: [create(KindModelsSchema, { kind: 'agy', listed: ['neon', 'hydrogen', 'opus'].map((family) => create(ModelFamilyEntrySchema, { family })) })] }))
    render(wrap(<ModelPicker host={host} agent={a} />))
    await userEvent.click(screen.getByRole('button', { name: /^Model: / }))
    // The top level: a row per provider (the agent's own first, with its model as a hint), then the effort.
    const gemini = await screen.findByRole('menuitem', { name: /Google Gemini/ })
    expect(gemini).toHaveTextContent('Neon')
    expect(screen.queryByRole('menuitemradio')).toBeNull()
    await userEvent.hover(gemini)
    expect((await screen.findAllByRole('menuitemradio')).map((r) => r.textContent)).toEqual(['Neon', 'Hydrogen'])
    expect(screen.getByRole('menuitemradio', { name: 'Neon' })).toHaveAttribute('aria-checked', 'true')
  })

  it('chooses a provider\'s model by the keyboard alone: open, Down to the provider (the second), Right into its models, Enter', async () => {
    const { host, a, wrap, client } = control({ kind: 'agy', model: 'neon', effort: '' })
    client.checkModels.mockResolvedValue(create(CheckModelsResponseSchema, { kinds: [create(KindModelsSchema, { kind: 'agy', listed: ['neon', 'hydrogen', 'opus'].map((family) => create(ModelFamilyEntrySchema, { family })) })] }))
    render(wrap(<ModelPicker host={host} agent={a} />))
    screen.getByRole('button', { name: /^Model: / }).focus()
    await userEvent.keyboard('{Enter}')
    await screen.findByRole('menuitem', { name: /Anthropic Claude/ })
    await userEvent.keyboard('{ArrowDown}{ArrowDown}{ArrowRight}')
    expect((await screen.findAllByRole('menuitemradio')).map((r) => r.textContent)).toEqual(['Opus'])
    await userEvent.keyboard('{Enter}')
    await waitFor(() => expect(client.switchAgent.mock.calls[0]![0]).toMatchObject({ model: 'opus' }), { timeout: 10_000 })
  })
  it('"Other model…" asks for a model id the host does not list and switches to it', async () => {
    const { host, a, wrap, client } = control()
    client.checkModels.mockResolvedValue(create(CheckModelsResponseSchema, { kinds: [] }))
    render(wrap(<ModelPicker host={host} agent={a} />))
    await userEvent.click(screen.getByRole('button', { name: /^Model: / }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Other model…' }))
    const send = await screen.findByRole('button', { name: 'Switch' })
    expect(send).toBeDisabled()
    await userEvent.type(screen.getByRole('textbox', { name: 'Model' }), ' claude-opus-5-5 ')
    await userEvent.click(send)
    await waitFor(() => expect(client.switchAgent).toHaveBeenCalledTimes(1))
    expect(client.switchAgent.mock.calls[0]![0]).toMatchObject({ agent: 'c1', tier: '', model: 'claude-opus-5-5', effort: '' })
    expect(screen.queryByRole('textbox', { name: 'Model' })).toBeNull()
  })

  it('Mod+L\'s command puts the cursor in the message box, and leaves a disabled one alone', () => {
    const { model } = control()
    const box = document.createElement('textarea')
    box.setAttribute('data-composer', '')
    // A chat whose pane shows the terminal is hidden, and comes first in the page.
    const hidden = document.createElement('section')
    hidden.hidden = true
    const behind = hidden.appendChild(document.createElement('textarea'))
    behind.setAttribute('data-composer', '')
    document.body.append(hidden, box)
    keyedCommands(model).composer()
    expect(document.activeElement).toBe(box)
    hidden.remove()
    box.blur()
    box.disabled = true
    keyedCommands(model).composer()
    expect(document.activeElement).not.toBe(box)
    box.remove()
  })

  it('marks the one family the agent runs on, the longest match', async () => {
    const { host, a, wrap, client } = control({ model: 'gpt-5-codex' })
    client.checkModels.mockResolvedValue(create(CheckModelsResponseSchema, { kinds: [create(KindModelsSchema, { kind: 'claude', listed: [create(ModelFamilyEntrySchema, { family: 'gpt-5' }), create(ModelFamilyEntrySchema, { family: 'gpt-5-codex' })] })] }))
    render(wrap(<ModelPicker host={host} agent={a} />))
    await userEvent.click(screen.getByRole('button', { name: /^Model: / }))
    expect(await screen.findByRole('menuitemradio', { name: 'GPT 5 Codex' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByRole('menuitemradio', { name: 'GPT 5' })).toHaveAttribute('aria-checked', 'false')
  })
  it('reads the host\'s models when the chip is used, not before, and shows the host\'s refusal as a toast', async () => {
    const { host, a, wrap, client, model } = control()
    client.switchAgent.mockRejectedValue(new Error('[failed_precondition] app-c already runs on sonnet at high effort'))
    render(wrap(<ModelPicker host={host} agent={a} />))
    expect(client.checkModels).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: /^Model: / }))
    await waitFor(() => expect(client.checkModels).toHaveBeenCalledTimes(1))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: 'Opus' }))
    await waitFor(() => expect(model.store.getState().notices.map((n) => n.text)).toEqual(['app-c already runs on sonnet at high effort']))
  })

  it('reads the host\'s models when the popover opens from the keyboard, with a skeleton while they are on their way', async () => {
    const { host, a, wrap, client } = control()
    let resolve!: (v: typeof kinds) => void
    client.checkModels.mockImplementation(() => new Promise((r) => { resolve = r }))
    render(wrap(<ModelPicker host={host} agent={a} />))
    // No pointer, no click: only `onOpenChange` can start the read.
    screen.getByRole('button', { name: /^Model: / }).focus()
    await userEvent.keyboard('{Enter}')
    expect(client.checkModels).toHaveBeenCalledTimes(1)
    expect(await screen.findByRole('menuitem', { name: 'Reading the models' })).toBeInTheDocument()
    resolve(kinds)
    await waitFor(() => expect(screen.queryByRole('menuitem', { name: 'Reading the models' })).toBeNull())
    expect(await screen.findByRole('menuitemradio', { name: 'Opus' })).toBeInTheDocument()
  })

  it('ignores a models read whose key another read replaced before its answer came', async () => {
    const { host, a, wrap, client } = control()
    let resolveOld!: (v: typeof kinds) => void
    let resolveNew!: (v: typeof kinds) => void
    client.checkModels.mockImplementationOnce(() => new Promise((r) => { resolveOld = r })).mockImplementationOnce(() => new Promise((r) => { resolveNew = r }))
    const { rerender } = render(wrap(<ModelPicker host={host} agent={a} />))
    screen.getByRole('button', { name: /^Model: / }).focus()
    await userEvent.keyboard('{Enter}')
    expect(client.checkModels).toHaveBeenCalledTimes(1)
    // The key changes (another kind) and its read starts: only that answer may fill the list.
    rerender(wrap(<ModelPicker host={host} agent={{ ...a, kind: 'agy' }} />))
    await userEvent.hover(screen.getByRole('button', { name: /^Model: / }))
    expect(client.checkModels).toHaveBeenCalledTimes(2)
    resolveOld(create(CheckModelsResponseSchema, { kinds: [create(KindModelsSchema, { kind: 'claude', listed: [create(ModelFamilyEntrySchema, { family: 'old-opus' })] })] }))
    // Flush the old answer's handlers: without the guard they would have cleared the skeleton and shown its family.
    await act(async () => {
      await Promise.resolve()
    })
    expect(screen.getByRole('menuitem', { name: 'Reading the models' })).toBeInTheDocument()
    expect(screen.queryByRole('menuitemradio', { name: 'Old Opus' })).toBeNull()
    resolveNew(create(CheckModelsResponseSchema, { kinds: [create(KindModelsSchema, { kind: 'agy', listed: [create(ModelFamilyEntrySchema, { family: 'new-sonnet' })] })] }))
    await act(async () => {
      await Promise.resolve()
    })
    expect(screen.queryByRole('menuitem', { name: 'Reading the models' })).toBeNull()
    expect(screen.getByRole('menuitemradio', { name: 'New Sonnet' })).toBeInTheDocument()
    expect(screen.queryByRole('menuitemradio', { name: 'Old Opus' })).toBeNull()
  })

  it('asks the host for its models again when the first answer failed', async () => {
    const { host, a, wrap, client } = control()
    client.checkModels.mockRejectedValueOnce(new Error('[unavailable] busy'))
    render(wrap(<ModelPicker host={host} agent={a} />))
    const chip = screen.getByRole('button', { name: /^Model: / })
    await userEvent.click(chip) // the hover's read fails; the click asks again
    expect(await screen.findByRole('menuitemradio', { name: 'Opus' })).toBeInTheDocument()
    expect(client.checkModels.mock.calls.length).toBeGreaterThanOrEqual(2)
  })

  it('lists the models the host\'s tiers try, with no read of the host\'s list needed (Claude\'s CLI lists none)', async () => {
    const { host, a, wrap, client } = control()
    client.checkModels.mockResolvedValue(create(CheckModelsResponseSchema, { kinds: [] }))
    host.store.setState({ settings: { 'tiers.claude.strong.model': create(SettingDescriptor, { key: 'tiers.claude.strong.model', value: fromJson(ValueSchema, ['opus', 'sonnet']) }) } })
    render(wrap(<ModelPicker host={host} agent={a} />))
    await userEvent.click(screen.getByRole('button', { name: /^Model: / }))
    expect(await screen.findByRole('menuitemradio', { name: 'Opus' })).toBeInTheDocument()
    expect(screen.getByRole('menuitemradio', { name: 'Sonnet' })).toHaveAttribute('aria-checked', 'true')
  })

  it('has no picker to use for a read-only device or a stopped agent', () => {
    const { host, a, wrap } = control()
    render(wrap(<ModelPicker host={host} agent={a} disabled />))
    expect(screen.getByRole('button', { name: /^Model: / })).toBeDisabled()
  })

  it('draws a mark for each known vendor and a letter badge for the rest', () => {
    render(<>
      <VendorIcon kind="agy" /><VendorIcon kind="opencode" /><VendorIcon kind="copilot" /><VendorIcon kind="codex" /><VendorIcon kind="zed" />
      <VendorIcon kind="claude" vendor={modelVendor('claude', 'kimi-k3.1-pro')} /><VendorIcon kind="claude" vendor={modelVendor('claude', 'glm-5.3')} />
    </>)
    expect(screen.getByRole('img', { name: 'Google Gemini' }).tagName.toLowerCase()).toBe('svg')
    expect(screen.getByRole('img', { name: 'OpenCode' }).tagName.toLowerCase()).toBe('svg')
    expect(screen.getByRole('img', { name: 'GitHub Copilot' }).tagName.toLowerCase()).toBe('svg')
    expect(screen.getByRole('img', { name: 'OpenAI' })).toHaveTextContent('O')
    expect(screen.getByRole('img', { name: 'zed' })).toHaveTextContent('Z')
    // A model chip on a Kimi or GLM model draws that provider's mark.
    expect(screen.getByRole('img', { name: 'Moonshot AI' }).tagName.toLowerCase()).toBe('svg')
    expect(screen.getByRole('img', { name: 'Z.ai' }).tagName.toLowerCase()).toBe('svg')
    // Each in its vendor's brand colour (a theme token), an unknown CLI in the muted text colour.
    expect(screen.getByRole('img', { name: 'Google Gemini' })).toHaveClass('text-vendor-gemini')
    expect(screen.getByRole('img', { name: 'OpenAI' })).toHaveClass('text-vendor-openai')
    expect(screen.getByRole('img', { name: 'zed' })).toHaveClass('text-muted-foreground')
  })
})
