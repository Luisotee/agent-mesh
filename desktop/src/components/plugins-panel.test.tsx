import { create } from '@bufbuild/protobuf'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { InstallPluginResponseSchema, ListPluginsResponseSchema, PluginSchema } from '@/gen/agentmesh/v1/plugin_pb'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import type { HostRuntime } from '@/model'
import { createHostStore } from '@/store'
import { PluginsPanel } from './plugins-panel'

function fixture(actor: ActorClass = ActorClass.DEVICE) {
  const store = createHostStore()
  store.setState({ daemon: { actor: { class: actor } } as never })
  const state = {
    plugins: [
      create(PluginSchema, { name: 'agent-mesh', description: 'The mesh skills', builtin: true, skills: ['delegate', 'self-review'] }),
      create(PluginSchema, { name: 'extras', description: 'Extra profiles', source: 'https://example.com/extras.git', commit: 'abcdef1234567890', profiles: ['fast'], error: 'bad manifest' }),
    ],
  }
  const client = {
    listPlugins: vi.fn(async () => create(ListPluginsResponseSchema, { plugins: state.plugins })),
    installPlugin: vi.fn(async (req: { source: string }) => {
      const plugin = create(PluginSchema, { name: 'fresh', source: req.source })
      state.plugins = [...state.plugins, plugin]
      return create(InstallPluginResponseSchema, { plugin })
    }),
    removePlugin: vi.fn(async (req: { name: string }) => {
      state.plugins = state.plugins.filter((p) => p.name !== req.name)
      return { name: req.name }
    }),
  }
  const host = { info: { id: 'h1', name: 'home' }, client, store } as unknown as HostRuntime
  return { host, client }
}

describe('PluginsPanel', () => {
  it('lists the plugins to a read-only device with no install form and no remove', async () => {
    const { host } = fixture(ActorClass.READ_ONLY_DEVICE)
    render(<PluginsPanel host={host} />)
    expect(await screen.findByTestId('plugin-extras')).toHaveTextContent('Not loaded: bad manifest')
    expect(screen.queryByRole('button', { name: 'Install' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Remove extras' })).toBeNull()
  })

  it('lists each plugin with what it adds and where it came from, and offers remove only for an installed one', async () => {
    const { host } = fixture()
    render(<PluginsPanel host={host} />)
    const builtin = await screen.findByTestId('plugin-agent-mesh')
    expect(builtin).toHaveTextContent('Built in')
    expect(builtin).toHaveTextContent('2 skills')
    expect(within(builtin).queryByRole('button')).toBeNull()
    const extras = screen.getByTestId('plugin-extras')
    expect(extras).toHaveTextContent('abcdef1')
    expect(extras).toHaveTextContent('Not loaded: bad manifest')
    expect(within(extras).getByRole('button', { name: 'Remove extras' })).toBeInTheDocument()
  })

  it('installs from a source and a ref, then lists the new plugin', async () => {
    const { host, client } = fixture()
    render(<PluginsPanel host={host} />)
    await screen.findByTestId('plugin-extras')
    expect(screen.getByRole('button', { name: 'Install' })).toBeDisabled()
    await userEvent.type(screen.getByLabelText('Plugin source'), 'https://example.com/fresh.git')
    await userEvent.type(screen.getByLabelText('Plugin ref'), 'v2')
    await userEvent.click(screen.getByRole('button', { name: 'Install' }))
    expect(client.installPlugin).toHaveBeenCalledWith(expect.objectContaining({ source: 'https://example.com/fresh.git', ref: 'v2' }))
    expect(await screen.findByTestId('plugin-fresh')).toBeInTheDocument()
    expect(screen.getByLabelText('Plugin source')).toHaveValue('')
  })

  it("shows the host's refusal of an install", async () => {
    const { host, client } = fixture()
    client.installPlugin.mockRejectedValue(new Error('[invalid_argument] no plugin.json'))
    render(<PluginsPanel host={host} />)
    await screen.findByTestId('plugin-extras')
    await userEvent.type(screen.getByLabelText('Plugin source'), '/nope')
    await userEvent.click(screen.getByRole('button', { name: 'Install' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('no plugin.json')
  })

  it('removes a plugin after a confirmation', async () => {
    const { host, client } = fixture()
    render(<PluginsPanel host={host} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Remove extras' }))
    expect(client.removePlugin).not.toHaveBeenCalled()
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Remove' }))
    expect(client.removePlugin).toHaveBeenCalledWith(expect.objectContaining({ name: 'extras' }))
    await waitFor(() => expect(screen.queryByTestId('plugin-extras')).toBeNull())
  })
})
