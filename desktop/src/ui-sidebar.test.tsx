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
import { SettingSchema$ as SettingDescriptor, SettingSchemaSchema, AgentPhase, AgentRole, AgentSchema, AgentState, ReopenSchema, MessageSchema, MessageType, RunSchema, RunStatus, QueuedPromptSchema, UserNoticeSchema, ProfileSchema, type QueuedPrompt } from './gen/agentmesh/v1/types_pb'
import { fromJson } from '@bufbuild/protobuf'
import { ValueSchema } from '@bufbuild/protobuf/wkt'
import { createAppModel, type HostRuntime } from './model'
import { AgentWaitKind, AgentWaitSchema, AgyUsageRowSchema, GetAgentProgressResponseSchema, PlanItemSchema, PendingPermissionSchema, PermissionKind, WaitingKind, WaitingSchema } from './gen/agentmesh/v1/mesh_pb'
import { PromptOptionSchema, PromptQuestionSchema, ReadTranscriptResponseSchema, TranscriptEntrySchema, TranscriptKind } from './gen/agentmesh/v1/chat_pb'
import { ActorClass } from './gen/agentmesh/v1/actor_pb'
import { createHostStore } from './store'
import { AgentPullRequestsSchema, PullRequestSchema } from './gen/agentmesh/v1/pr_pb'
import { AgentCostSchema, GetCostResponseSchema, PlanCostSchema, RoleCostSchema } from './gen/agentmesh/v1/report_pb'
import { GetRunOverviewResponseSchema, ListBacklogResponseSchema, RunOverviewSchema, SetModeResponseSchema, SetReserveResponseSchema } from './gen/agentmesh/v1/mesh_pb'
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

describe('ProjectSidebar', () => {
  it('shows skeleton rows until the first snapshot, and the empty text for a host that is down', () => {
    const { host, wrap } = fixture({ kind: 'connecting' })
    host.store.setState({ synced: false, runs: {}, agents: {} })
    const { unmount } = render(wrap(<ProjectSidebar />))
    expect(screen.getByRole('status', { name: 'Loading the projects' })).toBeInTheDocument()
    unmount()
    host.store.setState({ conn: { kind: 'stopped', reason: 'auth', message: 'no' } })
    render(wrap(<ProjectSidebar />))
    expect(screen.queryByRole('status', { name: 'Loading the projects' })).toBeNull()
    expect(screen.getByText(/No projects yet/)).toBeInTheDocument()
  })

  it('shows a project with its run as the lead, the workers folded under it, and opens an agent on click', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState({ waiting: [create(WaitingSchema, { kind: WaitingKind.INPUT, runId: 'r1', agentId: 'w1', forUser: true })] })
    render(wrap(<ProjectSidebar />))
    const project = screen.getByRole('listitem', { name: 'app' })
    expect(within(project).getByLabelText('1 waiting on you')).toBeInTheDocument()
    const lead = within(project).getByRole('button', { name: 'ship it, lead app-lead' })
    expect(lead).toHaveTextContent('Idle, waiting for a message')
    // The workers are folded until the lead's chevron opens them.
    expect(within(project).queryByRole('button', { name: 'app-fix' })).toBeNull()
    await userEvent.click(within(project).getByRole('button', { name: 'Show the workers of ship it' }))
    const fix = within(project).getByRole('button', { name: 'app-fix' })
    expect(fix).toHaveTextContent('Needs you: Bash')
    expect(within(fix).getByText('Sonnet')).toBeInTheDocument()
    await userEvent.click(fix)
    expect(model.store.getState()).toMatchObject({ hostId: 'h1', agentId: 'w1' })
  })

  it('shows an idle lead whose worker works as waiting on it (an hourglass), not as paused', () => {
    const { host, wrap } = fixture()
    render(wrap(<ProjectSidebar />))
    const lead = within(screen.getByRole('listitem', { name: 'app' })).getByRole('button', { name: 'ship it, lead app-lead' })
    // The worker needs the user: the lead owes it nothing, so it is idle.
    expect(lead).toHaveTextContent('Idle, waiting for a message')
    expect(within(lead).getByLabelText('idle')).toBeInTheDocument()
    const w1 = host.store.getState().agents['w1']!
    act(() => host.store.setState({ agents: { ...host.store.getState().agents, w1: { ...w1, state: AgentState.WORKING } } }))
    expect(lead).toHaveTextContent('Waiting on 1 worker')
    expect(within(lead).getByLabelText('waiting on workers')).toBeInTheDocument()
    expect(within(lead).queryByLabelText('idle')).toBeNull()
    act(() => host.store.setState({ agents: { ...host.store.getState().agents, w1: { ...w1, state: AgentState.EXITED } } }))
    expect(lead).toHaveTextContent('Idle, waiting for a message')
    expect(within(lead).getByLabelText('idle')).toBeInTheDocument()
  })

  it('words an idle agent by what the host says it waits on, and redraws that row only', async () => {
    const { host, wrap } = fixture()
    render(wrap(<ProjectSidebar />))
    const project = screen.getByRole('listitem', { name: 'app' })
    const lead = within(project).getByRole('button', { name: 'ship it, lead app-lead' })
    expect(lead).toHaveTextContent('Idle, waiting for a message')
    act(() => host.store.setState({ agentWaits: { lead: create(AgentWaitSchema, { kind: AgentWaitKind.BACKGROUND, detail: 'make test' }) } }))
    expect(lead).toHaveTextContent('Waiting on its background job: make test')
    act(() => host.store.setState({ agentWaits: { lead: create(AgentWaitSchema, { kind: AgentWaitKind.DECLARED, detail: 'for the build', until: timestampFromMs(Date.now() + 3_600_000) }) } }))
    expect(lead).toHaveTextContent(/Waiting: for the build, until /)
  })

  it("puts an agent's about on its row and a lead's headline under it, the name in the tooltip, and opens its chat", async () => {
    const { host, wrap, model } = fixture()
    host.store.setState({
      runs: { r1: create(RunSchema, { id: 'r1', title: 'ship it', status: RunStatus.OPEN, headline: 'Waiting on the review' }) },
      agents: {
        lead: agent('lead', { role: AgentRole.ROOT, name: 'app-lead', about: 'Ship the app' }),
        w1: agent('w1', { role: AgentRole.WORKER, name: 'app-fix', parentId: 'lead', about: 'Fix the parser' }),
      },
    })
    render(wrap(<ProjectSidebar />))
    const lead = screen.getByRole('button', { name: 'ship it, lead app-lead' })
    expect(lead).toHaveTextContent('Ship the app')
    expect(lead).toHaveTextContent('Waiting on the review')
    expect(lead).toHaveAttribute('title', 'app-lead — Ship the app')
    await userEvent.click(lead)
    expect(model.store.getState()).toMatchObject({ hostId: 'h1', agentId: 'lead', tab: 'chat' })
  })

  it('keeps exited agents out of a run\'s tree, in one quiet "Ended" fold that still reaches them, and lists a retired one nowhere', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState((s) => ({ agents: { ...s.agents, old: agent('old', { name: 'app-old', role: AgentRole.WORKER, parentId: 'lead', state: AgentState.RETIRED }), lost: agent('lost', { name: 'app-lost', role: AgentRole.WORKER, parentId: 'lead', state: AgentState.EXITED }) } }))
    render(wrap(<ProjectSidebar />))
    const project = screen.getByRole('listitem', { name: 'app' })
    await userEvent.click(within(project).getByRole('button', { name: 'Show the workers of ship it' }))
    expect(within(project).getByRole('button', { name: 'app-fix' })).toBeInTheDocument()
    expect(within(project).queryByRole('button', { name: 'app-lost' })).toBeNull()
    const fold = within(project).getByRole('button', { name: /Ended\s*1/ })
    expect(fold).toHaveAttribute('aria-expanded', 'false')
    await userEvent.click(fold)
    // A retired agent is hidden (the palette resumes it), not even in the fold.
    expect(within(project).queryByRole('button', { name: 'app-old' })).toBeNull()
    const lost = within(project).getByRole('button', { name: 'app-lost' })
    await userEvent.click(lost)
    expect(model.store.getState()).toMatchObject({ hostId: 'h1', agentId: 'lost' })
    // The open agent is in the fold: it stays open for it, and a click on the header still folds it.
    expect(within(project).getByRole('button', { name: /Ended\s*1/ })).toHaveAttribute('aria-expanded', 'true')
    await userEvent.click(within(project).getByRole('button', { name: /Ended\s*1/ }))
    expect(within(project).getByRole('button', { name: /Ended\s*1/ })).toHaveAttribute('aria-expanded', 'false')
  })

  it('folds reviewers and askers into a chip on their worker, and tags a worker in another repo', async () => {
    const { host, wrap } = fixture()
    host.store.setState((s) => ({
      agents: {
        ...s.agents,
        r1: agent('r1', { role: AgentRole.REVIEWER, name: 'rev-1', parentId: 'w1' }),
        r2: agent('r2', { role: AgentRole.REVIEWER, name: 'rev-2', parentId: 'w1' }),
        w2: agent('w2', { role: AgentRole.WORKER, name: 'web-docs', repo: '/p/web', parentId: 'lead' }),
      },
    }))
    render(wrap(<ProjectSidebar />))
    await userEvent.click(screen.getByRole('button', { name: 'Show the workers of ship it' }))
    expect(screen.queryByRole('button', { name: 'rev-1' })).toBeNull()
    expect(within(screen.getByRole('button', { name: 'app-fix' })).getByText('2 reviews')).toBeInTheDocument()
    expect(within(screen.getByRole('button', { name: 'web-docs' })).getByText('web')).toBeInTheDocument()
    // The other repo lists the run under "Also working here", folded.
    const web = screen.getByRole('listitem', { name: 'web' })
    expect(within(web).getByRole('button', { name: /Also working here/ })).toHaveAttribute('aria-expanded', 'false')
  })

  it('folds closed runs under Earlier and names the CLI in a chip when its vendor has no mark', async () => {
    const { host, wrap } = fixture()
    host.store.setState((s) => ({
      runs: { ...s.runs, r2: create(RunSchema, { id: 'r2', title: 'old work', status: RunStatus.CLOSED }) },
      agents: { ...s.agents, o: agent('o', { role: AgentRole.ROOT, name: 'old-lead', runId: 'r2', kind: 'zed' }) },
    }))
    render(wrap(<ProjectSidebar />))
    expect(screen.queryByRole('button', { name: 'old work, lead old-lead' })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: /Earlier/ }))
    expect(within(screen.getByRole('button', { name: 'old work, lead old-lead' })).getByText('zed default')).toBeInTheDocument()
  })

  it('offers the project menu by right click: pin, remove from the sidebar and back', async () => {
    const { wrap, model } = fixture()
    render(wrap(<ProjectSidebar />))
    fireEvent.contextMenu(screen.getByRole('button', { name: 'app' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Pin' }))
    expect(model.store.getState().pins).toEqual({ h1: ['/p/app'] })
    // A project with something waiting on the user stays even when removed: take the wait away first.
    model.store.getState().hosts[0]!.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.IDLE, needsInput: 0 } } }))
    fireEvent.contextMenu(screen.getByRole('button', { name: 'app' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Remove from the sidebar' }))
    await waitFor(() => expect(screen.queryByRole('listitem', { name: 'app' })).toBeNull())
    await userEvent.click(screen.getByRole('button', { name: /Removed from the sidebar/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Show' }))
    expect(screen.getByRole('listitem', { name: 'app' })).toBeInTheDocument()
  })

  it('copies from a row\'s menu and says so in a toast, or says it could not', async () => {
    const writeText = vi.fn(async () => {})
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true, writable: true })
    const { wrap } = fixture()
    render(wrap(<><ProjectSidebar /><Notices /></>))
    fireEvent.contextMenu(screen.getByRole('button', { name: 'app' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Copy path' }))
    expect(writeText).toHaveBeenCalledWith('/p/app')
    expect(await within(screen.getByRole('region', { name: 'Notices' })).findByText('Copied the path')).toBeInTheDocument()
    // Refused (the window lost the focus, or no permission): the toast says so, nothing claims it copied.
    writeText.mockRejectedValueOnce(new DOMException('Write permission denied.', 'NotAllowedError'))
    fireEvent.contextMenu(screen.getByRole('button', { name: 'app' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Copy path' }))
    expect(await within(screen.getByRole('region', { name: 'Notices' })).findByText("Couldn't copy the path")).toBeInTheDocument()
  })

  it('renames a run from its menu, and stops an agent only after a confirmation', async () => {
    const { wrap, client } = fixture()
    ;(client as unknown as { renameRun: unknown }).renameRun = vi.fn(async () => ({}))
    render(wrap(<ProjectSidebar />))
    await userEvent.click(screen.getByRole('button', { name: 'Menu of ship it' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /Rename/ }))
    const field = screen.getByRole('textbox', { name: 'Run title' })
    await userEvent.clear(field)
    await userEvent.type(field, 'ship it now{Enter}')
    await waitFor(() => expect((client as unknown as { renameRun: ReturnType<typeof vi.fn> }).renameRun).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r1', title: 'ship it now' })))
    await userEvent.click(screen.getByRole('button', { name: 'Menu of ship it' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Shut down' }))
    expect(client.stopAgent).not.toHaveBeenCalled()
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Shut down' }))
    await waitFor(() => expect(client.stopAgent).toHaveBeenCalledTimes(1))
  })

  it('stops a whole run from its menu, after a confirmation', async () => {
    const { client, wrap } = fixture()
    ;(client as unknown as { stopRun: unknown }).stopRun = vi.fn(async () => ({}))
    const stopRunMock = (client as unknown as { stopRun: ReturnType<typeof vi.fn> }).stopRun
    render(wrap(<ProjectSidebar />))
    await userEvent.click(screen.getByRole('button', { name: 'Menu of ship it' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Stop run…' }))
    expect(stopRunMock).not.toHaveBeenCalled()
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Stop the run' }))
    await waitFor(() => expect(stopRunMock).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r1' })))
  })

  it('opens Usage and cost from the run\'s "Quota reserve…", absent for a read-only device and off for a closed run', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState({ daemon: { capabilities: [], actor: { class: ActorClass.READ_ONLY_DEVICE } } as never })
    const readOnly = render(wrap(<ProjectSidebar />))
    await userEvent.click(screen.getByRole('button', { name: 'Menu of ship it' }))
    await screen.findByRole('menuitem', { name: 'Copy run id' })
    expect(screen.queryByRole('menuitem', { name: 'Quota reserve…' })).toBeNull()
    readOnly.unmount()
    host.store.setState({ daemon: { capabilities: [], actor: { class: ActorClass.DEVICE } } as never })
    const live = render(wrap(<ProjectSidebar />))
    await userEvent.click(screen.getByRole('button', { name: 'Menu of ship it' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Quota reserve…' }))
    expect(model.store.getState().usageOpen).toBe(true)
    live.unmount()
    // A closed run (nothing alive in it) is under Earlier: the entry is shown and off.
    act(() => host.store.setState((s) => ({
      runs: { r1: create(RunSchema, { id: 'r1', title: 'ship it', status: RunStatus.CLOSED }) },
      agents: Object.fromEntries(Object.entries(s.agents).map(([id, a]) => [id, { ...a, state: AgentState.EXITED }])),
    })))
    render(wrap(<ProjectSidebar />))
    await userEvent.click(await screen.findByRole('button', { name: /Earlier/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Menu of ship it' }))
    expect(await screen.findByRole('menuitem', { name: 'Quota reserve…' })).toHaveAttribute('aria-disabled', 'true')
  })

  it('deletes an ended run from its menu after a confirmation, only where the host can, and says what stayed on disk', async () => {
    const { host, client, wrap } = fixture()
    const deleteRun = vi.fn(async (_req: unknown) => ({ worktrees: [{ worktree: '/w/fix', worktreeRemoved: false, branch: 'mesh/r1/fix', branchKept: true, reason: 'uncommitted changes: the worktree and its branch stay' }, { worktree: '/w/lead', worktreeRemoved: true, branch: 'mesh/r1/lead', branchKept: false }] }))
    Object.assign(client, { deleteRun })
    // A host from before DeleteRun has no entry.
    const before = render(wrap(<><ProjectSidebar /><Notices /></>))
    await userEvent.click(screen.getByRole('button', { name: 'Menu of ship it' }))
    expect(screen.queryByRole('menuitem', { name: 'Delete…' })).toBeNull()
    await userEvent.keyboard('{Escape}')
    before.unmount()
    host.store.setState({ daemon: { capabilities: ['delete_run'] } as never })
    render(wrap(<><ProjectSidebar /><Notices /></>))
    // Live: shown, not offered.
    await userEvent.click(screen.getByRole('button', { name: 'Menu of ship it' }))
    expect(await screen.findByRole('menuitem', { name: 'Delete…' })).toHaveAttribute('aria-disabled', 'true')
    await userEvent.keyboard('{Escape}')
    // Ended: confirmed, then called.
    act(() => host.store.setState((s) => ({ agents: Object.fromEntries(Object.entries(s.agents).map(([id, a]) => [id, { ...a, state: AgentState.EXITED }])) })))
    await userEvent.click(await screen.findByRole('button', { name: /Earlier/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Menu of ship it' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Delete…' }))
    expect(deleteRun).not.toHaveBeenCalled()
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('removed from the host for good')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete the run' }))
    await waitFor(() => expect(deleteRun).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r1' })))
    expect(await screen.findByText(/Kept on disk, with its work: \/w\/fix: uncommitted changes/)).toBeInTheDocument()
  })

  it("deletes every ended run of a project from the project's menu, and a refusal shows in the dialog", async () => {
    const { host, client, wrap } = fixture()
    const deleteRun = vi.fn(async (_req: unknown) => ({ worktrees: [] }))
    Object.assign(client, { deleteRun })
    host.store.setState({
      daemon: { capabilities: ['delete_run'] } as never,
      runs: { r1: create(RunSchema, { id: 'r1', title: 'ship it', status: RunStatus.CLOSED }), r2: create(RunSchema, { id: 'r2', title: 'old', status: RunStatus.OPEN }) },
      agents: {
        lead: agent('lead', { role: AgentRole.ROOT, name: 'app-lead', state: AgentState.EXITED }),
        old: agent('old', { role: AgentRole.ROOT, name: 'app-old', runId: 'r2', state: AgentState.EXITED }),
      },
    })
    render(wrap(<ProjectSidebar />))
    fireEvent.contextMenu(screen.getByRole('button', { name: 'app' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Delete 2 ended runs…' }))
    deleteRun.mockRejectedValueOnce(new ConnectError('old is still running: stop the run first', Code.FailedPrecondition))
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete the runs' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('stop the run first')
    // A run the first try deleted is gone from the host by now: not an error the second time.
    deleteRun.mockRejectedValueOnce(new ConnectError('no run', Code.NotFound))
    deleteRun.mockResolvedValue({ worktrees: [] })
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Delete the runs' }))
    await waitFor(() => expect(deleteRun).toHaveBeenCalledTimes(4))
    // The first try went on past the refusal to the other run, and the second asked for both again.
    expect(deleteRun.mock.calls.map((c) => (c[0] as { runId: string }).runId).sort()).toEqual(['r1', 'r1', 'r2', 'r2'])
  })

  it('offers Archive only for an agent the host would archive: a worker with a worktree, not the lead', async () => {
    const { host, wrap } = fixture()
    host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, worktree: '/w/fix' } } }))
    render(wrap(<ProjectSidebar />))
    await userEvent.click(screen.getByRole('button', { name: 'Menu of ship it' }))
    expect((await screen.findAllByRole('menuitem')).map((m) => m.textContent)).not.toContain('Archive…')
    await userEvent.keyboard('{Escape}')
    await userEvent.click(screen.getByRole('button', { name: 'Show the workers of ship it' }))
    await userEvent.click(screen.getByRole('button', { name: 'Menu of app-fix' }))
    expect((await screen.findAllByRole('menuitem')).map((m) => m.textContent)).toContain('Archive…')
  })

  it('unfolds Earlier to rename a closed run, and drops a rename that has no row to edit on', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState((s) => ({
      runs: { ...s.runs, r2: create(RunSchema, { id: 'r2', title: 'old work', status: RunStatus.CLOSED }), r3: create(RunSchema, { id: 'r3', title: 'elsewhere', status: RunStatus.OPEN }) },
      agents: { ...s.agents, o: agent('o', { role: AgentRole.ROOT, name: 'old-lead', runId: 'r2' }), x: agent('x', { role: AgentRole.ROOT, name: 'web-lead', runId: 'r3', repo: '/p/web' }) },
    }))
    render(wrap(<ProjectSidebar />))
    act(() => model.renameRun({ hostId: 'h1', runId: 'r2' }))
    expect(await screen.findByRole('textbox', { name: 'Run title' })).toHaveValue('old work')
    await userEvent.keyboard('{Escape}')
    // A project taken off the sidebar has no row for its run: the rename is dropped, not left to pop up later.
    act(() => model.toggleHidden('h1', '/p/web', true))
    act(() => model.renameRun({ hostId: 'h1', runId: 'r3' }))
    await waitFor(() => expect(model.store.getState().renaming).toBeUndefined())
  })

  it('keeps a hidden project that came back hidden when its menu says so, and shows it again by Keep', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState({ waiting: [create(WaitingSchema, { kind: WaitingKind.INPUT, runId: 'r1', agentId: 'w1', forUser: true })] })
    model.toggleHidden('h1', '/p/app', true)
    model.toggleHidden('h1', '/p/app', true)
    expect(model.store.getState().hidden).toEqual({ h1: ['/p/app'] })
    render(wrap(<ProjectSidebar />))
    // Back while app-fix waits on the user; its menu puts it back for good rather than flipping the mark.
    fireEvent.contextMenu(screen.getByRole('button', { name: 'app' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Keep in the sidebar' }))
    expect(model.store.getState().hidden).toEqual({})
  })

  it('steps the agent rows with Alt+Down past the copies under "Also working here"', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState((s) => ({ agents: { ...s.agents, w2: agent('w2', { role: AgentRole.WORKER, name: 'web-docs', repo: '/p/web', parentId: 'lead' }) } }))
    // Pinned, web comes first: its copy of the open lead's row is above the lead's own.
    model.togglePin('h1', '/p/web')
    render(wrap(<ProjectSidebar />))
    await userEvent.click(within(screen.getByRole('listitem', { name: 'web' })).getByRole('button', { name: /Also working here/ }))
    await userEvent.click(within(screen.getByRole('listitem', { name: 'app' })).getByRole('button', { name: 'Show the workers of ship it' }))
    act(() => model.selectAgent('h1', 'lead'))
    act(() => stepSidebar(1))
    expect(model.store.getState().agentId).toBe('w1')
    act(() => stepSidebar(1))
    expect(model.store.getState().agentId).toBe('w2')
    act(() => stepSidebar(-1))
    expect(model.store.getState().agentId).toBe('w1')
  })

  it('opens a project\'s settings on its host without moving the open agent to another host', () => {
    const { model } = fixture()
    model.selectAgent('h1', 'w1')
    model.openProjectSettings({ hostId: 'h2', repo: '/p/web' })
    expect(model.store.getState()).toMatchObject({ hostId: 'h1', agentId: 'w1' })
  })

  it('folds to icons and back', async () => {
    const { wrap, model } = fixture()
    render(wrap(<ProjectSidebar />))
    await userEvent.click(screen.getByRole('button', { name: 'Fold the sidebar' }))
    expect(model.store.getState().sidebarCollapsed).toBe(true)
    expect(screen.getByRole('button', { name: 'app' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Show the sidebar' }))
    expect(model.store.getState().sidebarCollapsed).toBe(false)
  })
})

describe('AgentPanel', () => {
  // The agent's menu is on its tab now: the tab bar shows with the agent open.
  const OpenW1 = () => {
    const app = useApp()
    useEffect(() => app.selectAgent('h1', 'w1'), [app])
    return null
  }
  const panel = (wrap: (n: React.ReactNode) => React.ReactElement) => render(wrap(<><OpenW1 /><TabBar /><AgentPanel host={fixtureHost!} agentId="w1" /><SendMessageDialog /></>))
  let fixtureHost: HostRuntime | undefined
  async function openSend() {
    await userEvent.click(screen.getByRole('button', { name: 'Menu of app-fix' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Send a message…' }))
    return screen.findByRole('dialog', { name: 'Message app-fix' })
  }

  it('messages the agent from its menu, with a mutation id and an expiry, and closes the dialog', async () => {
    const { host, wrap, client } = fixture()
    fixtureHost = host
    panel(wrap)
    const dialog = await openSend()
    await userEvent.type(within(dialog).getByLabelText('Message', { exact: true }), 'look at the typo')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(client.sendMessage).toHaveBeenCalledTimes(1))
    const req = (client.sendMessage.mock.calls[0] as unknown as [{ to: string; type: MessageType; body: string; meta: { mutationId: string; expiresAt: unknown } }])[0]
    expect(req).toMatchObject({ to: 'w1', type: MessageType.TASK, body: 'look at the typo' })
    expect(req.meta.mutationId).toMatch(/^[0-9a-f-]{36}$/)
    expect(req.meta.expiresAt).toBeTruthy()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('sends a task with a plan first: back to planning, on the tier chosen or the one it planned on', async () => {
    const { host, wrap, client } = fixture()
    fixtureHost = host
    panel(wrap)
    const dialog = await openSend()
    expect(within(dialog).queryByRole('combobox', { name: 'Planning tier' })).toBeNull()
    await userEvent.type(within(dialog).getByLabelText('Message', { exact: true }), 'should we rewrite it?')
    await userEvent.click(within(dialog).getByRole('checkbox', { name: 'Plan first' }))
    await userEvent.click(within(dialog).getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(client.sendMessage).toHaveBeenCalledTimes(1))
    expect(client.sendMessage.mock.calls[0]?.[0]).toMatchObject({ to: 'w1', type: MessageType.TASK, plan: true, tier: '' })
    // A tier named, and an info is never a re-plan even with the box ticked.
    client.sendMessage.mockClear()
    const again = await openSend()
    await userEvent.type(within(again).getByLabelText('Message', { exact: true }), 'think about options')
    await userEvent.click(within(again).getByRole('checkbox', { name: 'Plan first' }))
    expect(within(again).getAllByRole('option').map((o) => o.textContent)).toEqual(expect.arrayContaining(['light', 'mid', 'strong', 'top']))
    await userEvent.selectOptions(within(again).getByRole('combobox', { name: 'Planning tier' }), 'top')
    await userEvent.click(within(again).getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(client.sendMessage).toHaveBeenCalledTimes(1))
    expect(client.sendMessage.mock.calls[0]?.[0]).toMatchObject({ plan: true, tier: 'top' })
  })

  it("offers the host's own tiers for the agent's CLI as the planning tier", async () => {
    const { host, wrap } = fixture()
    fixtureHost = host
    host.store.setState({ settings: Object.fromEntries(['tiers.claude.light.model', 'tiers.claude.deep.effort'].map((k) => [k, {} as never])) })
    panel(wrap)
    const dialog = await openSend()
    await userEvent.click(within(dialog).getByRole('checkbox', { name: 'Plan first' }))
    const options = within(within(dialog).getByRole('combobox', { name: 'Planning tier' })).getAllByRole('option').map((o) => o.textContent)
    expect(options).toEqual(['The tier it planned on', 'light', 'deep'])
  })

  it("keeps the dialog open and says why when the host couldn't bring a stopped agent back", async () => {
    const { host, wrap, client } = fixture()
    fixtureHost = host
    client.sendMessage.mockResolvedValueOnce({ resumeError: 'the host is at its agent cap' } as never)
    panel(wrap)
    const dialog = await openSend()
    await userEvent.type(within(dialog).getByLabelText('Message', { exact: true }), 'come back')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Send' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent("Sent, but it couldn't be brought back: the host is at its agent cap")
    expect(screen.getByRole('dialog', { name: 'Message app-fix' })).toBeInTheDocument()
    // Stored already: nothing is left to send twice.
    expect(within(dialog).getByLabelText('Message', { exact: true })).toHaveValue('')
    expect(within(dialog).getByRole('button', { name: 'Send' })).toBeDisabled()
    expect(within(dialog).getByText('Close', { selector: 'button' })).toBeInTheDocument()
    expect(within(dialog).queryByText('Cancel', { selector: 'button' })).toBeNull()
  })

  it('sends once on a double submit, and stops once on a double click, after a confirmation', async () => {
    const { host, wrap, client } = fixture()
    fixtureHost = host
    let release!: () => void
    client.sendMessage.mockImplementationOnce(() => new Promise((r) => (release = () => r({}))))
    panel(wrap)
    const dialog = await openSend()
    const input = within(dialog).getByLabelText('Message', { exact: true })
    await userEvent.type(input, 'once')
    fireEvent.submit(input.closest('form')!)
    fireEvent.submit(input.closest('form')!)
    release()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(client.sendMessage).toHaveBeenCalledTimes(1)

    let releaseStop!: () => void
    client.stopAgent.mockImplementationOnce(() => new Promise((r) => (releaseStop = () => r({}))))
    await userEvent.click(screen.getByRole('button', { name: 'Menu of app-fix' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Shut down…' }))
    expect(client.stopAgent).not.toHaveBeenCalled()
    const confirm = await screen.findByRole('button', { name: 'Shut down app-fix' })
    fireEvent.click(confirm)
    fireEvent.click(confirm)
    releaseStop()
    await waitFor(() => expect(client.stopAgent).toHaveBeenCalledTimes(1))
    expect(client.stopAgent).toHaveBeenCalledWith(expect.objectContaining({ agent: 'w1' }))
  })

  it('shows a rejected message\'s reason in the dialog', async () => {
    const { host, wrap, client } = fixture()
    fixtureHost = host
    client.sendMessage.mockRejectedValueOnce(new Error('permission denied'))
    panel(wrap)
    const dialog = await openSend()
    await userEvent.type(within(dialog).getByLabelText('Message', { exact: true }), 'x')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Send' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('permission denied')
  })

  it('offers no stop for an agent that exited, and says why its chat takes no prompt', async () => {
    const { host, wrap } = fixture()
    fixtureHost = host
    host.store.setState((s) => ({ agents: { ...s.agents, w1: agent('w1', { name: 'app-fix', state: AgentState.EXITED, exitCode: 7 }) } }))
    panel(wrap)
    expect(screen.getByTestId('chat-status')).toHaveTextContent('Exited with code 7')
    await userEvent.click(screen.getByRole('button', { name: 'Menu of app-fix' }))
    expect(await screen.findByRole('menuitem', { name: 'Shut down…' })).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByRole('textbox', { name: 'Prompt' })).toBeDisabled()
  })
})

describe('AgentPanel with a terminal', () => {
  const withTerminal = () => {
    const f = fixture()
    f.host.store.setState((s) => ({
      agents: { ...s.agents, w1: { ...s.agents.w1!, terminalId: 't', sessionId: 's1' } },
      daemon: { capabilities: ['terminals'], actor: { class: ActorClass.DEVICE } } as never,
    }))
    return f
  }

  it('mounts the terminal when the CLI view is first shown, and keeps it mounted after', async () => {
    const { host, wrap } = withTerminal()
    // The Chat | CLI switch is the tab bar's, for the open agent.
    const Open = () => {
      const app = useApp()
      useEffect(() => app.selectAgent('h1', 'w1'), [app])
      return null
    }
    render(wrap(<><Open /><TabBar /><AgentPanel host={host} agentId="w1" /></>))
    await screen.findByRole('region', { name: 'Chat' })
    expect(screen.queryByTestId('terminal-view')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'CLI' }))
    expect(await screen.findByTestId('terminal-view')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Chat' }))
    // Going back to the chat keeps it (its scrollback is not thrown away): just hidden.
    expect(screen.getByTestId('terminal-view')).not.toBeVisible()
  })
})

describe('AgentPanel without a terminal', () => {
  it('shows the chat, with no terminal toggle', () => {
    const { host, wrap } = fixture()
    render(wrap(<AgentPanel host={host} agentId="w1" />))
    expect(screen.queryByRole('button', { name: 'Terminal' })).toBeNull()
    expect(screen.getByRole('region', { name: 'Chat' })).toBeVisible()
  })
})

describe('ConnectionBanner', () => {
  it('is silent while connected', () => {
    const { host, wrap } = fixture()
    render(wrap(<ConnectionBanner host={host} />))
    expect(screen.queryByRole('status')).toBeNull()
  })

  it('says what is wrong and retries on request', async () => {
    const { host, wrap, connection } = fixture({ kind: 'stopped', reason: 'auth', message: 'bad token' })
    render(wrap(<ConnectionBanner host={host} />))
    expect(screen.getByRole('status')).toHaveTextContent("bad token (the host didn't accept the app's token)")
    await userEvent.click(screen.getByRole('button', { name: 'Retry now' }))
    expect(connection.retryNow).toHaveBeenCalled()
  })

  it('shows the countdown of a reconnect', () => {
    const { host, wrap } = fixture({ kind: 'reconnecting', attempt: 2, retryAt: Date.now() + 4000, error: 'ECONNREFUSED' })
    render(wrap(<ConnectionBanner host={host} />))
    expect(screen.getByRole('status')).toHaveTextContent(/home is unreachable \(ECONNREFUSED\)\. Trying again in [34] s/)
  })
})

describe('App', () => {
  it('asks for a host when there is none, and adds one', async () => {
    const add = vi.fn(async () => ({ id: 'x', name: 'home', kind: 'state-dir' as const, target: '/s/state' }))
    const api = { hosts: { list: async () => [], add, remove: vi.fn(), fixed: false }, request: vi.fn(() => () => {}), links: noLinks, local: noLocal, shell: { notify: vi.fn(), setWaiting: vi.fn(), configure: vi.fn(), onNotificationClick: vi.fn(() => () => {}) } } as unknown as DesktopApi
    render(<App api={api} />)
    await manually()
    await userEvent.type(await screen.findByLabelText('Name'), 'home')
    fireEvent.change(screen.getByLabelText('State directory'), { target: { value: '/s/state' } })
    await userEvent.click(screen.getByRole('button', { name: 'Add host' }))
    expect(add).toHaveBeenCalledWith({ name: 'home', kind: 'state-dir', path: '/s/state' })
    expect(await screen.findByText(/^home, /)).toBeInTheDocument()
  })

  it('adds a host by pairing link, with the name this device gives itself', async () => {
    const add = vi.fn(async () => ({ id: 'x', name: 'Home', kind: 'paired' as const, target: '10.0.0.2:9443' }))
    const api = { hosts: { list: async () => [], add, remove: vi.fn(), fixed: false }, request: vi.fn(() => () => {}), links: noLinks, local: noLocal, shell: { notify: vi.fn(), setWaiting: vi.fn(), configure: vi.fn(), onNotificationClick: vi.fn(() => () => {}) } } as unknown as DesktopApi
    render(<App api={api} />)
    await manually()
    await userEvent.selectOptions(await screen.findByLabelText('How to reach it'), 'pair')
    // The host's own name is optional here, and there is no field for a pasted token.
    expect(screen.queryByLabelText(/token/i)).toBeNull()
    fireEvent.change(screen.getByLabelText('Pairing link'), { target: { value: ' agentmesh://pair?v=1&h=h_1 ' } })
    await userEvent.clear(screen.getByLabelText("This device's name"))
    await userEvent.type(screen.getByLabelText("This device's name"), 'Work laptop')
    await userEvent.click(screen.getByRole('button', { name: 'Add host' }))
    expect(add).toHaveBeenCalledWith({ name: '', kind: 'pair', link: 'agentmesh://pair?v=1&h=h_1', deviceName: 'Work laptop' })
    expect(await screen.findByText(/^Home, /)).toBeInTheDocument()
  })

  const OPENED = { link: 'agentmesh://pair?v=1&h=h_1&t=amp_one', hostName: 'Home server' }

  it('opened by a pairing link with no host yet, fills the form in and adds nothing until the user does', async () => {
    const add = vi.fn(async () => ({ id: 'x', name: 'Home server', kind: 'paired' as const, target: '10.0.0.2:9443' }))
    const api = { hosts: { list: async () => [], add, remove: vi.fn(), fixed: false }, request: vi.fn(() => () => {}), links: { take: async () => OPENED, onOpen: vi.fn(() => () => {}) }, local: noLocal, shell: { notify: vi.fn(), setWaiting: vi.fn(), configure: vi.fn(), onNotificationClick: vi.fn(() => () => {}) } } as unknown as DesktopApi
    render(<App api={api} />)
    expect(await screen.findByLabelText('Pairing link')).toHaveValue(OPENED.link)
    expect(screen.getByLabelText('Name')).toHaveValue('Home server')
    expect(screen.getByRole('note')).toHaveTextContent('opened by a pairing link for Home server')
    expect(add).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: 'Add host' }))
    expect(add).toHaveBeenCalledWith({ name: 'Home server', kind: 'pair', link: OPENED.link, deviceName: 'Desktop' })
  })

  it('opened by a pairing link while running, opens the add-a-host dialog filled in; closing it drops the link', async () => {
    let open!: (l: typeof OPENED) => void
    const host = { id: 'h', name: 'home', kind: 'state-dir' as const, target: '/s' }
    const api = { hosts: { list: async () => [host], add: vi.fn(), remove: vi.fn(), fixed: false }, request: vi.fn(() => () => {}), openSocket: vi.fn(), links: { take: async () => undefined, onOpen: vi.fn((cb: typeof open) => ((open = cb), () => {})) }, shell: { notify: vi.fn(), setWaiting: vi.fn(), configure: vi.fn(), onNotificationClick: vi.fn(() => () => {}) } } as unknown as DesktopApi
    render(<App api={api} />)
    await screen.findByText(/^home, /)
    expect(screen.queryByRole('dialog')).toBeNull()
    act(() => open(OPENED))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByLabelText('Pairing link')).toHaveValue(OPENED.link)
    await userEvent.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await userEvent.click(screen.getByRole('button', { name: 'Hosts' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Connect a host…' }))
    const fresh = within(await screen.findByRole('dialog'))
    expect(fresh.queryByLabelText('Pairing link')).toBeNull() // a fresh form: a state dir, not the dropped link
    expect(fresh.getByLabelText('Name')).toHaveValue('')
  })

  it('ignores a link when the host list is fixed by the environment', async () => {
    const take = vi.fn(async () => OPENED)
    const host = { id: 'h', name: 'home', kind: 'state-dir' as const, target: '/s' }
    const api = { hosts: { list: async () => [host], add: vi.fn(), remove: vi.fn(), fixed: true }, request: vi.fn(() => () => {}), openSocket: vi.fn(), links: { take, onOpen: vi.fn(() => () => {}) }, shell: { notify: vi.fn(), setWaiting: vi.fn(), configure: vi.fn(), onNotificationClick: vi.fn(() => () => {}) } } as unknown as DesktopApi
    render(<App api={api} />)
    await screen.findByText(/^home, /)
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(take).not.toHaveBeenCalled() // the link stays where main keeps it: nothing here could use it
  })

  it('shows why a host was refused', async () => {
    const add = vi.fn(async () => {
      throw new Error("Error invoking remote method 'hosts:add': Error: the state dir must be an absolute path")
    })
    const api = { hosts: { list: async () => [], add, remove: vi.fn(), fixed: false }, request: vi.fn(), links: noLinks, local: noLocal, shell: { notify: vi.fn(), setWaiting: vi.fn(), configure: vi.fn(), onNotificationClick: vi.fn(() => () => {}) } } as unknown as DesktopApi
    render(<App api={api} />)
    await manually()
    await userEvent.type(await screen.findByLabelText('Name'), 'home')
    fireEvent.change(screen.getByLabelText('State directory'), { target: { value: 'rel' } })
    await userEvent.click(screen.getByRole('button', { name: 'Add host' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/^the state dir must be an absolute path$/)
  })
})

describe('tiersOf', () => {
  it('lists the tiers a host defines for a CLI, and the usual four before they are loaded', async () => {
    const { host } = fixture()
    host.store.setState({ settings: Object.fromEntries(['tiers.claude.light.model', 'tiers.claude.deep.effort', 'tiers.agy.fast.model'].map((k) => [k, {} as never])) })
    const { tiersOf } = await import('./components/spawn-dialogs')
    expect(tiersOf(host.store.getState().settings, 'claude')).toEqual(['light', 'deep'])
    expect(tiersOf({}, 'claude')).toEqual(['light', 'mid', 'strong', 'top'])
  })
})

describe('MessageCard', () => {
  it('shows a plan awaiting the user and approves it with an answer to its author', async () => {
    const { host, wrap, client } = fixture()
    const plan = msg('p1', MessageType.PLAN, 'w1', 'lead', 1000, '# The plan\n\n- change a\n- change b')
    putMessages(host, plan)
    waitOn(host, plan)
    render(wrap(<Cards host={host} agentId="w1" />))
    const card = screen.getByRole('article', { name: 'Plan from w1' })
    expect(within(card).getByRole('heading', { name: 'The plan' })).toBeInTheDocument()
    expect(within(card).getAllByRole('listitem')).toHaveLength(2)
    expect(card).toHaveTextContent('waiting for you')
    await userEvent.click(within(card).getByRole('button', { name: 'Approve' }))
    await waitFor(() => expect(client.sendMessage).toHaveBeenCalledTimes(1))
    expect(client.sendMessage.mock.calls[0]![0]).toMatchObject({ to: 'w1', type: MessageType.ANSWER, body: 'approved' })
    // The answer arrives as an event, the host is asked again and says nothing waits: the item closes by itself.
    putMessages(host, msg('a1', MessageType.ANSWER, 'lead', 'w1', 2000, 'approved'))
    host.store.setState({ waiting: [] })
    await waitFor(() => expect(screen.queryByRole('form', { name: 'Answer the plan' })).toBeNull())
    expect(screen.getByRole('article', { name: 'Plan from w1' })).not.toHaveTextContent('waiting for you')
  })

  it('asks for changes only with some text, and answers a question', async () => {
    const { host, wrap, client } = fixture()
    const p1 = msg('p1', MessageType.PLAN, 'w1', 'lead', 1000)
    const q1 = msg('q1', MessageType.QUESTION, 'w1', 'lead', 1500, 'Which branch?')
    putMessages(host, p1, q1)
    waitOn(host, p1, q1)
    render(wrap(<Cards host={host} agentId="w1" />))
    const plan = screen.getByRole('form', { name: 'Answer the plan' })
    expect(within(plan).getByRole('button', { name: 'Request changes' })).toBeDisabled()
    await userEvent.type(within(plan).getByLabelText('Changes to ask for'), 'split it in two')
    await userEvent.click(within(plan).getByRole('button', { name: 'Request changes' }))
    await waitFor(() => expect(client.sendMessage).toHaveBeenCalledTimes(1))
    expect(client.sendMessage.mock.calls[0]![0]).toMatchObject({ to: 'w1', type: MessageType.ANSWER, body: 'split it in two' })

    const q = screen.getByRole('form', { name: 'Answer the question' })
    expect(within(q).queryByRole('button', { name: 'Approve' })).toBeNull()
    await userEvent.type(within(q).getByLabelText('Your answer'), 'main')
    await userEvent.click(within(q).getByRole('button', { name: 'Send answer' }))
    await waitFor(() => expect(client.sendMessage).toHaveBeenCalledTimes(2))
    expect(client.sendMessage.mock.calls[1]![0]).toMatchObject({ to: 'w1', body: 'main' })
  })

  it('does not approve over text typed for changes', async () => {
    const { host, wrap, client } = fixture()
    const p1 = msg('p1', MessageType.PLAN, 'w1', 'lead', 1000)
    putMessages(host, p1)
    waitOn(host, p1)
    render(wrap(<Cards host={host} agentId="w1" />))
    await userEvent.type(screen.getByLabelText('Changes to ask for'), 'also add tests')
    expect(screen.getByRole('button', { name: 'Approve' })).toBeDisabled()
    expect(client.sendMessage).not.toHaveBeenCalled()
  })

  it('answers once on a double click, and shows a rejection', async () => {
    const { host, wrap, client } = fixture()
    const p1 = msg('p1', MessageType.PLAN, 'w1', 'lead', 1000)
    putMessages(host, p1)
    waitOn(host, p1)
    let release!: () => void
    client.sendMessage.mockImplementationOnce(() => new Promise((r) => (release = () => r({}))))
    render(wrap(<Cards host={host} agentId="w1" />))
    const approve = screen.getByRole('button', { name: 'Approve' })
    fireEvent.click(approve)
    fireEvent.click(approve)
    release()
    await waitFor(() => expect(approve).not.toBeDisabled())
    expect(client.sendMessage).toHaveBeenCalledTimes(1)
    client.sendMessage.mockRejectedValueOnce(new Error('permission denied'))
    await userEvent.click(approve)
    expect(await screen.findByRole('alert')).toHaveTextContent('permission denied')
  })

  it("marks the plan an OpenView named, expanded and in view, and the mark goes after a few seconds", async () => {
    const { host, wrap, model } = fixture()
    putMessages(host, msg('p1', MessageType.PLAN, 'w1', 'lead', 1000), msg('p2', MessageType.PLAN, 'w1', 'lead', 2000, 'x'.repeat(2000)))
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      render(wrap(<Cards host={host} agentId="w1" />))
      // The card was shown, collapsed, before the request came: the request expands it too.
      expect(within(screen.getAllByRole('article')[1]!).getByRole('button', { name: /Show all/ })).toBeInTheDocument()
      act(() => model.store.setState({ focusMessage: { hostId: host.info.id, id: 'p2' } }))
      const [first, second] = screen.getAllByRole('article')
      expect(first).not.toHaveAttribute('aria-current')
      expect(second).toHaveAttribute('aria-current', 'true')
      expect(within(second!).getByRole('button', { name: /Show less/ })).toBeInTheDocument()
      await act(async () => { await vi.advanceTimersByTimeAsync(3100) })
      expect(model.store.getState().focusMessage).toBeUndefined()
      expect(screen.getAllByRole('article')[1]).not.toHaveAttribute('aria-current')
    } finally {
      vi.useRealTimers()
    }
  })

  it('draws only a preview of a collapsed long card, and the rest on Show all', async () => {
    const { host, wrap } = fixture()
    const body = `START ${'a '.repeat(900)}THE-END`
    putMessages(host, msg('d1', MessageType.DONE, 'w1', 'lead', 1000, body))
    render(wrap(<Cards host={host} agentId="w1" />))
    const card = screen.getByRole('article', { name: 'Report from w1' })
    expect(card).toHaveTextContent('START')
    expect(card).not.toHaveTextContent('THE-END')
    await userEvent.click(within(card).getByRole('button', { name: /Show all/ }))
    expect(card).toHaveTextContent('THE-END')
  })

  it('shows reports and failures without a form, a long one collapsed', async () => {
    const { host, wrap } = fixture()
    putMessages(host, msg('d1', MessageType.DONE, 'w1', 'lead', 1000, 'All **done**.'), msg('f1', MessageType.FAILED, 'w1', 'lead', 2000, 'x'.repeat(2000)))
    render(wrap(<Cards host={host} agentId="w1" />))
    expect(screen.getByRole('article', { name: 'Report from w1' })).toHaveTextContent('All done.')
    expect(screen.queryByRole('form')).toBeNull()
    const failed = screen.getByRole('article', { name: 'Failed from w1' })
    await userEvent.click(within(failed).getByRole('button', { name: /Show all/ }))
    expect(within(failed).getByRole('button', { name: /Show less/ })).toBeInTheDocument()
  })

})

describe('Markdown in messages', () => {
  it('opens web links in the browser through main, drops raw html and images, and ignores other schemes', async () => {
    const openExternal = vi.fn()
    ;(window as unknown as { desktop: unknown }).desktop = { openExternal }
    const { host, wrap } = fixture()
    putMessages(host, msg('d1', MessageType.DONE, 'w1', 'lead', 1000, 'See [docs](https://example.com/a) and [bad](javascript:alert(1)).\n\n<script>window.x=1</script><details><summary>x</summary>secret</details><img src="https://evil.example/x.png">![alt](https://evil.example/y.png)\n\n| a | b |\n|---|---|\n| 1 | 2 |'))
    const { container } = render(wrap(<Cards host={host} agentId="w1" />))
    await userEvent.click(screen.getByRole('link', { name: 'docs' }))
    expect(openExternal).toHaveBeenCalledWith('https://example.com/a')
    const bad = screen.queryByRole('link', { name: 'bad' })
    if (bad) await userEvent.click(bad)
    expect(openExternal).toHaveBeenCalledTimes(1)
    expect(container.querySelector('script')).toBeNull()
    expect(container.querySelector('img')).toBeNull()
    expect(container.querySelector('details')).toBeNull()
    // Dropped, not escaped into the page as text.
    expect(container.textContent).not.toMatch(/<script|<details|secret|<img/)
    expect(screen.getByRole('table')).toBeInTheDocument()
  })

  it("keeps a prompt's line breaks, and joins a reply's lines as markdown does", () => {
    const { container: prompt } = render(<Markdown breaks>{'step 1: build\nstep 2: test'}</Markdown>)
    expect(prompt.querySelectorAll('br')).toHaveLength(1)
    const { container: reply } = render(<Markdown>{'one\ntwo'}</Markdown>)
    expect(reply.querySelector('br')).toBeNull()
    const { container: inline } = render(<Markdown>{'a <b>bold</b> word <!-- note -->'}</Markdown>)
    expect(inline.textContent).toBe('a bold word ')
    // A placeholder in angle brackets is no HTML element: it stays, as text.
    const { container: words } = render(<Markdown>{'replace <name> in mesh spawn <repo>, a List<String>'}</Markdown>)
    expect(words.textContent).toBe('replace <name> in mesh spawn <repo>, a List<String>')
  })
})

describe('MarkdownField', () => {
  it('takes Ctrl+B by the physical key, on a layout that types another letter there', () => {
    function Field() {
      const [v, setV] = useState('')
      return <MarkdownField aria-label="Body" value={v} onValueChange={setV} />
    }
    render(<Field />)
    const field = screen.getByRole('textbox', { name: 'Body' }) as HTMLTextAreaElement
    field.focus()
    fireEvent.keyDown(field, { key: 'и', code: 'KeyB', ctrlKey: true })
    expect(field.value).toBe('****')
  })
})

describe('WaitingList', () => {
  it('lists what waits on the user and opens the agent on its messages (or terminal)', async () => {
    const { host, wrap, model } = fixture()
    const p1 = msg('p1', MessageType.PLAN, 'w1', 'lead', 1000)
    putMessages(host, p1)
    host.store.setState((s) => ({
      agents: { ...s.agents, w1: agent('w1', { role: AgentRole.WORKER, name: 'app-fix', parentId: 'lead', state: AgentState.IDLE }), w2: agent('w2', { role: AgentRole.WORKER, name: 'app-two', parentId: 'lead', state: AgentState.NEEDS_INPUT, needsInput: 1 }) },
      waiting: [create(WaitingSchema, { kind: WaitingKind.PLAN, runId: 'r1', agentId: 'w1', message: p1 }), create(WaitingSchema, { kind: WaitingKind.INPUT, runId: 'r1', agentId: 'w2' })],
    }))
    render(wrap(<WaitingList host={host} />))
    const list = screen.getByRole('region', { name: 'Waiting on you' })
    expect(list).toHaveTextContent('app-fix sent a plan')
    expect(list).toHaveTextContent('app-two needs you in its terminal')
    await userEvent.click(within(list).getByRole('button', { name: /app-fix/ }))
    expect(model.store.getState()).toMatchObject({ agentId: 'w1', tab: 'chat' })
    await userEvent.click(within(list).getByRole('button', { name: /app-two/ }))
    expect(model.store.getState()).toMatchObject({ agentId: 'w2', tab: 'terminal' })
  })

  it('is absent when nothing waits', () => {
    const { host, wrap } = fixture()
    host.store.setState((s) => ({ agents: { ...s.agents, w1: agent('w1', { role: AgentRole.WORKER, parentId: 'lead' }) } }))
    render(wrap(<WaitingList host={host} />))
    expect(screen.queryByRole('region', { name: 'Waiting on you' })).toBeNull()
  })
})

describe('Dock and TabBar', () => {
  it('shows the open project\'s tabs only, each project keeping its own, and starts a new lead in that project from the +', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState((s) => ({
      runs: { ...s.runs, r2: create(RunSchema, { id: 'r2', title: 'web', status: RunStatus.OPEN }) },
      agents: { ...s.agents, o1: agent('o1', { runId: 'r2', role: AgentRole.ROOT, repo: '/p/web', name: 'web-lead' }) },
    }))
    model.selectAgent('h1', 'o1')
    model.selectAgent('h1', 'w1')
    model.selectAgent('h1', 'lead')
    render(wrap(<TabBar />))
    const tabs = screen.getByRole('tablist', { name: 'Open agents' })
    expect(within(tabs).getAllByRole('tab').map((t) => t.textContent)).toEqual(['app-fix', 'app-lead'])
    act(() => model.selectAgent('h1', 'o1'))
    expect(within(tabs).getAllByRole('tab').map((t) => t.textContent)).toEqual(['web-lead'])
    await userEvent.click(screen.getByRole('button', { name: 'New in web' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'New lead' }))
    expect(Object.values(model.store.getState().drafts)).toEqual([expect.objectContaining({ hostId: 'h1', role: 'lead', repo: '/p/web' })])
  })

  it('shows the live leads with what they do until an agent is open, then that agent\'s tree; opens one as a tab and closes tabs', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState((s) => ({ agents: { ...s.agents, lead: { ...s.agents.lead!, state: AgentState.WORKING, stateDetail: 'Edit' } } }))
    render(wrap(<><TabBar /><Dock /></>))
    const dock = screen.getByRole('region', { name: 'Live dock' })
    expect(dock).toHaveTextContent('1 lead')
    expect(within(dock).getAllByRole('listitem')).toHaveLength(1)
    expect(screen.getByText('No agent open')).toBeInTheDocument()

    // The card: a short name with a crown on the lead, the stage word and what it does now, the model as a footnote (no pills).
    const card = within(dock).getByRole('listitem')
    expect(card).toHaveTextContent('Lead')
    expect(within(card).getByRole('img', { name: 'Lead' })).toBeInTheDocument()
    expect(card).toHaveTextContent('Building · Edit')
    await userEvent.click(within(dock).getByRole('button', { name: 'Open app-lead' }))
    expect(model.store.getState()).toMatchObject({ hostId: 'h1', agentId: 'lead', tabs: [{ agentId: 'lead' }] })
    const tabs = screen.getByRole('tablist', { name: 'Open agents' })
    expect(within(tabs).getByRole('tab', { name: /app-lead/ })).toHaveAttribute('aria-selected', 'true')
    // Now the dock is the lead's run: the one that needs the user first.
    expect(dock).toHaveTextContent('2 in this run')
    expect(dock).toHaveTextContent('1 need you')
    const tiles = within(dock).getAllByRole('listitem')
    expect(tiles[0]).toHaveTextContent('Fix')
    expect(tiles[0]).toHaveTextContent('Needs you')

    await userEvent.click(within(dock).getByRole('button', { name: 'Open app-fix' }))
    expect(within(tabs).getAllByRole('tab')).toHaveLength(2)
    await userEvent.click(within(tabs).getByRole('button', { name: 'Close app-fix' }))
    expect(model.store.getState()).toMatchObject({ agentId: 'lead', tabs: [{ agentId: 'lead' }] })
    // The closed tab comes back with Ctrl+Shift+T.
    model.reopenTab()
    expect(model.store.getState()).toMatchObject({ agentId: 'w1', tabs: [{ agentId: 'lead' }, { agentId: 'w1' }] })
  })

  it('puts a quiet dot on the tab of an agent that finished a turn while another tab was shown, until it is opened', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.WORKING } } }))
    model.selectAgent('h1', 'w1')
    model.selectAgent('h1', 'lead')
    render(wrap(<TabBar />))
    const tabs = screen.getByRole('tablist', { name: 'Open agents' })
    expect(within(tabs).queryByRole('img', { name: 'Finished a turn while you were away' })).toBeNull()
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.IDLE } } })))
    expect(await within(tabs).findByRole('img', { name: 'Finished a turn while you were away' })).toBeInTheDocument()
    // Looking at it clears the dot.
    await userEvent.click(within(tabs).getByRole('tab', { name: /app-fix/ }))
    await waitFor(() => expect(within(tabs).queryByRole('img', { name: 'Finished a turn while you were away' })).toBeNull())
    // The vendor's mark is beside the name and adds none to it.
    expect(within(tabs).getAllByRole('tab').map((t) => t.textContent)).toEqual(['app-fix', 'app-lead'])
  })

  it('counts a quiet long turn (unknown) as work for the finished dot, and gives none to a tab beside the main one', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.WORKING } } }))
    model.selectAgent('h1', 'w1')
    model.selectAgent('h1', 'lead')
    render(wrap(<TabBar />))
    const tabs = screen.getByRole('tablist', { name: 'Open agents' })
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.UNKNOWN } } })))
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.IDLE } } })))
    expect(await within(tabs).findByRole('img', { name: 'Finished a turn while you were away' })).toBeInTheDocument()
    // Shown in a split beside the main tab, it is on screen: no dot for its next turn.
    act(() => model.pinSplit('h1', 'w1'))
    await waitFor(() => expect(within(tabs).queryByRole('img', { name: 'Finished a turn while you were away' })).toBeNull())
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.WORKING } } })))
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.IDLE } } })))
    expect(within(tabs).queryByRole('img', { name: 'Finished a turn while you were away' })).toBeNull()
  })

  it('closes a tab with a middle click and moves one by dragging it onto another', () => {
    const { wrap, model } = fixture()
    model.selectAgent('h1', 'lead')
    model.selectAgent('h1', 'w1')
    render(wrap(<TabBar />))
    const tab = (name: RegExp) => screen.getByRole('tab', { name }).parentElement!
    fireEvent.dragStart(tab(/app-fix/), { dataTransfer: { setData: vi.fn(), effectAllowed: '' } })
    fireEvent.dragOver(tab(/app-lead/))
    fireEvent.drop(tab(/app-lead/))
    expect(model.store.getState().tabs.map((t) => t.agentId)).toEqual(['w1', 'lead'])
    fireEvent(tab(/app-lead/), new MouseEvent('auxclick', { bubbles: true, button: 1 }))
    expect(model.store.getState().tabs.map((t) => t.agentId)).toEqual(['w1'])
  })

  it('marks a new worker, hides a dismissed tile, and folds away', async () => {
    const { host, wrap, model } = fixture()
    model.selectAgent('h1', 'lead')
    model.store.setState({ newTiles: { 'h1/w1': Date.now() } })
    render(wrap(<Dock />))
    const dock = screen.getByRole('region', { name: 'Live dock' })
    expect(dock).toHaveTextContent('1 new')
    expect(within(screen.getByRole('listitem', { name: 'app-fix in the dock' })).getByText('new')).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: 'Dismiss app-fix from the dock' }))
    expect(screen.queryByRole('listitem', { name: 'app-fix in the dock' })).toBeNull()
    // It comes back when the agent's state changes.
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.WORKING } } })))
    expect(screen.getByRole('listitem', { name: 'app-fix in the dock' })).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: 'Hide the live dock' }))
    expect(screen.queryByRole('listitem', { name: /in the dock/ })).toBeNull()
    act(() => model.store.setState({ dockBadge: 2 }))
    expect(screen.getByRole('status')).toHaveTextContent('2 started')
    await userEvent.click(screen.getByRole('button', { name: 'Show the live dock' }))
    expect(model.store.getState().dockBadge).toBe(0)
  })
})
