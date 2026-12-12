import { create, fromJson, type JsonValue } from '@bufbuild/protobuf'
import { ValueSchema } from '@bufbuild/protobuf/wkt'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { DesktopApi } from '../shared/api'
import { DraftView } from './components/draft-view'
import { LaunchOptions } from './components/launch-options'
import { SuperProjectDialog } from './components/super-project-dialog'
import { AppContext } from './context'
import { ListProjectsResponseSchema, ProjectSchema } from './gen/agentmesh/v1/mesh_pb'
import { AgentRole, AgentSchema, AgentState, RunSchema, RunStatus, SettingSchema$ } from './gen/agentmesh/v1/types_pb'
import { createAppModel, type HostRuntime } from './model'
import { createHostStore } from './store'
import { draftProject, saveChoice } from './drafts'

afterEach(() => {
  cleanup()
  localStorage.clear()
})

/** One ready host with a lead in a run, a recording client and the app model. */
function setup(settings: Record<string, unknown> = {}) {
  const store = createHostStore()
  store.setState({
    conn: { kind: 'ready', hello: { capabilities: [] } as never },
    synced: true,
    runs: { r1: create(RunSchema, { id: 'r1', title: 'ship it', status: RunStatus.OPEN }) },
    agents: { lead: create(AgentSchema, { id: 'lead', name: 'app-lead', runId: 'r1', repo: '/p/app', kind: 'claude', role: AgentRole.ROOT, state: AgentState.IDLE }) },
    settings: Object.fromEntries(Object.entries(settings).map(([key, v]) => [key, create(SettingSchema$, { key, isSet: true, value: fromJson(ValueSchema, v as JsonValue) })])),
    daemon: { capabilities: ['clis'], clis: ['claude', 'agy'] } as never,
  })
  const client = {
    startRun: vi.fn(async (_r: unknown) => ({ run: { id: 'r9' } })),
    spawnAgent: vi.fn(async (_r: unknown) => ({ agent: { id: 'a9', runId: 'r9' } })),
    stopRun: vi.fn(async (_r: unknown) => ({})),
    promptAgent: vi.fn(async (_r: unknown) => ({})),
    setSetting: vi.fn(async (_r: unknown) => ({})),
    checkModels: vi.fn(async (_r: unknown) => ({ kinds: [] })),
    listProjects: vi.fn(async (_r: unknown) =>
      create(ListProjectsResponseSchema, { projects: [create(ProjectSchema, { name: 'app', path: '/p/app' }), create(ProjectSchema, { name: 'web', path: '/p/web' })] }),
    ),
  }
  const host = { info: { id: 'h1', name: 'home', kind: 'state-dir', target: '/s' }, store, client, connection: { stop: vi.fn() }, loadMessages: vi.fn(), stop: vi.fn() } as unknown as HostRuntime
  const api = { hosts: { list: async () => [], remove: vi.fn(), fixed: false }, request: vi.fn(), links: { take: async () => undefined, onOpen: vi.fn(() => () => {}) }, shell: { notify: vi.fn(), setWaiting: vi.fn(), configure: vi.fn(), onNotificationClick: vi.fn(() => () => {}) }, recorder: { systemAudio: async () => ({ method: 'none' as const }), state: vi.fn(), onStopRequest: vi.fn(() => () => {}) } } as unknown as DesktopApi
  const model = createAppModel(api)
  model.store.setState({ loaded: true, hosts: [host], hostId: 'h1' })
  const wrap = (ui: React.ReactNode) => <AppContext.Provider value={model}>{ui}</AppContext.Provider>
  return { model, client, host, wrap }
}

describe('sendDraft', () => {
  it('starts a lead on its first message: a run titled from it by the host, then the lead with the message as its task and the launch options', async () => {
    const { model, client } = setup()
    act(() => model.openDraft('h1', { role: 'lead', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    await act(() => model.sendDraft(draft!, { text: 'ship the cart\nand the checkout', kind: 'claude', model: 'opus', effort: 'high', launch: ['--chrome'], base: 'origin/feat' }))
    expect(client.startRun).toHaveBeenCalledWith(expect.objectContaining({ title: 'ship the cart', autoTitle: true }))
    expect(client.spawnAgent).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r9', repo: '/p/app', role: AgentRole.ROOT, slug: 'lead', kind: 'claude', model: 'opus', effort: 'high', task: 'ship the cart\nand the checkout', plain: false, base: 'origin/feat', launch: { args: ['--chrome'] } }))
    expect(client.promptAgent).not.toHaveBeenCalled()
    expect(model.store.getState()).toMatchObject({ agentId: 'a9', drafts: {} })
  })

  it('starts a worker in the run it was opened for, with no run of its own', async () => {
    const { model, client } = setup()
    act(() => model.openDraft('h1', { role: 'worker', runId: 'r1', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    await act(() => model.sendDraft(draft!, { text: 'Fix the cart bug', kind: 'claude' }))
    expect(client.startRun).not.toHaveBeenCalled()
    expect(client.spawnAgent).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r1', role: AgentRole.WORKER, slug: 'fix-the-cart-bug', task: 'Fix the cart bug' }))
  })

  it('starts a super project\'s agent at the group', async () => {
    const { model, client } = setup()
    act(() => model.openDraft('h1', { role: 'lead', group: 'shop' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    await act(() => model.sendDraft(draft!, { text: 'plan it', kind: 'claude' }))
    expect(client.spawnAgent).toHaveBeenCalledWith(expect.objectContaining({ group: 'shop', repo: '' }))
  })

  it('keeps a plain agent that started when only its first prompt is refused: told, not undone (its run is not stopped)', async () => {
    const { model, client } = setup()
    client.promptAgent.mockRejectedValueOnce(new Error('[failed_precondition] the agent is gone'))
    act(() => model.openDraft('h1', { role: 'agent', kind: 'claude', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    await act(() => model.sendDraft(draft!, { text: 'hi', kind: 'claude' }))
    expect(client.stopRun).not.toHaveBeenCalled()
    expect(model.store.getState()).toMatchObject({ agentId: 'a9', drafts: {} })
    expect(model.store.getState().notices.at(-1)?.text).toContain('first message was not sent: the agent is gone')
  })

  it('refuses a draft that is gone and ignores an empty message', async () => {
    const { model, client } = setup()
    await expect(model.sendDraft('draft:99', { text: 'x', kind: 'claude' })).rejects.toThrow('That chat is gone')
    act(() => model.openDraft('h1', { role: 'lead', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    await act(() => model.sendDraft(draft!, { text: '  ', kind: 'claude' }))
    expect(client.startRun).not.toHaveBeenCalled()
  })
})

describe('DraftView', () => {
  it('sends the first message once, with the launch options chosen in its dialog, and keeps the choice for the project', async () => {
    const { model, client, host, wrap } = setup()
    act(() => model.openDraft('h1', { role: 'lead', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    render(wrap(<DraftView host={host} draftId={draft!} />))
    expect(screen.getByRole('heading', { name: 'New lead' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Launch options' }))
    await userEvent.click(await screen.findByRole('checkbox', { name: /--chrome/ }))
    await userEvent.type(screen.getByRole('textbox', { name: 'Other arguments' }), '--add-dir "/my repo"')
    await userEvent.click(screen.getByRole('button', { name: 'Done' }))
    await userEvent.type(screen.getByRole('textbox', { name: 'Prompt' }), 'do it')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(client.spawnAgent).toHaveBeenCalledTimes(1))
    expect(client.spawnAgent).toHaveBeenCalledWith(expect.objectContaining({ task: 'do it', launch: { args: ['--chrome', '--add-dir', '/my repo'] } }))
    // Nothing was kept for the project unless asked.
    expect(client.setSetting).not.toHaveBeenCalled()
    expect(JSON.parse(localStorage.getItem('agent-mesh.draft-choice.v1') ?? '{}')).not.toEqual({})
  })

  it('does not start a plain agent of one CLI on the model another CLI was last chosen with in the project', async () => {
    const { model, client, host, wrap } = setup()
    act(() => model.openDraft('h1', { role: 'agent', kind: 'agy', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    saveChoice(draftProject(model.store.getState().drafts[draft!]!), { kind: 'claude', model: 'opus', effort: 'high' })
    render(wrap(<DraftView host={host} draftId={draft!} />))
    await userEvent.type(screen.getByRole('textbox', { name: 'Prompt' }), 'hi')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(client.spawnAgent).toHaveBeenCalledTimes(1))
    expect(client.spawnAgent).toHaveBeenCalledWith(expect.objectContaining({ kind: 'agy', model: '', effort: '' }))
  })

  it('puts the started agent and its run in the host\'s state before it opens the tab', async () => {
    const { model, host } = setup()
    act(() => model.openDraft('h1', { role: 'lead', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    await act(() => model.sendDraft(draft!, { text: 'go', kind: 'claude' }))
    expect(host.store.getState().agents.a9).toBeDefined()
    expect(host.store.getState().runs.r9).toBeDefined()
  })

  it('keeps the project\'s list only when Apply is pressed, not when the dialog is cancelled', async () => {
    const { model, client, host, wrap } = setup()
    act(() => model.openDraft('h1', { role: 'lead', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    render(wrap(<DraftView host={host} draftId={draft!} />))
    await userEvent.click(screen.getByRole('button', { name: 'Launch options' }))
    await userEvent.click(screen.getByRole('checkbox', { name: /--chrome/ }))
    await userEvent.click(screen.getByRole('checkbox', { name: /every claude agent in this project/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await userEvent.type(screen.getByRole('textbox', { name: 'Prompt' }), 'go')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(client.spawnAgent).toHaveBeenCalledTimes(1))
    expect(client.setSetting).not.toHaveBeenCalled()
  })

  it('shows the host\'s refusal and keeps the draft with its text when the start fails', async () => {
    const { model, client, host, wrap } = setup()
    client.spawnAgent.mockRejectedValueOnce(new Error('[failed_precondition] the host is at its agent cap'))
    act(() => model.openDraft('h1', { role: 'agent', kind: 'claude', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    render(wrap(<DraftView host={host} draftId={draft!} />))
    await userEvent.type(screen.getByRole('textbox', { name: 'Prompt' }), 'hi')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('at its agent cap')
    expect(screen.getByRole('textbox', { name: 'Prompt' })).toHaveValue('hi')
    expect(client.stopRun).toHaveBeenCalledWith(expect.objectContaining({ runId: 'r9' }))
    expect(model.store.getState().drafts[draft!]).toBeDefined()
  })

  it('remembers the options for the project when asked, and starts with the project\'s list when none is chosen', async () => {
    const { model, client, host, wrap } = setup({ 'launch.projects': { '/p/app': { claude: ['--chrome'] } } })
    act(() => model.openDraft('h1', { role: 'lead', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    render(wrap(<DraftView host={host} draftId={draft!} />))
    // The project's list shows on the button as a dot and in its label.
    expect(screen.getByRole('button', { name: 'Launch options' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Launch options' }))
    await userEvent.click(screen.getByRole('checkbox', { name: /--chrome/ }))
    await userEvent.click(screen.getByRole('checkbox', { name: /every claude agent in this project/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Done' }))
    await userEvent.type(screen.getByRole('textbox', { name: 'Prompt' }), 'go')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(client.setSetting).toHaveBeenCalledWith(expect.objectContaining({ key: 'launch.projects' })))
    expect(client.spawnAgent).toHaveBeenCalledWith(expect.objectContaining({ launch: { args: [] } }))
  })

  it('chooses the CLI and its model in one cascading menu: the CLIs first, a model of another CLI sets both, and the effort is a submenu', async () => {
    const { model, client, host, wrap } = setup({ 'tiers.claude.strong.model': ['opus', 'sonnet'] })
    client.checkModels.mockResolvedValue({ kinds: [{ kind: 'agy', listed: [{ family: 'neon' }] }] } as never)
    act(() => model.openDraft('h1', { role: 'lead', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    render(wrap(<DraftView host={host} draftId={draft!} />))
    const chip = screen.getByRole('button', { name: /^Model: claude/ })
    await userEvent.click(chip)
    // The top level is the CLIs (no model rows), with the current one's model as a hint.
    expect((await screen.findAllByRole('menuitem')).map((m) => m.textContent)).toEqual(['Claude' + 'CLI default', 'agy', 'Effort' + 'Default'])
    await userEvent.hover(screen.getByRole('menuitem', { name: /^agy/ }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: 'Neon' }))
    expect(screen.getByRole('button', { name: 'Model: agy · neon' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /^Model: agy/ }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /^Effort/ }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: 'High' }))
    expect(screen.getByRole('button', { name: 'Model: agy · neon · high' })).toBeInTheDocument()
    await userEvent.type(screen.getByRole('textbox', { name: 'Prompt' }), 'go')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(client.spawnAgent).toHaveBeenCalledTimes(1))
    expect(client.spawnAgent).toHaveBeenCalledWith(expect.objectContaining({ kind: 'agy', model: 'neon', effort: 'high' }))
  })

  it('lists the models Claude\'s tiers try, which the host\'s own list does not have', async () => {
    const { model, host, wrap } = setup({ 'tiers.claude.strong.model': ['opus', 'sonnet'] })
    act(() => model.openDraft('h1', { role: 'lead', repo: '/p/app' }))
    const [draft] = Object.keys(model.store.getState().drafts)
    render(wrap(<DraftView host={host} draftId={draft!} />))
    await userEvent.click(screen.getByRole('button', { name: /^Model: claude/ }))
    await userEvent.hover(await screen.findByRole('menuitem', { name: /^Claude/ }))
    expect((await screen.findAllByRole('menuitemradio')).map((r) => r.textContent)).toEqual(['Default' + 'the CLI\'s own', 'Opus', 'Sonnet'])
  })

  it('says so when the chat is gone', () => {
    const { host, wrap } = setup()
    render(wrap(<DraftView host={host} draftId="draft:404" />))
    expect(screen.getByText('That chat is gone.')).toBeInTheDocument()
  })
})

describe('SuperProjectDialog', () => {
  it('saves the repos picked with the one it was opened from as projects.groups, and refuses a name taken or a single repo', async () => {
    const { model, client, host, wrap } = setup({ 'projects.groups': { old: ['/p/a', '/p/b'] } })
    act(() => model.openSuperProject('h1', '/p/app'))
    render(wrap(<SuperProjectDialog host={host} repo="/p/app" />))
    // The repo it was opened from is not offered again; the other is.
    expect(await screen.findByRole('checkbox', { name: /web/ })).toBeInTheDocument()
    expect(screen.queryByRole('checkbox', { name: /^app/ })).toBeNull()
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled()
    await userEvent.type(screen.getByRole('textbox', { name: 'Name' }), 'old')
    await userEvent.click(screen.getByRole('checkbox', { name: /web/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Create' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('There is a super project old already')
    expect(client.setSetting).not.toHaveBeenCalled()
    await userEvent.clear(screen.getByRole('textbox', { name: 'Name' }))
    await userEvent.type(screen.getByRole('textbox', { name: 'Name' }), 'shop')
    await userEvent.click(screen.getByRole('button', { name: 'Create' }))
    await waitFor(() => expect(client.setSetting).toHaveBeenCalledTimes(1))
    expect(client.setSetting.mock.calls[0]![0]).toMatchObject({ key: 'projects.groups' })
    expect(model.store.getState().superFor).toBeUndefined()
  })
})

describe('LaunchOptions', () => {
  it('shows the host\'s refusal in the dialog and stays open; a refused flag is not lost, and an unclosed quote is caught before the host is asked', async () => {
    const onApply = vi.fn(async (_a: string[]) => {
      throw new Error('[invalid_argument] --model is set by the host')
    })
    render(<LaunchOptions kind="claude" value={['--chrome']} applyLabel="Restart with these" onApply={onApply} />)
    await userEvent.click(screen.getByRole('button', { name: 'Launch options' }))
    // The current list opens as it is: the flag ticked, the rest in the field.
    expect(screen.getByRole('checkbox', { name: /--chrome/ })).toBeChecked()
    await userEvent.type(screen.getByRole('textbox', { name: 'Other arguments' }), '--x "open')
    await userEvent.click(screen.getByRole('button', { name: 'Restart with these' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('A quote is not closed')
    expect(onApply).not.toHaveBeenCalled()
    await userEvent.clear(screen.getByRole('textbox', { name: 'Other arguments' }))
    await userEvent.type(screen.getByRole('textbox', { name: 'Other arguments' }), '--model x')
    await userEvent.click(screen.getByRole('button', { name: 'Restart with these' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('--model is set by the host')
    expect(onApply).toHaveBeenCalledWith(['--chrome', '--model', 'x'])
    expect(screen.getByRole('dialog', { name: 'Launch options' })).toBeInTheDocument()
  })
})
