import { create } from '@bufbuild/protobuf'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { SchedulesPanel } from './components/schedules-panel'
import { AppContext } from './context'
import {
  DisableScheduleResponseSchema,
  EnableScheduleResponseSchema,
  ListSchedulesResponseSchema,
  ScheduleCronSchema,
  ScheduleMode,
  ScheduleSchema,
  ScheduleTargetSchema,
} from './gen/agentmesh/v1/schedule_pb'
import type { HostRuntime } from './model'
import { createAppModel } from './model'
import { createHostStore } from './store'

function fixture() {
  const store = createHostStore()
  store.setState({ daemon: { capabilities: ['schedules'] } as never })
  const schedule = (enabled: boolean) =>
    create(ScheduleSchema, {
      id: 's1',
      name: 'nightly audit',
      enabled,
      trigger: { trigger: { case: 'cron', value: create(ScheduleCronSchema, { spec: '0 9 * * *' }) } },
      target: create(ScheduleTargetSchema, { mode: ScheduleMode.RUN, title: 'audit', repo: '/shop-api', task: 'audit it' }),
    })
  let enabled = true
  const client = {
    listSchedules: vi.fn(async () => create(ListSchedulesResponseSchema, { schedules: [schedule(enabled)] })),
    disableSchedule: vi.fn(async (_req: { id: string }) => {
      enabled = false
      return create(DisableScheduleResponseSchema, { schedule: schedule(false) })
    }),
    enableSchedule: vi.fn(async (_req: { id: string }) => create(EnableScheduleResponseSchema, { schedule: schedule(true) })),
  }
  const host = { info: { id: 'h', name: 'home', kind: 'state-dir', target: '/s' }, store, client } as unknown as HostRuntime
  const model = createAppModel({ hosts: { list: async () => [], fixed: false }, shell: { notify: vi.fn(), setWaiting: vi.fn(), configure: vi.fn(), onNotificationClick: vi.fn(() => () => {}) } } as never)
  return { client, ui: <AppContext.Provider value={model}><SchedulesPanel host={host} /></AppContext.Provider> }
}

describe('SchedulesPanel', () => {
  it('lists a schedule with its trigger and target, and disables it', async () => {
    const { ui, client } = fixture()
    render(ui)
    const row = (await screen.findByText('nightly audit')).closest('li')!
    expect(row).toHaveTextContent('cron 0 9 * * *')
    expect(row).toHaveTextContent('run "audit" in /shop-api')
    await userEvent.click(screen.getByRole('button', { name: 'Disable' }))
    await waitFor(() => expect(client.disableSchedule).toHaveBeenCalledTimes(1))
    expect(client.disableSchedule.mock.calls[0]?.[0]).toMatchObject({ id: 's1' })
    expect(await screen.findByRole('button', { name: 'Enable' })).toBeInTheDocument()
  })

  it('shows the form to make one', async () => {
    const { ui } = fixture()
    render(ui)
    await screen.findByText('nightly audit')
    await userEvent.click(screen.getByRole('button', { name: 'New schedule' }))
    expect(screen.getByRole('button', { name: 'Create' })).toBeInTheDocument()
    expect(screen.getByPlaceholderText('America/Sao_Paulo')).toBeInTheDocument()
  })
})
