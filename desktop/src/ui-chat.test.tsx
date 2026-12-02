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

describe('Project shells', () => {
  const shell = (id: string, o: { repo?: string; exited?: boolean } = {}) => create(ShellSchema, { id, repo: '/p/app', ...o })
  function shells(initial: ReturnType<typeof shell>[] = []) {
    const f = fixture()
    let live = initial
    Object.assign(f.client, {
      listShells: vi.fn(async () => create(ListShellsResponseSchema, { shells: live })),
      openShell: vi.fn(async (req: { repo: string }) => {
        const sh = shell('t1', { repo: req.repo })
        live = [...live, sh]
        return create(OpenShellResponseSchema, { shell: sh })
      }),
      closeShell: vi.fn(async (req: { id: string }) => {
        live = live.filter((x) => x.id !== req.id)
        return create(CloseShellResponseSchema)
      }),
    })
    f.model.selectAgent('h1', 'lead')
    return { ...f, client: f.client as unknown as Record<'openShell' | 'closeShell' | 'listShells' | 'startRun' | 'spawnAgent', ReturnType<typeof vi.fn>> }
  }

  it('offers a New agent only for the CLIs the host says it has installed', async () => {
    const { wrap, host } = shells()
    host.store.setState({ daemon: { capabilities: ['clis'], clis: ['claude'] } as never })
    render(wrap(<TabBar />))
    await userEvent.click(screen.getByRole('button', { name: 'New in app' }))
    expect((await screen.findAllByRole('menuitem')).map((m) => m.textContent)).toEqual(['New Claude agent', 'New lead', 'New terminal'])
  })

  it('offers New terminal from the +, starts a shell in the project, opens its tab, and keeps its tab across a restore', async () => {
    const { client, wrap, model } = shells()
    render(wrap(<TabBar />))
    await userEvent.click(screen.getByRole('button', { name: 'New in app' }))
    expect((await screen.findAllByRole('menuitem')).map((m) => m.textContent)).toEqual(['New Claude agent', 'New agy agent', 'New lead', 'New terminal'])
    await userEvent.click(screen.getByRole('menuitem', { name: 'New terminal' }))
    await waitFor(() => expect(model.store.getState().agentId).toBe('shell:t1'))
    expect(client.openShell).toHaveBeenCalledWith(expect.objectContaining({ repo: '/p/app' }))
    // It is a tab of the project's bar, beside the lead's.
    const tabs = screen.getByRole('tablist', { name: 'Open agents' })
    expect(within(tabs).getAllByRole('tab').map((t) => t.textContent)).toEqual(['app-lead', 'Terminal'])
    expect(model.store.getState().tabs).toContainEqual({ hostId: 'h1', agentId: 'shell:t1' })
  })

  it('opens a plain agent\'s draft from the +, and starts it on the first message: a run of its own and a root with no task, flagged plain, then the prompt; a refusal stops the run and keeps the draft', async () => {
    const { client, wrap, model } = shells()
    client.startRun.mockResolvedValue({ run: { id: 'r9' } })
    client.spawnAgent.mockResolvedValue({ agent: { id: 'a9', runId: 'r9', repo: '/p/app', name: 'agy', kind: 'agy', role: AgentRole.ROOT } })
    const stopRun = vi.fn(async () => ({}))
    const promptAgent = vi.fn(async () => ({}))
    Object.assign(client, { stopRun, promptAgent })
    render(wrap(<TabBar />))
    await userEvent.click(screen.getByRole('button', { name: 'New in app' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'New agy agent' }))
    // Opening it creates nothing on the host.
    expect(client.startRun).not.toHaveBeenCalled()
    const [draft] = Object.keys(model.store.getState().drafts)
    expect(model.store.getState()).toMatchObject({ hostId: 'h1', agentId: draft, tab: 'chat' })
    await act(() => model.sendDraft(draft!, { text: 'fix the cart\nplease', kind: 'agy' }))
    expect(client.startRun).toHaveBeenCalledWith(expect.objectContaining({ title: 'fix the cart', autoTitle: true }))
    expect(client.spawnAgent).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r9', repo: '/p/app', role: AgentRole.ROOT, kind: 'agy', task: '', plain: true }))
    expect(promptAgent).toHaveBeenCalledWith(expect.objectContaining({ agent: 'a9', text: 'fix the cart\nplease' }))
    expect(model.store.getState()).toMatchObject({ agentId: 'a9', tab: 'chat', drafts: {} })
    // A refused spawn stops the run it made, and the draft stays for another try.
    act(() => model.openDraft('h1', { role: 'agent', kind: 'claude', repo: '/p/app' }))
    const [again] = Object.keys(model.store.getState().drafts)
    client.spawnAgent.mockRejectedValueOnce(new ConnectError('the host is at its agent cap', Code.FailedPrecondition))
    await expect(model.sendDraft(again!, { text: 'hi', kind: 'claude' })).rejects.toThrow('the host is at its agent cap')
    expect(stopRun).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r9' }))
    expect(model.store.getState().drafts[again!]).toBeDefined()
  })

  it('stops the run it made when the host answers a chat in the setup project with the setup agent, which has a run of its own', async () => {
    const { client, model } = shells()
    client.startRun.mockResolvedValue({ run: { id: 'r9' } })
    client.spawnAgent.mockResolvedValue({ agent: { id: 'setup-agent', runId: 'rsetup', repo: '/s/setup', name: 'setup', kind: 'claude', role: AgentRole.ROOT } })
    const stopRun = vi.fn(async () => ({}))
    const promptAgent = vi.fn(async () => ({}))
    Object.assign(client, { stopRun, promptAgent })
    act(() => model.openDraft('h1', { role: 'agent', kind: 'claude', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    await act(() => model.sendDraft(draft!, { text: 'hi', kind: 'claude' }))
    expect(model.store.getState()).toMatchObject({ agentId: 'setup-agent', tab: 'chat' })
    expect(stopRun).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r9' }))
  })

  it('asks when a shell tab closes: Keep running closes the tab only and the + menu opens it again; End shell stops it', async () => {
    const { client, wrap, model } = shells([shell('t1'), shell('t2')])
    await act(() => model.loadShells('h1'))
    model.selectAgent('h1', 'shell:t1')
    model.selectAgent('h1', 'shell:t2')
    render(wrap(<><TabBar /><ShellCloseDialog /></>))
    const tabs = screen.getByRole('tablist', { name: 'Open agents' })
    expect(within(tabs).getAllByRole('tab').map((t) => t.textContent)).toEqual(['app-lead', 'Terminal', 'Terminal 2'])
    // Keep running: the tab goes, the shell stays on the host.
    await userEvent.click(within(tabs).getByRole('button', { name: 'Close Terminal' }))
    expect(await screen.findByRole('dialog', { name: 'Close this terminal?' })).toBeInTheDocument()
    expect(model.store.getState().tabs).toContainEqual({ hostId: 'h1', agentId: 'shell:t1' })
    await userEvent.click(screen.getByRole('button', { name: 'Keep running' }))
    expect(model.store.getState().tabs).not.toContainEqual({ hostId: 'h1', agentId: 'shell:t1' })
    expect(client.closeShell).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: 'New in app' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Open the running terminal' }))
    expect(model.store.getState().agentId).toBe('shell:t1')
    // End shell: the host is told, and the tab and the shell are gone.
    await userEvent.click(within(tabs).getByRole('button', { name: 'Close Terminal' }))
    await userEvent.click(await screen.findByRole('button', { name: 'End shell' }))
    await waitFor(() => expect(client.closeShell).toHaveBeenCalledWith(expect.objectContaining({ id: 't1' })))
    await waitFor(() => expect(model.store.getState().tabs).not.toContainEqual({ hostId: 'h1', agentId: 'shell:t1' }))
    expect(model.store.getState().shells.h1!.map((x) => x.id)).toEqual(['t2'])
  })

  it('ends a shell that ended on its own without asking, closes a kept one that came back, and tells when a new terminal fails', async () => {
    const { client, wrap, model } = shells([shell('t1'), shell('t2')])
    await act(() => model.loadShells('h1'))
    model.selectAgent('h1', 'shell:t1')
    model.selectAgent('h1', 'shell:t2')
    render(wrap(<><TabBar /><ShellCloseDialog /><Notices /></>))
    const tabs = screen.getByRole('tablist', { name: 'Open agents' })
    // The shell t1 ended by itself (the host forgot it): closing its tab does not offer to keep it running.
    client.listShells.mockImplementation(async () => create(ListShellsResponseSchema, { shells: [shell('t2')] }))
    await userEvent.click(within(tabs).getByRole('button', { name: 'Close Terminal' }))
    await waitFor(() => expect(model.store.getState().tabs).not.toContainEqual({ hostId: 'h1', agentId: 'shell:t1' }))
    expect(screen.queryByRole('dialog', { name: 'Close this terminal?' })).toBeNull()
    // End shell of one the host no longer has (it ended between the list and the click) is done, not an error.
    client.closeShell.mockImplementationOnce(async () => {
      throw new ConnectError('no shell', Code.NotFound)
    })
    await act(() => model.endShell('h1', 't2'))
    expect(model.store.getState().tabs).not.toContainEqual({ hostId: 'h1', agentId: 'shell:t2' })
    // A New terminal the host refuses says why, in a toast.
    model.selectAgent('h1', 'lead')
    client.openShell.mockImplementationOnce(async () => {
      throw new ConnectError('20 shells are running: end one first', Code.FailedPrecondition)
    })
    await userEvent.click(screen.getByRole('button', { name: 'New in app' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'New terminal' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('20 shells are running')
  })

  it('reopens a closed shell tab that is still running, forgets a host\'s shells with the host, and opens New lead on a shell tab\'s project', async () => {
    const { host, model } = shells([shell('t1')])
    Object.assign(host, { stop: vi.fn() })
    await act(() => model.loadShells('h1'))
    model.selectAgent('h1', 'shell:t1')
    model.closeTab({ hostId: 'h1', agentId: 'shell:t1' }, true)
    expect(model.store.getState().tabs).not.toContainEqual({ hostId: 'h1', agentId: 'shell:t1' })
    model.reopenTab()
    expect(model.store.getState().agentId).toBe('shell:t1')
    keyedCommands(model).tab_new()
    expect(Object.values(model.store.getState().drafts)).toEqual([expect.objectContaining({ hostId: 'h1', role: 'lead', repo: '/p/app' })])
    await act(() => model.removeHost('h1'))
    expect(model.store.getState().shells.h1).toBeUndefined()
  })

  it('judges a restored shell tab by the host\'s shells, once they are read, and not before', async () => {
    const { host, model } = shells([shell('t1')])
    model.store.setState({ tabs: [{ hostId: 'h1', agentId: 'lead' }, { hostId: 'h1', agentId: 'shell:t1' }, { hostId: 'h1', agentId: 'shell:gone' }] })
    // A host's first snapshot prunes the agents it lost, not the shells it has not listed yet.
    const patch = pruneHost(model.store.getState(), 'h1', host.store.getState().agents)
    expect(patch).toBeUndefined()
    await act(() => model.loadShells('h1'))
    expect(model.store.getState().tabs).toEqual([{ hostId: 'h1', agentId: 'lead' }, { hostId: 'h1', agentId: 'shell:t1' }])
  })
})
