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
import { GetRunOverviewResponseSchema, ListBacklogResponseSchema, RunOverviewSchema, SetModeResponseSchema } from './gen/agentmesh/v1/mesh_pb'
import { CheckModelsResponseSchema, KindModelsSchema, ModelFamilyEntrySchema } from './gen/agentmesh/v1/report_pb'
import { ShellSchema, ListShellsResponseSchema, OpenShellResponseSchema, CloseShellResponseSchema } from './gen/agentmesh/v1/mesh_pb'
import { type ListProjectsResponse, ClaudeUsageSchema, ClaudeUsageWindowSchema, FreeModelLimitSchema, GetUsageResponseSchema, ListProjectsResponseSchema, ProjectPullRequestSchema, ProjectSchema } from './gen/agentmesh/v1/mesh_pb'

// Shared by the ui-*.test.tsx files (src/ui.test.tsx was one 3,000-line file, the unit critical path).
export const noLinks = { take: async () => undefined, onOpen: vi.fn(() => () => {}) }
export const noLocal = { detect: async () => [], connect: vi.fn(), fix: vi.fn() }
export const noRecorder = { systemAudio: async () => ({ method: 'none' as const }), state: vi.fn(), onStopRequest: vi.fn(() => () => {}) }
export const manually = async () => userEvent.click(await screen.findByRole('button', { name: 'Connect another way' }))

export type AgentInit = Parameters<typeof create<typeof AgentSchema>>[1]
export const agent = (id: string, o: AgentInit = {}) => create(AgentSchema, { id, name: id, runId: 'r1', repo: '/p/app', kind: 'claude', createdAt: timestampFromMs(1000), state: AgentState.IDLE, ...o })

export function fixture(conn: ConnState = { kind: 'ready', hello: { $typeName: 'agentmesh.v1.HelloResponse', daemonId: 'd', instanceId: 'i', version: 'v', capabilities: [], protocolVersion: 1 } as never }) {
  const store = createHostStore()
  const agents = [
    agent('lead', { role: AgentRole.ROOT, name: 'app-lead' }),
    agent('w1', { role: AgentRole.WORKER, name: 'app-fix', parentId: 'lead', state: AgentState.NEEDS_INPUT, needsInput: 1, stateDetail: 'Bash', model: 'sonnet' }),
  ]
  store.setState({
    conn,
    synced: true,
    runs: { r1: create(RunSchema, { id: 'r1', title: 'ship it', status: RunStatus.OPEN }) },
    agents: Object.fromEntries(agents.map((a) => [a.id, a])),
    messageLoad: { r1: 'loaded' },
  })
  const client = { startRun: vi.fn(async (_req: unknown): Promise<unknown> => ({})), setSetting: vi.fn(async (_req: unknown) => ({})), holdPullRequest: vi.fn(async (_req: unknown) => ({})), listProjects: vi.fn(async (_req: unknown) => create(ListProjectsResponseSchema)), spawnAgent: vi.fn(async (_req: unknown) => ({})), stopAgent: vi.fn(async () => ({})), sendMessage: vi.fn(async (_req: unknown) => ({})), getCost: vi.fn(async (_req: unknown) => create(GetCostResponseSchema)), getUsage: vi.fn(async (_req: unknown) => create(GetUsageResponseSchema)), listPrompts: vi.fn(async (_req: unknown) => ({ prompts: [] })), guidanceLog: vi.fn(async (_req: unknown) => ({ versions: [] })), setGuidance: vi.fn(async (_req: unknown) => ({ unchanged: true })), revertGuidance: vi.fn(async (_req: unknown) => ({})) }
  const connection = { retryNow: vi.fn(), stop: vi.fn() }
  const host = { info: { id: 'h1', name: 'home', kind: 'state-dir', target: '/s' }, store, client, connection, loadMessages: vi.fn() } as unknown as HostRuntime
  const api = { hosts: { list: async () => [], add: vi.fn(), remove: vi.fn(), fixed: false }, request: vi.fn(), links: noLinks, shell: { notify: vi.fn(), setWaiting: vi.fn(), configure: vi.fn(), onNotificationClick: vi.fn(() => () => {}) }, recorder: noRecorder } as unknown as DesktopApi
  const model = createAppModel(api)
  model.store.setState({ loaded: true, hosts: [host], hostId: 'h1' })
  const wrap = (ui: React.ReactNode) => <AppContext.Provider value={model}>{ui}</AppContext.Provider>
  return { host, client, connection, model, wrap, api }
}

export const msg = (id: string, type: MessageType, from: string, to: string, ms: number, body = id) =>
  create(MessageSchema, { id, runId: 'r1', type, body, toId: to, toName: to, createdAt: timestampFromMs(ms), from: { $typeName: 'agentmesh.v1.Actor', id: from, name: from, class: 0, runId: 'r1' } })
export const putMessages = (host: HostRuntime, ...ms: ReturnType<typeof msg>[]) => host.store.setState((s) => ({ messages: { ...s.messages, ...Object.fromEntries(ms.map((m) => [m.id, m])) } }))

/** What the host says waits: a row per plan or question, as ListWaiting returns them. */
export const waitOn = (host: HostRuntime, ...ms: ReturnType<typeof msg>[]) => {
  const waiting = ms.map((m) => create(WaitingSchema, { kind: m.type === MessageType.PLAN ? WaitingKind.PLAN : WaitingKind.QUESTION, runId: 'r1', agentId: m.from!.id, message: m, forUser: true }))
  host.store.setState({ waiting, waitingAll: waiting })
}

/** The agent's message cards, as its chat shows them (without the conversation around them). */
export function Cards({ host, agentId }: { host: HostRuntime; agentId: string }) {
  const messages = useHostState(host, (s) => s.messages)
  const waiting = useHostState(host, (s) => s.waiting)
  return <ol>{messagesOf(messages, agentId).map((m) => <li key={m.id}><MessageCard host={host} message={m} open={waiting.some((w) => w.message?.id === m.id)} /></li>)}</ol>
}

/** The host's + menu, then its Add a project entry. */
export async function addProject() {
  await userEvent.click(screen.getByRole('button', { name: 'New' }))
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Add a project…' }))
}
