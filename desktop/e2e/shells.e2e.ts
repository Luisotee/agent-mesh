import { mkdirSync, mkdtempSync, rmSync } from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { expect, test, beforeAll, afterAll } from 'vitest'
import { AgentRole } from '../src/gen/agentmesh/v1/types_pb'
import { launchApp, openFromSidebar, type App } from './electron'
import { buildBinaries, makeHost, until, type Host } from './harness'

let host: Host
let app: App
let bins: string
const shots = path.resolve(import.meta.dirname, '../test-results')

beforeAll(async () => {
  bins = mkdtempSync(path.join(os.tmpdir(), 'amd-bins-'))
  buildBinaries(bins)
  host = makeHost(bins)
  await host.start()
  mkdirSync(shots, { recursive: true })
  app = await launchApp({ state: host.state, home: host.home })
})

afterAll(async () => {
  await app?.stop()
  await host?.dispose()
  if (bins) rmSync(bins, { recursive: true, force: true })
})

test('a project shell: + › New terminal, typing, close and keep it running, open it again, survive the daemon, end it', async () => {
  const { page } = app
  await page.getByRole('status', { name: 'Host local, ready' }).waitFor()
  // The project exists once an agent works in it: a lead, opened from the sidebar, gives the tab bar its project.
  const { run } = await host.client().startRun({ title: 'shell run' })
  await host.client().spawnAgent({ runId: run!.id, repo: host.repo, slug: 'lead', role: AgentRole.ROOT, kind: 'claude', tier: 'mid' })
  await openFromSidebar(page, 'repo-lead')
  await page.getByRole('article', { name: 'repo-lead' }).waitFor()
  await page.getByRole('button', { name: 'Hide the side panel' }).click().catch(() => {})

  const tabs = page.getByRole('tablist', { name: 'Open agents' })
  await page.getByRole('button', { name: 'New in repo' }).click()
  await page.getByRole('menuitem', { name: 'New terminal' }).click()
  const tab = tabs.getByRole('tab', { name: 'Terminal' })
  await tab.waitFor()
  const panel = page.getByRole('article', { name: 'Terminal in repo' })
  const status = panel.getByTestId('terminal-status')
  const screen = panel.locator('.xterm-rows')
  await expect.poll(() => status.innerText(), { timeout: 20_000 }).toBe('Live')
  await panel.getByTestId('terminal').click()
  await page.keyboard.type('echo cwd=$(pwd) sum=$((6*7))')
  await page.keyboard.press('Enter')
  await expect.poll(() => screen.innerText(), { timeout: 20_000 }).toContain(`cwd=${host.repo} sum=42`)
  await page.screenshot({ path: path.join(shots, 'project-shell.png') })

  // Scrollback: output taller than the window scrolls with the mouse wheel (xterm's viewport is the scrollbar), and the wheel never types.
  const term = panel.getByTestId('terminal')
  await page.keyboard.type('seq 1 400')
  await page.keyboard.press('Enter')
  await expect.poll(() => screen.innerText(), { timeout: 20_000 }).toContain('400')
  // Another tab and back: the terminal keeps its scrollback (a remount is repainted from the visible screen only).
  await tabs.getByRole('tab', { name: /repo-lead/ }).click()
  await tabs.getByRole('tab', { name: 'Terminal' }).click()
  await expect.poll(() => status.innerText(), { timeout: 20_000 }).toBe('Live')
  // (xterm 6 draws its own scrollbar: the rows on screen are what scrolls, not a DOM scrollTop.)
  await term.hover()
  await page.mouse.wheel(0, -5000)
  await expect.poll(async () => !(await screen.innerText()).includes('400'), { timeout: 5_000 }).toBe(true)
  await page.mouse.wheel(0, 100_000)
  await expect.poll(async () => (await screen.innerText()).includes('400'), { timeout: 5_000 }).toBe(true)

  // Ctrl+V pastes the clipboard into the shell (it was typed as ^V before), and so does Ctrl+Shift+V.
  await page.evaluate(() => navigator.clipboard.writeText('echo pasted=$((20+22))'))
  await term.click()
  await page.keyboard.press('Control+V')
  await page.keyboard.press('Enter')
  await expect.poll(() => screen.innerText(), { timeout: 10_000 }).toContain('pasted=42')
  await page.evaluate(() => navigator.clipboard.writeText('echo shifted=$((30+3))'))
  await page.keyboard.press('Control+Shift+V')
  await page.keyboard.press('Enter')
  await expect.poll(() => screen.innerText(), { timeout: 10_000 }).toContain('shifted=33')

  // Ctrl+C copies while text is selected, and interrupts a running command when nothing is.
  await page.keyboard.type('echo to-copy-xyz')
  await page.keyboard.press('Enter')
  await expect.poll(() => screen.innerText()).toContain('to-copy-xyz')
  await page.evaluate(() => navigator.clipboard.writeText('before'))
  await page.evaluate(() => {
    const w = window as unknown as { __writes: string[] }
    w.__writes = []
    const write = navigator.clipboard.writeText.bind(navigator.clipboard)
    navigator.clipboard.writeText = async (t: string) => {
      await write(t)
      w.__writes.push(t)
    }
  })
  const row = (await panel.locator('.xterm-rows > div').filter({ hasText: /^to-copy-xyz$/ }).last().boundingBox())!
  await page.mouse.dblclick(row.x + 20, row.y + row.height / 2)
  await page.keyboard.press('Control+C')
  await expect.poll(() => page.evaluate(() => (window as unknown as { __writes: string[] }).__writes), { timeout: 5_000 }).toEqual(['to-copy-xyz'])
  // The marker is printed by the shell (the typed line holds "$((1+1))", not "run2"), so Ctrl+C comes after the command was started.
  await page.keyboard.type('echo run$((1+1)); sleep 60')
  await page.keyboard.press('Enter')
  await expect.poll(() => screen.innerText(), { timeout: 20_000 }).toContain('run2')
  await page.waitForTimeout(500)
  await page.keyboard.press('Control+C')
  await page.keyboard.type('echo after-interrupt-$((1+1))')
  await page.keyboard.press('Enter')
  await expect.poll(() => screen.innerText(), { timeout: 10_000 }).toContain('after-interrupt-2')
  // What the later steps look for on the screen: the scrollback above pushed it out.
  await page.keyboard.type('clear; echo cwd=$(pwd) sum=$((6*7))')
  await page.keyboard.press('Enter')
  await expect.poll(() => screen.innerText(), { timeout: 20_000 }).toContain(`cwd=${host.repo} sum=42`)

  // The host lists it, and has no agent for it.
  expect((await host.client().listShells({})).shells).toHaveLength(1)

  // Closing the tab asks; Keep running closes the tab and leaves the shell, which the + menu opens again with its screen.
  await tabs.getByRole('button', { name: 'Close Terminal' }).click()
  await page.getByRole('dialog', { name: 'Close this terminal?' }).waitFor()
  await page.getByRole('button', { name: 'Keep running' }).click()
  await tab.waitFor({ state: 'detached' })
  expect((await host.client().listShells({})).shells).toHaveLength(1)
  await page.getByRole('button', { name: 'New in repo' }).click()
  await page.getByRole('menuitem', { name: 'Open the running terminal' }).click()
  await tabs.getByRole('tab', { name: 'Terminal' }).waitFor()
  await expect.poll(() => status.innerText(), { timeout: 20_000 }).toBe('Live')
  await expect.poll(() => screen.innerText(), { timeout: 10_000 }).toContain('sum=42')

  // The daemon restarts: the term host keeps the shell, and the tab carries on.
  await host.stopDaemon()
  await expect.poll(() => status.innerText(), { timeout: 20_000 }).toMatch(/^Reconnecting/)
  await host.start()
  await expect.poll(() => status.innerText(), { timeout: 30_000 }).toBe('Live')
  await panel.getByTestId('terminal').click()
  await page.keyboard.type('echo again-$((20+1))')
  await page.keyboard.press('Enter')
  await expect.poll(() => screen.innerText(), { timeout: 20_000 }).toContain('again-21')

  // Ending it from the close question stops the shell on the host.
  await tabs.getByRole('button', { name: 'Close Terminal' }).click()
  await page.getByRole('button', { name: 'End shell' }).click()
  await tabs.getByRole('tab', { name: 'Terminal' }).waitFor({ state: 'detached' })
  await until('the shell gone from the host', async () => (await host.client().listShells({})).shells.length === 0)
})
