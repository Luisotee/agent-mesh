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

describe('the command palette and shortcuts', () => {
  const Keys = () => {
    useShortcuts()
    return null
  }

  it('opens on its shortcut, filters, runs a command, and closes on Escape', async () => {
    const { wrap, model } = fixture()
    render(wrap(<><Keys /><CommandPalette /></>))
    expect(screen.queryByRole('dialog')).toBeNull()
    fireEvent.keyDown(window, { key: 'P', ctrlKey: true, shiftKey: true })
    const box = await screen.findByRole('combobox', { name: 'Search commands' })
    await userEvent.type(box, 'fix')
    const options = within(screen.getByRole('listbox', { name: 'Commands' })).getAllByRole('option')
    expect(options[0]).toHaveTextContent('Go to app-fix')
    await userEvent.keyboard('{Enter}')
    expect(model.store.getState()).toMatchObject({ agentId: 'w1', paletteOpen: false })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

    model.openPalette(true)
    await screen.findByRole('combobox', { name: 'Search commands' })
    await userEvent.keyboard('{Escape}')
    await waitFor(() => expect(model.store.getState().paletteOpen).toBe(false))
  })

  it('asks for a title to start a run, and confirms before it stops an agent', async () => {
    const { wrap, model, client } = fixture()
    render(wrap(<CommandPalette />))
    act(() => model.openPalette(true))
    await userEvent.type(await screen.findByRole('combobox', { name: 'Search commands' }), 'start a run')
    await userEvent.keyboard('{Enter}')
    await userEvent.type(await screen.findByLabelText(/Title of the new run/), 'my run{Enter}')
    await waitFor(() => expect(client.startRun).toHaveBeenCalledWith(expect.objectContaining({ title: 'my run' })))
    await waitFor(() => expect(model.store.getState().paletteOpen).toBe(false))

    act(() => model.openPalette(true))
    await userEvent.type(await screen.findByRole('combobox', { name: 'Search commands' }), 'shut down app-fix')
    await userEvent.keyboard('{Enter}')
    expect(client.stopAgent).not.toHaveBeenCalled()
    expect(await screen.findByText(/Its process ends/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await userEvent.keyboard('{Enter}') // the filter is still there
    await userEvent.click(await screen.findByRole('button', { name: 'Shut down app-fix' }))
    await waitFor(() => expect(client.stopAgent).toHaveBeenCalledWith(expect.objectContaining({ agent: 'w1' })))
  })

  it('follows the host\'s own bindings, and an unbound command does nothing', () => {
    const { host, wrap, model } = fixture()
    const bind = (key: string, value: string) =>
      host.store.setState((s) => ({ settings: { ...s.settings, [key]: create(SettingDescriptor, { key, value: fromJson(ValueSchema, value), isSet: true }) } }))
    bind('app.keys.dock', 'Mod+Shift+O')
    bind('app.keys.palette', '')
    render(wrap(<Keys />))
    fireEvent.keyDown(window, { key: 'D', ctrlKey: true, shiftKey: true })
    expect(model.store.getState().dockOpen).toBe(true) // the old chord is free now
    fireEvent.keyDown(window, { key: 'O', ctrlKey: true, shiftKey: true })
    expect(model.store.getState().dockOpen).toBe(false)
    fireEvent.keyDown(window, { key: 'P', ctrlKey: true, shiftKey: true })
    expect(model.store.getState().paletteOpen).toBe(false)
  })
})

describe('SettingsPanel', () => {
  const setting = (key: string, type: string) => create(SettingDescriptor, { key, value: fromJson(ValueSchema, type === 'bool' ? true : 'x'), isSet: false, schema: create(SettingSchemaSchema, { type, summary: `about ${key}` }) })

  it('is filtered by the palette while it is already open, and by what is typed in it', async () => {
    const { host, wrap, model } = fixture()
    host.store.setState({ settings: { 'app.keys.dock': setting('app.keys.dock', 'string'), 'repos.dir': setting('repos.dir', 'string') } })
    render(wrap(<SettingsPanel host={host} />))
    expect(screen.getByText('repos.dir')).toBeInTheDocument()
    act(() => model.openSettings(true, 'app.keys'))
    expect(screen.getByRole('textbox', { name: 'Filter settings' })).toHaveValue('app.keys')
    expect(screen.queryByText('repos.dir')).toBeNull()
    await userEvent.clear(screen.getByRole('textbox', { name: 'Filter settings' }))
    await userEvent.type(screen.getByRole('textbox', { name: 'Filter settings' }), 'repos')
    expect(screen.getByText('repos.dir')).toBeInTheDocument()
    expect(model.store.getState().settingsQuery).toBe('repos')
    // Asked for again after the user changed the filter: it is the palette's again.
    act(() => model.openSettings(true, 'app.keys'))
    expect(screen.getByRole('textbox', { name: 'Filter settings' })).toHaveValue('app.keys')
  })
})

describe('ShortcutField', () => {
  const setting = (key: string, value: string) => create(SettingDescriptor, { key, value: fromJson(ValueSchema, value), isSet: true, schema: create(SettingSchemaSchema, { type: 'shortcut', summary: `shortcut: ${key}` }) })

  it('on a host that is not the first only shows the keys, saying whose the app follows', () => {
    const { host, wrap } = fixture()
    const second = { ...host, info: { ...host.info, id: 'h2', name: 'work' } } as HostRuntime
    render(wrap(<ShortcutField host={second} id="app.keys.dock" value="Mod+Shift+D" busy={false} save={vi.fn()} />))
    expect(screen.queryByRole('button', { name: /Record a shortcut/ })).toBeNull()
    expect(screen.getByText('Ctrl+Shift+D')).toBeInTheDocument()
    expect(screen.getByText(/uses the keys of home, its first host/)).toBeInTheDocument()
  })

  it('records the pressed chord, unbinds on Backspace, cancels on Escape, and refuses a chord another command has', async () => {
    const { host, wrap } = fixture()
    host.store.setState({ settings: { 'app.keys.dock': setting('app.keys.dock', 'Mod+Shift+D'), 'app.keys.settings': setting('app.keys.settings', 'Mod+,') } })
    const save = vi.fn(async (_v: unknown) => {})
    render(wrap(<ShortcutField host={host} id="app.keys.dock" value="Mod+Shift+D" busy={false} save={save} />))
    const rec = screen.getByRole('button', { name: 'Record a shortcut for app.keys.dock' })
    await userEvent.click(rec)
    expect(rec).toHaveTextContent('Press the keys')
    // Only modifiers: still waiting. Another command's chord: refused. Then a free one.
    fireEvent.keyDown(rec, { key: 'Control', ctrlKey: true })
    expect(save).not.toHaveBeenCalled()
    fireEvent.keyDown(rec, { key: ',', ctrlKey: true, code: 'Comma' })
    expect(await screen.findByRole('alert')).toHaveTextContent('already does')
    expect(save).not.toHaveBeenCalled()
    fireEvent.keyDown(rec, { key: 'J', ctrlKey: true, altKey: true })
    expect(save).toHaveBeenCalledWith('Mod+Alt+J')
    expect(rec).toHaveTextContent('Change')

    await userEvent.click(rec)
    fireEvent.keyDown(rec, { key: 'Backspace' })
    expect(save).toHaveBeenLastCalledWith('')
    await userEvent.click(rec)
    fireEvent.keyDown(rec, { key: 'Escape' })
    expect(save).toHaveBeenCalledTimes(2)
    expect(rec).toHaveTextContent('Change')
  })
})

describe('ChatView', () => {
  const entry = (id: string, kind: TranscriptKind, o: Partial<{ text: string; tool: string; toolInput: string; toolUseId: string; isError: boolean }> = {}) => create(TranscriptEntrySchema, { id, kind, ...o })
  const res = (entries: ReturnType<typeof entry>[], o: Partial<{ startOffset: bigint; endOffset: bigint; atStart: boolean; supported: boolean; sessionId: string }> = {}) =>
    create(ReadTranscriptResponseSchema, { supported: true, sessionId: 's1', startOffset: 10n, endOffset: 100n, atStart: false, entries, ...o })
  const tail = [
    entry('m', TranscriptKind.MESH, { text: '📬 [mesh] task from lead (ref a1)' }),
    entry('u', TranscriptKind.USER, { text: 'fix the typo' }),
    entry('a', TranscriptKind.ASSISTANT, { text: 'Looking at **README.md**.' }),
    entry('c1', TranscriptKind.TOOL_CALL, { tool: 'Bash', toolInput: 'grep -rn typo .', toolUseId: 't1' }),
    entry('r1', TranscriptKind.TOOL_RESULT, { text: 'README.md:3: typo', toolUseId: 't1' }),
    entry('c2', TranscriptKind.TOOL_CALL, { tool: 'Read', toolInput: '/w/README.md', toolUseId: 't2' }),
    entry('r2', TranscriptKind.TOOL_RESULT, { text: 'no such file', toolUseId: 't2', isError: true }),
  ]
  function chat(o: { agent?: Partial<Parameters<typeof create<typeof AgentSchema>>[1]>; readOnly?: boolean; read?: ReturnType<typeof vi.fn> } = {}) {
    const f = fixture()
    f.host.store.setState((s) => ({
      agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.IDLE, needsInput: 0, stateDetail: '', terminalId: 't', sessionId: 's1', ...o.agent } as typeof s.agents.w1 & object },
      daemon: { capabilities: ['terminals'], actor: { class: o.readOnly ? ActorClass.READ_ONLY_DEVICE : ActorClass.DEVICE } } as never,
    }))
    const readTranscript = o.read ?? vi.fn(async (_req: { offset: bigint; backward: boolean }) => res(tail))
    const promptAgent = vi.fn(async (_req: unknown): Promise<object> => ({}))
    const listPrompts = vi.fn(async (_req: unknown): Promise<{ prompts: QueuedPrompt[] }> => ({ prompts: [] }))
    const withdrawPrompt = vi.fn(async (_req: unknown): Promise<object> => ({}))
    const interruptAgent = vi.fn(async (_req: unknown) => ({ stopped: true }))
    const rewindAgent = vi.fn(async (_req: unknown) => ({ text: 'fix the typo', sessionId: 's2' }))
    const addAttachment = vi.fn(async (_req: { name: string; data: Uint8Array }) => ({ path: '/state/runs/r1/attachments/w1/i1.png' }))
    const getAttachment = vi.fn(async (_req: unknown) => ({ data: new Uint8Array([0x89, 0x50, 0x4e, 0x47]), mimeType: 'image/png' }))
    const sendPromptAnyway = vi.fn(async (_req: unknown): Promise<object> => ({ discarded: '' }))
    Object.assign(f.client, { readTranscript, promptAgent, listPrompts, withdrawPrompt, interruptAgent, rewindAgent, addAttachment, getAttachment, sendPromptAnyway })
    const ui = f.wrap(<ChatView host={f.host} agentId="w1" active />)
    return { ...f, readTranscript, promptAgent, listPrompts, withdrawPrompt, interruptAgent, rewindAgent, addAttachment, getAttachment, sendPromptAnyway, ui }
  }

  describe('prompts only the user answers', () => {
    const opt = (label: string, preview = '') => create(PromptOptionSchema, { label, description: `${label}.`, preview })
    const colour = create(PromptQuestionSchema, { question: 'Which color?', header: 'Color', options: [opt('Red', 'RED swatch'), opt('Blue', 'BLUE swatch')] })
    const toppings = create(PromptQuestionSchema, { question: 'Which toppings?', header: 'Toppings', multiSelect: true, options: [opt('Cheese'), opt('Ham')] })
    const question = create(PendingPermissionSchema, { id: 'p1', agentId: 'w1', agentName: 'w1', forUser: true, kind: PermissionKind.QUESTION, tool: 'AskUserQuestion', toolUseId: 'tq', questions: [colour, toppings] })
    const plan = create(PendingPermissionSchema, { id: 'p2', agentId: 'w1', agentName: 'w1', forUser: true, kind: PermissionKind.PLAN, tool: 'ExitPlanMode', plan: '# The plan\n\n1. Create hello.txt' })
    const tool = create(PendingPermissionSchema, { id: 'p3', agentId: 'w1', agentName: 'w1', forUser: true, kind: PermissionKind.TOOL, tool: 'Bash', summary: 'git push origin main' })
    const lastDecision = (fn: { mock: { calls: unknown[][] } }) => fn.mock.calls.at(-1)![0] as { id: string; decision: string; why: string; mode: string; answers: Array<{ question: string; labels: string[]; other: string }> }
    const held = (c: ReturnType<typeof chat>, ...ps: (typeof question)[]) => {
      Object.assign(c.client, { decidePermission: vi.fn(async (_req: unknown): Promise<unknown> => ({})) })
      c.host.store.setState({ permissions: ps })
      return c.client as typeof c.client & { decidePermission: ReturnType<typeof vi.fn> }
    }

    it('shows a question as a card at the end of the conversation, in place of the terminal hint', async () => {
      const c = chat({ agent: { state: AgentState.NEEDS_INPUT, needsInput: 1 } })
      held(c, question)
      render(c.ui)
      const card = await screen.findByRole('article', { name: '2 questions from w1' })
      expect(card).toHaveTextContent('Which color?')
      expect(card).toHaveTextContent('Which toppings?')
      expect(within(card).getByRole('radio', { name: /Red/ })).toBeInTheDocument()
      expect(within(card).getByRole('checkbox', { name: /Cheese/ })).toBeInTheDocument()
      expect(within(card).getByLabelText('Other answer to Which color?')).toBeInTheDocument()
      expect(screen.queryByText(/answer it there/)).toBeNull()
    })

    it('sends one answer for each question: a single choice, and a multi-select with the Other text', async () => {
      const c = chat()
      const client = held(c, question)
      render(c.ui)
      const send = await screen.findByRole('button', { name: 'Send answers' })
      expect(send).toBeDisabled()
      await userEvent.click(screen.getByRole('radio', { name: /Blue/ }))
      expect(send).toBeDisabled()
      await userEvent.click(screen.getByRole('checkbox', { name: /Cheese/ }))
      await userEvent.click(screen.getByRole('checkbox', { name: /Ham/ }))
      await userEvent.type(screen.getByLabelText('Other answer to Which toppings?'), 'extra jam')
      await userEvent.click(send)
      expect(lastDecision(client.decidePermission)).toMatchObject({
        id: 'p1',
        decision: 'allow',
        answers: [
          { question: 'Which color?', labels: ['Blue'], other: '' },
          { question: 'Which toppings?', labels: ['Cheese', 'Ham'], other: 'extra jam' },
        ],
      })
      expect(c.host.store.getState().permissions).toEqual([])
    })

    it('takes the text written under Other as the answer of a single choice, in place of the option', async () => {
      const c = chat()
      const client = held(c, question)
      render(c.ui)
      await userEvent.click(await screen.findByRole('radio', { name: /Red/ }))
      await userEvent.type(screen.getByLabelText('Other answer to Which color?'), 'Purple')
      expect(screen.getByRole('radio', { name: /Red/ })).not.toBeChecked()
      await userEvent.click(screen.getByRole('checkbox', { name: /Ham/ }))
      await userEvent.click(screen.getByRole('button', { name: 'Send answers' }))
      expect(lastDecision(client.decidePermission).answers[0]).toEqual({ question: 'Which color?', labels: [], other: 'Purple' })
    })

    it('shows the preview of the option looked at beside the options', async () => {
      const c = chat()
      held(c, question)
      render(c.ui)
      const preview = await screen.findByLabelText('Preview')
      expect(preview).toHaveTextContent('RED swatch')
      await userEvent.click(screen.getByRole('radio', { name: /Blue/ }))
      expect(preview).toHaveTextContent('BLUE swatch')
      await userEvent.hover(screen.getByRole('radio', { name: /Red/ }))
      expect(preview).toHaveTextContent('RED swatch')
    })

    it('dismisses a question with a reason the agent reads', async () => {
      const c = chat()
      const client = held(c, question)
      render(c.ui)
      await userEvent.click(await screen.findByRole('button', { name: 'Dismiss' }))
      expect(lastDecision(client.decidePermission)).toMatchObject({ id: 'p1', decision: 'deny' })
      expect(lastDecision(client.decidePermission).why).toContain('dismissed')
    })

    it('approves a plan with the mode it goes on in, or sends it back with what to change', async () => {
      const c = chat()
      const client = held(c, plan)
      render(c.ui)
      const card = await screen.findByRole('article', { name: 'Plan from w1' })
      expect(card).toHaveTextContent('Create hello.txt')
      expect(screen.getByLabelText('After approving')).toHaveValue('')
      await userEvent.selectOptions(screen.getByLabelText('After approving'), 'acceptEdits')
      await userEvent.click(screen.getByRole('button', { name: 'Approve' }))
      expect(lastDecision(client.decidePermission)).toMatchObject({ id: 'p2', decision: 'allow', mode: 'acceptEdits' })
      c.host.store.setState({ permissions: [plan] })
      await userEvent.click(await screen.findByRole('button', { name: 'Ask for changes…' }))
      const send = screen.getByRole('button', { name: 'Send back' })
      expect(send).toBeDisabled()
      await userEvent.type(screen.getByLabelText('What to change'), 'add a test step')
      await userEvent.click(send)
      expect(lastDecision(client.decidePermission)).toMatchObject({ id: 'p2', decision: 'deny', why: 'add a test step' })
    })

    it('allows or denies a tool only the user decides, a denial with its reason', async () => {
      const c = chat()
      const client = held(c, tool)
      render(c.ui)
      const card = await screen.findByRole('article', { name: 'Permission from w1' })
      expect(card).toHaveTextContent('git push origin main')
      await userEvent.click(within(card).getByRole('button', { name: 'Deny…' }))
      await userEvent.type(screen.getByLabelText('Why w1 may not'), 'open a PR instead')
      await userEvent.click(screen.getByRole('button', { name: 'Deny' }))
      expect(lastDecision(client.decidePermission)).toMatchObject({ id: 'p3', decision: 'deny', why: 'open a PR instead' })
      c.host.store.setState({ permissions: [tool] })
      await userEvent.click(await screen.findByRole('button', { name: 'Allow' }))
      expect(lastDecision(client.decidePermission)).toMatchObject({ id: 'p3', decision: 'allow' })
    })

    it('says a prompt answered elsewhere is already answered, and leaves a read-only device nothing to press', async () => {
      const c = chat()
      const client = held(c, tool)
      client.decidePermission.mockRejectedValue(new ConnectError('no pending permission', Code.NotFound))
      render(c.ui)
      await userEvent.click(await screen.findByRole('button', { name: 'Allow' }))
      expect(await screen.findByRole('alert')).toHaveTextContent('Already answered')
      expect(screen.getByRole('button', { name: 'Allow' })).toBeDisabled()
      cleanup()
      const ro = chat({ readOnly: true })
      held(ro, question)
      render(ro.ui)
      expect(await screen.findByRole('button', { name: 'Send answers' })).toBeDisabled()
      expect(screen.getByText(/answer it from another device/)).toBeInTheDocument()
    })

    it('does not show a prompt held for the agent\'s parent, or another agent\'s', async () => {
      const c = chat()
      held(c, create(PendingPermissionSchema, { id: 'p4', agentId: 'w1', agentName: 'w1', parentId: 'lead', tool: 'Bash', summary: 'ls' }), create(PendingPermissionSchema, { id: 'p5', agentId: 'other', forUser: true, kind: PermissionKind.TOOL, tool: 'Bash' }))
      render(c.ui)
      await screen.findByText('fix the typo')
      expect(screen.queryByRole('list', { name: 'Waiting for you' })).toBeNull()
    })

    it('draws a question already asked in the conversation, with its answers', async () => {
      const asked = create(TranscriptEntrySchema, { id: 'q1', kind: TranscriptKind.TOOL_CALL, tool: 'AskUserQuestion', toolUseId: 'tq', questions: [colour, toppings] })
      const result = create(TranscriptEntrySchema, { id: 'q2', kind: TranscriptKind.TOOL_RESULT, toolUseId: 'tq', text: 'Your questions have been answered: "Which color?"="Red", "Which toppings?"="Cheese, Ham". You can now continue with these answers in mind.' })
      const c = chat({ read: vi.fn(async () => res([...tail, asked, result])) })
      render(c.ui)
      const row = await waitFor(() => {
        const el = document.querySelector('[data-kind="asked"]')
        expect(el).not.toBeNull()
        return el as HTMLElement
      })
      expect(row).toHaveTextContent('Asked 2 questions')
      expect(row).toHaveTextContent('Which color?')
      expect(row).toHaveTextContent('→ Red')
      expect(row).toHaveTextContent('→ Cheese, Ham')
    })
  })

  it('draws only the newest 60 blocks of a long conversation, and Show earlier draws the next lot above without moving the reader', async () => {
    const many = Array.from({ length: 150 }, (_, n) => entry(`q${n}`, TranscriptKind.USER, { text: `question number ${n}` }))
    const { ui, readTranscript } = chat({ read: vi.fn(async () => res(many, { atStart: true })) })
    render(ui)
    await screen.findByText('question number 149')
    expect(screen.getByText('question number 90')).toBeInTheDocument()
    expect(screen.queryByText('question number 89')).toBeNull()
    const scroller = screen.getByTestId('chat')
    // Each drawn block is 40 px tall.
    Object.defineProperty(scroller, 'scrollHeight', { configurable: true, get: () => 200 + scroller.querySelectorAll('ol[aria-label="Conversation"] > li').length * 40 })
    scroller.scrollTop = 100
    fireEvent.scroll(scroller)
    await userEvent.click(screen.getByRole('button', { name: 'Show earlier (90 more)' }))
    expect(screen.getByText('question number 30')).toBeInTheDocument()
    expect(screen.queryByText('question number 29')).toBeNull()
    // No page is asked of the host for what it already holds; the reader is not taken to the end.
    expect(readTranscript).toHaveBeenCalledTimes(1)
    // 60 blocks came in above the reader: the place moves down by their height, so what was read stays under the eye.
    expect(scroller.scrollTop).toBe(100 + 60 * 40)
    await userEvent.click(screen.getByRole('button', { name: 'Show earlier (30 more)' }))
    expect(screen.getByText('question number 0')).toBeInTheDocument()
    // It all is on screen, and the host has no earlier page: the button is gone.
    expect(screen.queryByRole('button', { name: /earlier/i })).toBeNull()
  })

  it('always draws a plan waiting on the user, however old, and keeps what was drawn when a card goes', async () => {
    const stamped = Array.from({ length: 150 }, (_, n) => create(TranscriptEntrySchema, { id: `q${n}`, kind: TranscriptKind.USER, text: `question number ${n}`, time: timestampFromMs(10_000 + n) }))
    const { ui, host } = chat({ read: vi.fn(async () => res(stamped, { atStart: false })) })
    const plan = msg('p1', MessageType.PLAN, 'w1', 'lead', 5000, 'the old plan')
    putMessages(host, plan)
    waitOn(host, plan)
    render(ui)
    // The plan is older than all 150 blocks: it is drawn above the newest 60, not by drawing everything between.
    expect(await screen.findByRole('article', { name: 'Plan from w1' })).toBeInTheDocument()
    await screen.findByText('question number 149')
    expect(screen.queryByText('question number 0')).toBeNull()
    expect(screen.getByRole('button', { name: 'Show earlier (90 more)' })).toBeInTheDocument()
    // The reader draws it all, then the plan is answered and goes: what was drawn stays.
    await userEvent.click(screen.getByRole('button', { name: 'Show earlier (90 more)' }))
    await userEvent.click(screen.getByRole('button', { name: 'Show earlier (30 more)' }))
    expect(screen.getByText('question number 0')).toBeInTheDocument()
    act(() => waitOn(host))
    await waitFor(() => expect(screen.queryByRole('article', { name: 'Plan from w1' })).toBeNull())
    expect(screen.getByText('question number 0')).toBeInTheDocument()
  })

  it('follows the end of a long turn by sliding its window and dropping the entries it outgrew, and leaves a scrolled-up reader\'s window alone', async () => {
    // A record with a line's own offset per entry (a user prompt is a line of its own here), so a trim can cut between lines.
    const many = (n: number) => Array.from({ length: n }, (_, i) => create(TranscriptEntrySchema, { id: `e${i}`, kind: TranscriptKind.USER, text: `question number ${i}`, offset: BigInt(i) }))
    let tail = many(700)
    const read = vi.fn(async (req: { offset: bigint; backward: boolean }) => {
      if (req.backward) return res(tail, { startOffset: 0n, endOffset: BigInt(tail.length), atStart: true })
      const from = Number(req.offset)
      return res(tail.slice(from), { startOffset: BigInt(from), endOffset: BigInt(tail.length), atStart: from === 0 })
    })
    const c = chat({ read })
    render(c.ui)
    await screen.findByText('question number 699')
    expect(screen.queryByText('question number 0')).toBeNull()
    // 640 held entries are not drawn yet: "Show earlier" draws them a lot at a time.
    expect(screen.getByRole('button', { name: 'Show earlier (640 more)' })).toBeInTheDocument()
    // The turn goes on: 200 more entries. The chat follows the end, so it draws the newest 60 and drops what it outgrew
    // (over 600 held are trimmed to the newest 400, cut at a line's start, which "Load earlier" reads back from).
    tail = many(900)
    act(() => c.host.store.setState((st) => ({ agents: { ...st.agents, w1: { ...st.agents.w1!, stateDetail: 'x' } } })))
    await screen.findByText('question number 899', {}, { timeout: 3000 })
    expect(document.querySelectorAll('ol[aria-label="Conversation"] > li')).toHaveLength(60)
    expect(screen.getByRole('button', { name: 'Show earlier (340 more)' })).toBeInTheDocument()

    // A reader who scrolled up keeps the window they were reading: it does not jump to the newest blocks.
    const scroller = screen.getByTestId('chat')
    Object.defineProperty(scroller, 'scrollHeight', { configurable: true, get: () => 10_000 })
    Object.defineProperty(scroller, 'clientHeight', { configurable: true, get: () => 1_000 })
    scroller.scrollTop = 0
    fireEvent.scroll(scroller)
    tail = many(1_100)
    act(() => c.host.store.setState((st) => ({ agents: { ...st.agents, w1: { ...st.agents.w1!, stateDetail: 'y' } } })))
    await screen.findByText('question number 1099', {}, { timeout: 3000 })
    expect(screen.getByText('question number 840')).toBeInTheDocument()
    expect(screen.queryByText('question number 839')).toBeNull()
  })

  it('follows the newest window again once a reader who loaded earlier history scrolls back to the end', async () => {
    const tail = Array.from({ length: 90 }, (_, i) => create(TranscriptEntrySchema, { id: `e${i}`, kind: TranscriptKind.USER, text: `question number ${i}`, offset: BigInt(i) }))
    const older = Array.from({ length: 10 }, (_, i) => create(TranscriptEntrySchema, { id: `old${i}`, kind: TranscriptKind.USER, text: `older number ${i}`, offset: BigInt(-10 + i) }))
    const read = vi.fn(async (req: { offset: bigint; backward: boolean }) =>
      req.backward && req.offset !== -1n ? res(older, { startOffset: -10n, endOffset: 0n, atStart: true }) : res(tail, { startOffset: 0n, endOffset: 90n }),
    )
    const c = chat({ read })
    render(c.ui)
    await screen.findByText('question number 89')
    // All of the held page, then an earlier one from the host: "Load earlier" draws everything held.
    await userEvent.click(screen.getByRole('button', { name: 'Show earlier (30 more)' }))
    await userEvent.click(screen.getByRole('button', { name: 'Load earlier' }))
    expect(await screen.findByText('older number 0')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Show earlier/ })).toBeNull()
    // Up to read it, then back to the end: the window follows the newest 60 again (the history stays a "Show earlier" away).
    const scroller = screen.getByTestId('chat')
    Object.defineProperty(scroller, 'scrollHeight', { configurable: true, get: () => 10_000 })
    Object.defineProperty(scroller, 'clientHeight', { configurable: true, get: () => 1_000 })
    scroller.scrollTop = 0
    fireEvent.scroll(scroller)
    scroller.scrollTop = 9_000
    fireEvent.scroll(scroller)
    expect(screen.getByRole('button', { name: 'Show earlier (40 more)' })).toBeInTheDocument()
    expect(screen.queryByText('older number 0')).toBeNull()
  })

  it('draws the newest blocks when the same session\'s record comes back shorter than the window was', async () => {
    const long = Array.from({ length: 150 }, (_, n) => entry(`q${n}`, TranscriptKind.USER, { text: `question number ${n}` }))
    const short = Array.from({ length: 40 }, (_, n) => entry(`s${n}`, TranscriptKind.USER, { text: `short ${n}` }))
    let page = res(long, { atStart: true, endOffset: 150n })
    const { ui, host } = chat({ read: vi.fn(async () => page) })
    render(ui)
    await screen.findByText('question number 149')
    await userEvent.click(screen.getByRole('button', { name: 'Show earlier (90 more)' }))
    // The record was rewritten shorter (a reload, not a read on): the whole of it is drawn, not nothing.
    page = res(short, { atStart: true, endOffset: 40n })
    act(() => host.store.setState((st) => ({ agents: { ...st.agents, w1: { ...st.agents.w1!, stateDetail: 'x' } } })))
    expect(await screen.findByText('short 39', {}, { timeout: 3000 })).toBeInTheDocument()
    expect(screen.getByText('short 0')).toBeInTheDocument()
  })

  it('does not send the composer\'s draft when "Other model…" is confirmed from inside it', async () => {
    const { ui, promptAgent, client } = chat()
    const switchAgent = vi.fn(async (_req: unknown) => ({}))
    Object.assign(client, { switchAgent, checkModels: vi.fn(async () => create(CheckModelsResponseSchema, { kinds: [] })) })
    render(ui)
    await userEvent.type(await screen.findByRole('textbox', { name: 'Prompt' }), 'a draft')
    await userEvent.click(screen.getByRole('button', { name: /^Model: / }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Other model…' }))
    await userEvent.type(await screen.findByRole('textbox', { name: 'Model' }), 'claude-opus-5-5{Enter}')
    await waitFor(() => expect(switchAgent).toHaveBeenCalledTimes(1))
    expect(promptAgent).not.toHaveBeenCalled()
    expect(screen.getByRole('textbox', { name: 'Prompt' })).toHaveValue('a draft')
  })

  it('shows a sent prompt at once as a bubble marked sending, until the record has it, and goes to the end for it', async () => {
    const { ui, promptAgent, readTranscript } = chat()
    render(ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    const scroller = screen.getByTestId('chat')
    // The reader had scrolled up.
    Object.defineProperty(scroller, 'scrollHeight', { configurable: true, value: 2000 })
    Object.defineProperty(scroller, 'clientHeight', { configurable: true, value: 400 })
    scroller.scrollTop = 0
    fireEvent.scroll(scroller)
    expect(await screen.findByRole('button', { name: /Jump to the end/ })).toBeInTheDocument()
    await userEvent.type(box, 'run the tests{Enter}')
    await waitFor(() => expect(promptAgent).toHaveBeenCalledWith(expect.objectContaining({ text: 'run the tests' })))
    const sending = await screen.findByRole('list', { name: 'Sending' })
    expect(sending).toHaveTextContent('run the tests')
    expect(sending).toHaveTextContent('sending…')
    // Sending goes to the end, and the pill is gone.
    await waitFor(() => expect(scroller.scrollTop).toBe(2000))
    expect(screen.queryByRole('button', { name: /Jump to the end/ })).toBeNull()
    // The record has it now: the bubble is replaced by the real one.
    readTranscript.mockResolvedValue(res([...tail, entry('u9', TranscriptKind.USER, { text: 'run the tests' })]))
    await waitFor(() => expect(screen.queryByRole('list', { name: 'Sending' })).toBeNull(), { timeout: 4000 })
    expect(screen.getAllByText('run the tests')).toHaveLength(1)
  })

  it('takes a file dropped anywhere over the chat and says so while one is dragged over it', async () => {
    const { ui, addAttachment } = chat()
    render(ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    expect(box).toHaveAttribute('placeholder', expect.stringContaining('Enter sends'))
    expect(screen.getByRole('button', { name: 'Attach a file' })).toBeEnabled()
    const chatEl = screen.getByRole('region', { name: 'Chat' })
    const png = new File([new Uint8Array([0x89, 0x50, 0x4e, 0x47])], 'dropped.png', { type: 'image/png' })
    const dataTransfer = { types: ['Files'], files: [png] }
    fireEvent.dragEnter(screen.getByTestId('chat'), { dataTransfer })
    expect(screen.getByRole('status', { name: 'Drop files' })).toHaveTextContent('Drop files to attach')
    fireEvent.drop(screen.getByTestId('chat'), { dataTransfer })
    expect(screen.queryByRole('status', { name: 'Drop files' })).toBeNull()
    await waitFor(() => expect(addAttachment).toHaveBeenCalledWith(expect.objectContaining({ agent: 'w1', name: 'dropped.png' })))
    expect(chatEl).toBeInTheDocument()
    // Not a file being dragged (text, a tab): no overlay.
    fireEvent.dragEnter(screen.getByTestId('chat'), { dataTransfer: { types: ['text/plain'], files: [] } })
    expect(screen.queryByRole('status', { name: 'Drop files' })).toBeNull()
  })

  it('stores an added image on the host, shows it, and names its path in the prompt', async () => {
    const { ui, promptAgent, addAttachment } = chat()
    const { container } = render(ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    const png = new File([new Uint8Array([0x89, 0x50, 0x4e, 0x47])], 'shot.png', { type: 'image/png' })
    await userEvent.upload(container.querySelector('input[type=file]') as HTMLInputElement, png)
    await waitFor(() => expect(addAttachment).toHaveBeenCalledWith(expect.objectContaining({ agent: 'w1', name: 'shot.png' })))
    expect(within(screen.getByRole('list', { name: 'Attachments' })).getByRole('img', { name: 'shot.png' })).toBeInTheDocument()
    await userEvent.type(box, 'what is wrong here{Enter}')
    await waitFor(() => expect(promptAgent).toHaveBeenCalledWith(expect.objectContaining({ text: '[image: /state/runs/r1/attachments/w1/i1.png]\nwhat is wrong here' })))
    // The composer's strip is empty; the prompt shows at once as a bubble with the image, "sending…" until the record has it.
    await waitFor(() => expect(within(screen.getByRole('form', { name: 'Prompt' })).queryByRole('list', { name: 'Attachments' })).toBeNull())
    expect(within(screen.getByRole('list', { name: 'Sending' })).getByRole('img', { name: 'i1.png' })).toBeInTheDocument()
    // A file that is no image is stored under its own name and named as a file in the prompt; an empty one is refused, nothing stored.
    addAttachment.mockResolvedValueOnce({ path: '/state/runs/r1/attachments/w1/i2.txt' })
    await userEvent.upload(container.querySelector('input[type=file]') as HTMLInputElement, new File(['notes'], 'notes.txt', { type: 'text/plain' }))
    await waitFor(() => expect(addAttachment).toHaveBeenLastCalledWith(expect.objectContaining({ agent: 'w1', name: 'notes.txt' })))
    expect(within(within(screen.getByRole('form', { name: 'Prompt' })).getByRole('list', { name: 'Attachments' })).getByText('notes.txt')).toBeInTheDocument()
    await userEvent.type(box, 'and these notes{Enter}')
    await waitFor(() => expect(promptAgent).toHaveBeenLastCalledWith(expect.objectContaining({ text: '[file: /state/runs/r1/attachments/w1/i2.txt]\nand these notes' })))
    await userEvent.upload(container.querySelector('input[type=file]') as HTMLInputElement, new File([], 'empty.txt', { type: 'text/plain' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('That file is empty')
    expect(addAttachment).toHaveBeenCalledTimes(2)
  })

  it('stops uploading the remaining images when another agent is shown meanwhile', async () => {
    const { ui, addAttachment, wrap, host } = chat()
    let finish: (v: { path: string }) => void = () => {}
    addAttachment.mockImplementationOnce(() => new Promise((r) => { finish = r }))
    const { container, rerender } = render(ui)
    await screen.findByRole('textbox', { name: 'Prompt' })
    const png = (n: string) => new File([new Uint8Array([0x89, 0x50, 0x4e, 0x47])], n, { type: 'image/png' })
    await userEvent.upload(container.querySelector('input[type=file]') as HTMLInputElement, [png('a.png'), png('b.png'), png('c.png')])
    await waitFor(() => expect(addAttachment).toHaveBeenCalledTimes(1))
    rerender(wrap(<ChatView host={host} agentId="w2" active />))
    finish({ path: '/state/runs/r1/attachments/w1/a.png' })
    await new Promise((r) => setTimeout(r, 50))
    expect(addAttachment).toHaveBeenCalledTimes(1)
  })

  it('uploads nothing when another agent is shown while the file is still being read', async () => {
    const { ui, addAttachment, wrap, host } = chat()
    const { container, rerender } = render(ui)
    await screen.findByRole('textbox', { name: 'Prompt' })
    const png = new File([new Uint8Array([0x89, 0x50, 0x4e, 0x47])], 'slow.png', { type: 'image/png' })
    let read: (b: ArrayBuffer) => void = () => {}
    png.arrayBuffer = () => new Promise((r) => { read = r })
    await userEvent.upload(container.querySelector('input[type=file]') as HTMLInputElement, png)
    await waitFor(() => expect(screen.getByRole('list', { name: 'Attachments' })).toBeInTheDocument())
    rerender(wrap(<ChatView host={host} agentId="w2" active />))
    read(new Uint8Array([0x89, 0x50, 0x4e, 0x47]).buffer)
    await new Promise((r) => setTimeout(r, 50))
    expect(addAttachment).not.toHaveBeenCalled()
  })

  it('offers no attachments for a CLI not checked to read them', async () => {
    const { ui } = chat({ agent: { kind: 'copilot' } })
    render(ui)
    await screen.findByRole('textbox', { name: 'Prompt' })
    expect(screen.getByRole('button', { name: 'Attach a file' })).toBeDisabled()
  })

  it('rewinds on Esc Esc: picks a prompt, says what stays, and puts the prompt back in the box', async () => {
    const { ui, rewindAgent } = chat()
    render(ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    await screen.findByRole('list', { name: 'Conversation' })
    box.focus()
    await userEvent.keyboard('{Escape}{Escape}')
    const dialog = await screen.findByRole('dialog', { name: 'Rewind app-fix' })
    await userEvent.click(within(within(dialog).getByRole('list', { name: 'Prompts' })).getByRole('button', { name: /fix the typo/ }))
    expect(dialog).toHaveTextContent('Files and commits are not rolled back')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Rewind' }))
    await waitFor(() => expect(rewindAgent).toHaveBeenCalledWith(expect.objectContaining({ agent: 'w1', entryId: 'u' })))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await waitFor(() => expect(box).toHaveValue('fix the typo'))
  })

  it('puts a rewound prompt\'s images back in the strip, not as text', async () => {
    const { ui, rewindAgent } = chat()
    rewindAgent.mockResolvedValueOnce({ text: '[image: /state/runs/r1/attachments/w1/i9.png]\nfix the typo', sessionId: 's2' })
    render(ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    await screen.findByRole('list', { name: 'Conversation' })
    box.focus()
    await userEvent.keyboard('{Escape}{Escape}')
    const dialog = await screen.findByRole('dialog', { name: 'Rewind app-fix' })
    await userEvent.click(within(dialog).getByRole('button', { name: /fix the typo/ }))
    await userEvent.click(within(dialog).getByRole('button', { name: 'Rewind' }))
    await waitFor(() => expect(box).toHaveValue('fix the typo'))
    expect(await within(screen.getByRole('list', { name: 'Attachments' })).findByRole('img', { name: 'i9.png' })).toBeInTheDocument()
  })

  it('shows the conversation as blocks, with tool calls folded, the reply as Markdown, and the doorbell until the messages are read', async () => {
    const { ui, readTranscript, host } = chat()
    host.store.setState({ messageLoad: {} })
    render(ui)
    const list = await screen.findByRole('list', { name: 'Conversation' })
    expect(readTranscript).toHaveBeenCalledWith(expect.objectContaining({ agent: 'w1', offset: -1n, backward: true }))
    expect(host.loadMessages).toHaveBeenCalledWith('r1')
    expect(within(list).getByText(/From the mesh: task from lead/)).toBeInTheDocument()
    expect(within(list).getByText('fix the typo')).toBeInTheDocument()
    expect(within(list).getByText('README.md').tagName).toBe('STRONG')
    const tools = within(list).getByText('Ran 2 tools: Bash, Read').closest('details')!
    expect(tools).not.toHaveAttribute('open')
    expect(tools).toHaveTextContent('README.md:3: typo')
    expect(tools).toHaveTextContent('no such file')
    expect(screen.getByRole('button', { name: 'Load earlier' })).toBeInTheDocument()
    // The messages are read: the doorbell goes, the message is a card where it was sent, a plan answerable in place.
    const plan = msg('p1', MessageType.PLAN, 'w1', 'lead', 1000, 'the plan')
    act(() => {
      putMessages(host, plan)
      waitOn(host, plan)
      host.store.setState({ messageLoad: { r1: 'loaded' } })
    })
    expect(within(list).queryByText(/From the mesh/)).toBeNull()
    const card = await within(list).findByRole('article', { name: 'Plan from w1' })
    expect(within(card).getByRole('button', { name: 'Approve' })).toBeInTheDocument()
  })

  it('shows what the CLI wrote itself as an event, not the user\'s prompt', async () => {
    const read = vi.fn(async () => res([entry('u', TranscriptKind.USER, { text: 'fix it' }), entry('e', TranscriptKind.EVENT, { text: 'Background command "go test" completed (exit code 0)' })]))
    const { ui } = chat({ read })
    render(ui)
    const list = await screen.findByRole('list', { name: 'Conversation' })
    const event = within(list).getByText('Background command "go test" completed (exit code 0)')
    expect(event).toHaveAttribute('data-kind', 'event')
    expect(event.closest('[data-kind="user"]')).toBeNull()
  })

  it('shows when a prompt and a reply were said, muted and always, with the full date and time as its title', async () => {
    const at = new Date()
    at.setHours(14, 32, 0, 0)
    const old = new Date(2024, 0, 5, 9, 15)
    const read = vi.fn(async () => res([create(TranscriptEntrySchema, { id: 'u', kind: TranscriptKind.USER, text: 'fix it', time: timestampFromMs(old.getTime()) }), create(TranscriptEntrySchema, { id: 'a', kind: TranscriptKind.ASSISTANT, text: 'Done.', time: timestampFromMs(at.getTime()) })]))
    const { ui } = chat({ read })
    render(ui)
    const list = await screen.findByRole('list', { name: 'Conversation' })
    const reply = within(list).getByText('Done.').closest('[data-kind="assistant"]')! as HTMLElement
    const today = reply.querySelector('time')!
    expect(today).toHaveTextContent(/^0?2:32 PM$|^14:32$/)
    expect(today).toHaveAttribute('title', at.toLocaleString())
    const prompt = within(list).getByText('fix it').closest('[data-kind="user"]')! as HTMLElement
    expect(prompt.querySelector('time')).toHaveTextContent(/Jan 5, 2024/)
  })

  it('quotes a reply into the composer, copies it, and shimmers a tool run the agent is still at', async () => {
    const writeText = vi.fn(async () => {})
    Object.assign(navigator, { clipboard: { writeText } })
    const running = [...tail, entry('c3', TranscriptKind.TOOL_CALL, { tool: 'Edit', toolUseId: 't3' })]
    const { ui } = chat({ agent: { state: AgentState.WORKING }, read: vi.fn(async () => res(running)) })
    render(ui)
    const reply = (await screen.findByText('README.md')).closest('[data-kind="assistant"]')! as HTMLElement
    await userEvent.click(within(reply).getByRole('button', { name: 'Copy' }))
    expect(writeText).toHaveBeenCalledWith('Looking at **README.md**.')
    await userEvent.click(within(reply).getByRole('button', { name: 'Quote in a reply' }))
    await waitFor(() => expect(screen.getByRole('textbox', { name: 'Prompt' })).toHaveValue('> Looking at **README.md**.\n\n'))
    expect(screen.getByText(/^Ran 3 tools/)).toHaveAttribute('data-running', 'true')
  })

  it('reads earlier entries on request and puts them first', async () => {
    const read = vi.fn(async (req: { offset: bigint; backward: boolean }) => (req.backward && req.offset === 10n ? res([entry('old', TranscriptKind.USER, { text: 'the very first prompt' })], { startOffset: 0n, endOffset: 10n, atStart: true }) : res(tail)))
    const { ui } = chat({ read })
    render(ui)
    await userEvent.click(await screen.findByRole('button', { name: 'Load earlier' }))
    const first = (await screen.findAllByRole('listitem'))[0]!
    expect(first).toHaveTextContent('the very first prompt')
    expect(read).toHaveBeenLastCalledWith(expect.objectContaining({ offset: 10n, backward: true }))
    expect(screen.queryByRole('button', { name: 'Load earlier' })).toBeNull()
  })

  it('keeps the sending bubble and the pill\'s count when an earlier page of older prompts is loaded', async () => {
    const read = vi.fn(async (req: { offset: bigint; backward: boolean }) => (req.backward && req.offset === 10n ? res([entry('old1', TranscriptKind.USER, { text: 'an old prompt' }), entry('old2', TranscriptKind.ASSISTANT, { text: 'an old reply' })], { startOffset: 0n, endOffset: 10n, atStart: true }) : res(tail)))
    const { ui, promptAgent } = chat({ read })
    render(ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    const scroller = screen.getByTestId('chat')
    Object.defineProperty(scroller, 'scrollHeight', { configurable: true, value: 2000 })
    Object.defineProperty(scroller, 'clientHeight', { configurable: true, value: 400 })
    await userEvent.type(box, 'run the tests{Enter}')
    await waitFor(() => expect(promptAgent).toHaveBeenCalled())
    expect(await screen.findByRole('list', { name: 'Sending' })).toHaveTextContent('run the tests')
    // The reader scrolls up and loads the older page: older prompts end nothing, and are no news at the end.
    scroller.scrollTop = 0
    fireEvent.scroll(scroller)
    await userEvent.click(await screen.findByRole('button', { name: 'Load earlier' }))
    expect(await screen.findByText('an old prompt')).toBeInTheDocument()
    expect(screen.getByRole('list', { name: 'Sending' })).toHaveTextContent('run the tests')
    expect(screen.getByRole('button', { name: /Jump to the end/ })).toHaveTextContent(/^Jump to the end$/)
  })

  it('keeps following the end after a Load earlier that failed', async () => {
    const read = vi.fn(async (req: { offset: bigint; backward: boolean }) => {
      if (req.backward && req.offset === 10n) throw new Error('[unavailable] host busy')
      return res(tail)
    })
    const { ui, promptAgent } = chat({ read })
    render(ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    const scroller = screen.getByTestId('chat')
    Object.defineProperty(scroller, 'scrollHeight', { configurable: true, value: 2000 })
    Object.defineProperty(scroller, 'clientHeight', { configurable: true, value: 400 })
    scroller.scrollTop = 0
    fireEvent.scroll(scroller)
    await userEvent.click(await screen.findByRole('button', { name: 'Load earlier' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('host busy')
    await new Promise((r) => setTimeout(r, 150))
    await userEvent.type(box, 'go on{Enter}')
    await waitFor(() => expect(promptAgent).toHaveBeenCalled())
    await waitFor(() => expect(scroller.scrollTop).toBe(2000))
  })

  it('ends one bubble for each prompt the record gains, not both for the first', async () => {
    const entries = [...tail]
    const read = vi.fn(async () => res(entries))
    const { ui, promptAgent } = chat({ read })
    render(ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    await userEvent.type(box, 'first one{Enter}')
    await waitFor(() => expect(promptAgent).toHaveBeenCalledTimes(1))
    await userEvent.type(box, 'second one{Enter}')
    await waitFor(() => expect(promptAgent).toHaveBeenCalledTimes(2))
    expect(within(await screen.findByRole('list', { name: 'Sending' })).getAllByRole('listitem')).toHaveLength(2)
    // The record has the first only: one bubble left.
    entries.push(entry('u1', TranscriptKind.USER, { text: 'first one' }))
    await waitFor(() => expect(within(screen.getByRole('list', { name: 'Sending' })).getAllByRole('listitem')).toHaveLength(1), { timeout: 4000 })
    expect(screen.getByRole('list', { name: 'Sending' })).toHaveTextContent('second one')
  })

  it('reads the tail again when an earlier page does not join what is held', async () => {
    const read = vi.fn(async (req: { offset: bigint; backward: boolean }) => (req.backward && req.offset === 10n ? res([entry('x', TranscriptKind.USER, { text: 'from elsewhere' })], { startOffset: 0n, endOffset: 40n, atStart: true }) : res(tail)))
    const { ui } = chat({ read })
    render(ui)
    await userEvent.click(await screen.findByRole('button', { name: 'Load earlier' }))
    await waitFor(() => expect(read.mock.calls.filter(([r]) => r.backward && r.offset === -1n)).toHaveLength(2))
    expect(await screen.findByRole('list', { name: 'Conversation' })).toBeInTheDocument()
    expect(screen.queryByText('from elsewhere')).toBeNull()
  })

  it('follows the conversation when the agent does something, from where it stopped', async () => {
    const read = vi.fn(async (req: { offset: bigint; backward: boolean }) => (req.backward ? res(tail) : res([entry('n', TranscriptKind.ASSISTANT, { text: 'a new reply' })], { startOffset: 100n, endOffset: 150n })))
    const { ui, host } = chat({ read })
    render(ui)
    await screen.findByRole('list', { name: 'Conversation' })
    expect(screen.queryByText('a new reply')).toBeNull()
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.WORKING, stateDetail: 'Bash' } } })))
    expect(await screen.findByText('a new reply')).toBeInTheDocument()
    expect(read).toHaveBeenLastCalledWith(expect.objectContaining({ offset: 100n, backward: false }))
    expect(screen.getByTestId('chat-status')).toHaveTextContent('Working: Bash')
  })

  it('a forward read that was out while earlier entries came in adds to them instead of undoing them', async () => {
    const pending: Array<{ req: { offset: bigint; backward: boolean }; done: (r: ReturnType<typeof res>) => void }> = []
    let first = true // the tail is answered at once; every read after it waits to be answered
    const read = vi.fn((req: { offset: bigint; backward: boolean }) => {
      if (first) {
        first = false
        return Promise.resolve(res(tail))
      }
      return new Promise<ReturnType<typeof res>>((done) => pending.push({ req, done }))
    })
    const { ui, host } = chat({ read })
    render(ui)
    await screen.findByRole('list', { name: 'Conversation' })
    await userEvent.click(screen.getByRole('button', { name: 'Load earlier' }))
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, state: AgentState.WORKING, stateDetail: 'Bash' } } })))
    await waitFor(() => expect(pending).toHaveLength(2))
    const [earlier, later] = [pending.find((p) => p.req.backward)!, pending.find((p) => !p.req.backward)!]
    // The earlier page lands first, then the forward read that began before it did.
    await act(async () => earlier.done(res([entry('old', TranscriptKind.USER, { text: 'the very first prompt' })], { startOffset: 0n, endOffset: 10n, atStart: true })))
    await act(async () => later.done(res([entry('n', TranscriptKind.ASSISTANT, { text: 'a new reply' })], { startOffset: 100n, endOffset: 150n })))
    expect(await screen.findByText('a new reply')).toBeInTheDocument()
    expect(screen.getByText('the very first prompt')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Load earlier' })).toBeNull()
  })

  it('starts over when the conversation changes', async () => {
    const read = vi.fn(async (_req: { offset: bigint; backward: boolean }) => res(tail))
    const { ui, host } = chat({ read })
    render(ui)
    await screen.findByRole('list', { name: 'Conversation' })
    read.mockImplementation(async () => res([entry('x', TranscriptKind.USER, { text: 'after /clear' })], { sessionId: 's2' }))
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, sessionId: 's2' } } })))
    expect(await screen.findByText('after /clear')).toBeInTheDocument()
    expect(screen.queryByText('fix the typo')).toBeNull()
  })

  it('a read of the conversation it left does not free the way for a second read of the new one', async () => {
    const pending: Array<(r: ReturnType<typeof res>) => void> = []
    const read = vi.fn(() => new Promise<ReturnType<typeof res>>((r) => pending.push(r)))
    const { ui, host } = chat({ read })
    render(ui)
    await waitFor(() => expect(read).toHaveBeenCalledTimes(1))
    // The conversation changes while the first read is in flight: the new one's read starts, and is in flight too.
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, sessionId: 's2' } } })))
    await waitFor(() => expect(read).toHaveBeenCalledTimes(2))
    // The old read comes back, then an event asks for another read: it waits for the one in flight.
    await act(async () => pending[0]!(res([entry('old', TranscriptKind.USER, { text: 'stale' })])))
    act(() => host.store.setState((s) => ({ agents: { ...s.agents, w1: { ...s.agents.w1!, stateDetail: 'a' } } })))
    await new Promise((r) => setTimeout(r, 600))
    expect(read).toHaveBeenCalledTimes(2)
    await act(async () => pending[1]!(res(tail, { sessionId: 's2' })))
    expect(await screen.findByText('fix the typo')).toBeInTheDocument()
    expect(screen.queryByText('stale')).toBeNull()
  })

  it('types the prompt into the agent: Enter sends, Shift+Enter adds a line, the host\'s refusal is shown', async () => {
    const { ui, promptAgent } = chat()
    render(ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    await userEvent.type(box, 'first{Shift>}{Enter}{/Shift}second')
    expect(box).toHaveValue('first\nsecond')
    await userEvent.keyboard('{Enter}')
    await waitFor(() => expect(promptAgent).toHaveBeenCalledWith(expect.objectContaining({ agent: 'w1', text: 'first\nsecond' })))
    await waitFor(() => expect(box).toHaveValue(''))

    promptAgent.mockRejectedValueOnce(new Error("[failed_precondition] app-fix's input box holds a draft"))
    await userEvent.type(box, 'again{Enter}')
    expect(await screen.findByRole('alert')).toHaveTextContent("input box holds a draft")
    expect(box).toHaveValue('again') // kept to send again
  })

  it('keeps what was typed while a prompt was in flight, and only that', async () => {
    const { ui, promptAgent } = chat()
    let release = () => {}
    promptAgent.mockImplementationOnce(() => new Promise<object>((r) => (release = () => r({}))))
    render(ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    await userEvent.type(box, 'run tests{Enter}')
    await userEvent.type(box, ' and lint')
    await act(async () => release())
    await waitFor(() => expect(box).toHaveValue('and lint'))
  })

  it('says why it cannot be typed into: read-only device, a stopped agent, a prompt waiting in the terminal', async () => {
    const ro = chat({ readOnly: true })
    const { unmount } = render(ro.ui)
    expect(await screen.findByText(/This device is read-only/)).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Prompt' })).toBeDisabled()
    unmount()

    const gone = chat({ agent: { state: AgentState.RETIRED } })
    const second = render(gone.ui)
    expect(await screen.findByText(/The agent has stopped/)).toBeInTheDocument()
    expect(screen.getByRole('list', { name: 'Conversation' })).toBeInTheDocument() // its conversation can still be read
    second.unmount()

    const asking = chat({ agent: { state: AgentState.NEEDS_INPUT, needsInput: 1 } })
    render(asking.ui)
    await userEvent.click(await screen.findByRole('button', { name: 'Open the terminal' }))
    expect(asking.model.store.getState().tab).toBe('terminal')
  })

  it('queues what is sent while the agent works, shows it waiting, and Up takes the newest back to edit', async () => {
    const c = chat({ agent: { state: AgentState.WORKING } })
    const queued = create(QueuedPromptSchema, { id: 'q1', agentId: 'w1', text: 'after this', held: 'working' })
    c.promptAgent.mockResolvedValueOnce({ queued })
    render(c.ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    expect(box).toBeEnabled() // never refused for being busy
    await userEvent.type(box, 'after this{Enter}')
    const list = await screen.findByRole('region', { name: 'Queued prompts' })
    expect(within(list).getByText('after this')).toBeInTheDocument()
    expect(within(list).getByText(/Sent when it finishes its turn/)).toBeInTheDocument()
    expect(box).toHaveValue('')

    // Up in the empty box: the newest queued prompt comes back into it, and leaves the queue.
    c.withdrawPrompt.mockResolvedValueOnce({ prompt: queued })
    await userEvent.type(box, '{ArrowUp}')
    await waitFor(() => expect(box).toHaveValue('after this'))
    expect(c.withdrawPrompt).toHaveBeenCalledWith(expect.objectContaining({ agent: 'w1', promptId: '' }))
    expect(screen.queryByRole('region', { name: 'Queued prompts' })).not.toBeInTheDocument()
  })

  it('stops a working agent with Esc in the composer or the Stop button, and says when it did not stop', async () => {
    const c = chat({ agent: { state: AgentState.WORKING } })
    render(c.ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    await userEvent.type(box, '{Escape}')
    await waitFor(() => expect(c.interruptAgent).toHaveBeenCalledWith(expect.objectContaining({ agent: 'w1' })))
    c.interruptAgent.mockResolvedValueOnce({ stopped: false })
    await userEvent.click(screen.getByRole('button', { name: 'Stop the agent' }))
    expect(await screen.findByText(/hasn't stopped yet/)).toBeInTheDocument()
  })

  it('sends now ahead of a working agent turn with the button or Ctrl+Enter, and never for Copilot or an idle agent', async () => {
    // A CLI that is not now-first (claude and agy send now on Enter): its button is "Send now", Ctrl+Enter sends now.
    const c = chat({ agent: { state: AgentState.WORKING, kind: 'opencode' } })
    render(c.ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    expect(screen.getByRole('button', { name: 'Send now' })).toBeDisabled() // nothing written
    await userEvent.type(box, 'urgent')
    await userEvent.click(screen.getByRole('button', { name: 'Send now' }))
    await waitFor(() => expect(c.promptAgent).toHaveBeenLastCalledWith(expect.objectContaining({ agent: 'w1', text: 'urgent', sendNow: true })))
    await waitFor(() => expect(box).toHaveValue(''))
    await userEvent.type(box, 'again{Control>}{Enter}{/Control}')
    await waitFor(() => expect(c.promptAgent).toHaveBeenLastCalledWith(expect.objectContaining({ text: 'again', sendNow: true })))
    // The plain Queue keeps the old call.
    await userEvent.type(box, 'later')
    await userEvent.click(screen.getByRole('button', { name: 'Queue' }))
    await waitFor(() => expect(c.promptAgent).toHaveBeenLastCalledWith(expect.objectContaining({ text: 'later', sendNow: false })))
    // A refusal shows and leaves the text.
    c.promptAgent.mockRejectedValueOnce(new Error("[failed_precondition] draft: app-fix's input box holds a draft"))
    await userEvent.type(box, 'kept')
    await userEvent.click(screen.getByRole('button', { name: 'Send now' }))
    expect(await screen.findByText(/holds a draft/)).toBeInTheDocument()
    expect(box).toHaveValue('kept')
  })

  it('offers no Send now to an idle agent or a Copilot one', async () => {
    const idle = chat()
    const { unmount } = render(idle.ui)
    await screen.findByRole('textbox', { name: 'Prompt' })
    expect(screen.queryByRole('button', { name: 'Send now' })).not.toBeInTheDocument()
    unmount()
    const co = chat({ agent: { state: AgentState.WORKING, kind: 'copilot' } })
    render(co.ui)
    await screen.findByRole('textbox', { name: 'Prompt' })
    expect(screen.queryByRole('button', { name: 'Send now' })).not.toBeInTheDocument()
  })

  it('editing a queued prompt puts it after what is being written, never over it', async () => {
    const c = chat({ agent: { state: AgentState.WORKING } })
    const q = create(QueuedPromptSchema, { id: 'q1', agentId: 'w1', text: 'old idea', held: 'working' })
    c.listPrompts.mockResolvedValue({ prompts: [q] })
    c.withdrawPrompt.mockResolvedValueOnce({ prompt: q })
    render(c.ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    await userEvent.type(box, 'new thought')
    const list = await screen.findByRole('region', { name: 'Queued prompts' })
    await userEvent.click(within(list).getByRole('button', { name: 'Edit the queued prompt' }))
    await waitFor(() => expect(box).toHaveValue('new thought\n\nold idea'))
  })

  it('offers no Stop for a CLI whose interrupt key the host doesn\'t know, and Up twice takes back one prompt', async () => {
    const c = chat({ agent: { state: AgentState.WORKING, kind: 'agy' } })
    c.listPrompts.mockResolvedValue({ prompts: [create(QueuedPromptSchema, { id: 'q1', agentId: 'w1', text: 'one', held: 'working' }), create(QueuedPromptSchema, { id: 'q2', agentId: 'w1', text: 'two', held: 'working' })] })
    let release: (v: object) => void = () => {}
    c.withdrawPrompt.mockImplementationOnce(() => new Promise((r) => (release = r)))
    render(c.ui)
    const box = await screen.findByRole('textbox', { name: 'Prompt' })
    await screen.findByRole('region', { name: 'Queued prompts' })
    expect(screen.queryByRole('button', { name: 'Stop the agent' })).not.toBeInTheDocument()
    await userEvent.type(box, '{Escape}')
    expect(c.interruptAgent).not.toHaveBeenCalled()
    // Two presses while the first take-back is out: one call.
    await userEvent.type(box, '{ArrowUp}{ArrowUp}')
    expect(c.withdrawPrompt).toHaveBeenCalledTimes(1)
    release({ prompt: create(QueuedPromptSchema, { id: 'q2', agentId: 'w1', text: 'two' }) })
    await waitFor(() => expect(box).toHaveValue('two'))
  })

  it('reads the queue again when it changed while the first listing was out', async () => {
    const c = chat({ agent: { state: AgentState.WORKING } })
    let release: (v: { prompts: QueuedPrompt[] }) => void = () => {}
    c.listPrompts.mockImplementationOnce(() => new Promise((r) => (release = r)))
    c.listPrompts.mockResolvedValueOnce({ prompts: [create(QueuedPromptSchema, { id: 'q1', agentId: 'w1', text: 'old', held: 'working' }), create(QueuedPromptSchema, { id: 'q2', agentId: 'w1', text: 'new', held: 'working' })] })
    render(c.ui)
    await waitFor(() => expect(c.listPrompts).toHaveBeenCalledTimes(1))
    act(() => c.host.store.setState(addPrompt(create(QueuedPromptSchema, { id: 'q2', agentId: 'w1', text: 'new' }))))
    release({ prompts: [create(QueuedPromptSchema, { id: 'q1', agentId: 'w1', text: 'old' })] })
    const list = await screen.findByRole('region', { name: 'Queued prompts' })
    await waitFor(() => expect(within(list).getByText('old')).toBeInTheDocument())
    expect(c.listPrompts).toHaveBeenCalledTimes(2)
  })

  it('a taken-back prompt that was typed meanwhile says so', async () => {
    const c = chat({ agent: { state: AgentState.WORKING } })
    c.listPrompts.mockResolvedValue({ prompts: [create(QueuedPromptSchema, { id: 'q1', agentId: 'w1', text: 'late', held: 'working' })] })
    c.withdrawPrompt.mockRejectedValueOnce(new Error('[failed_precondition] that prompt is no longer waiting: it was typed into app-fix\'s terminal'))
    render(c.ui)
    const list = await screen.findByRole('region', { name: 'Queued prompts' })
    await userEvent.click(within(list).getByRole('button', { name: 'Remove the queued prompt' }))
    expect(await screen.findByText(/no longer waiting/)).toBeInTheDocument()
  })

  it('offers Send anyway on a prompt held by a draft, naming the draft, and drops the prompt once it was sent', async () => {
    const c = chat({ agent: { state: AgentState.IDLE } })
    const q = create(QueuedPromptSchema, { id: 'q1', agentId: 'w1', text: 'my prompt', held: 'draft', heldText: 'half a thou' })
    c.listPrompts.mockResolvedValue({ prompts: [q] })
    render(c.ui)
    const list = await screen.findByRole('region', { name: 'Queued prompts' })
    expect(within(list).getByText(/Clear it in the terminal, or send this anyway/)).toBeInTheDocument()
    await userEvent.click(within(list).getByRole('button', { name: 'Send anyway' }))
    const dialog = await screen.findByRole('dialog', { name: 'Send over the draft?' })
    expect(dialog).toHaveTextContent('half a thou')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Send anyway' }))
    await waitFor(() => expect(c.sendPromptAnyway).toHaveBeenCalledWith(expect.objectContaining({ agent: 'w1', promptId: 'q1', draft: 'half a thou' })))
    await waitFor(() => expect(screen.queryByRole('region', { name: 'Queued prompts' })).not.toBeInTheDocument())
  })

  it('shows the host\'s refusal of Send anyway (the draft changed, someone types) and keeps the prompt queued', async () => {
    const c = chat({ agent: { state: AgentState.IDLE } })
    c.listPrompts.mockResolvedValue({ prompts: [create(QueuedPromptSchema, { id: 'q1', agentId: 'w1', text: 'my prompt', held: 'draft', heldText: 'half a thou' })] })
    c.sendPromptAnyway.mockRejectedValueOnce(new Error('[failed_precondition] someone is typing in app-fix\'s terminal: try again when they stop'))
    render(c.ui)
    const list = await screen.findByRole('region', { name: 'Queued prompts' })
    await userEvent.click(within(list).getByRole('button', { name: 'Send anyway' }))
    const dialog = await screen.findByRole('dialog', { name: 'Send over the draft?' })
    await userEvent.click(within(dialog).getByRole('button', { name: 'Send anyway' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('someone is typing')
    expect(screen.getByRole('region', { name: 'Queued prompts', hidden: true })).toBeInTheDocument()
  })

  it('offers no Send anyway for another hold, without the draft text, or to a read-only device', async () => {
    const c = chat({ agent: { state: AgentState.WORKING } })
    c.listPrompts.mockResolvedValue({ prompts: [create(QueuedPromptSchema, { id: 'q1', agentId: 'w1', text: 'a', held: 'working' }), create(QueuedPromptSchema, { id: 'q2', agentId: 'w1', text: 'b', held: 'draft' })] })
    render(c.ui)
    const list = await screen.findByRole('region', { name: 'Queued prompts' })
    expect(within(list).queryByRole('button', { name: 'Send anyway' })).not.toBeInTheDocument()
  })

  it('tells the user a CLI has no record to read, and still takes prompts', async () => {
    const { ui } = chat({ read: vi.fn(async () => res([], { supported: false })) })
    render(ui)
    expect(await screen.findByText(/reads no record of a/)).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Prompt' })).toBeEnabled()
  })
})
