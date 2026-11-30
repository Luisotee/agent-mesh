import { type ChildProcess, spawn } from 'node:child_process'
import { mkdirSync } from 'node:fs'
import path from 'node:path'
import { chromium, type Browser, type Page } from 'playwright-core'

const desktopDir = path.resolve(import.meta.dirname, '..')

export interface App {
  /** What the main process was asked to do for notifications and the tray (it shows no notification in a test). */
  shellLog: string
  page: Page
  browser: Browser
  proc: ChildProcess
  /** Starts the app again with a link as its argument, as the OS does when a link is clicked: the running app gets it (single instance). */
  openLink(link: string): Promise<void>
  stop(): Promise<void>
}

/**
 * Starts the built app with a state dir for its one host (or none: a host list of its own, to add hosts to) and a user-data dir of its own, and drives it over the
 * Chrome DevTools Protocol. `--no-sandbox` is for the test machine only (WSL has no SUID helper for Chromium).
 */
export async function launchApp(opts: { state?: string; home: string; /** Arguments after the flags, such as the pairing link that starts the app. */ args?: string[]; /** More environment for the app (a stand-in `wsl.exe`, say). */ env?: Record<string, string> }): Promise<App> {
  const userData = path.join(opts.home, 'userData')
  const shellLog = path.join(opts.home, 'shell.log')
  mkdirSync(userData, { recursive: true })
  const electron = path.join(desktopDir, 'node_modules/.bin/electron')
  // Never let a test reach a real daemon: the shell of an agent carries AGENT_MESH_TOKEN and AGENT_MESH_STATE, and a
  // developer's may carry AGENT_MESH_DESKTOP_STATE. The test sets the ones it wants (a state dir, a stand-in wsl.exe).
  const inherited = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith('AGENT_MESH_')))
  const env = {
    ...inherited,
    HOME: opts.home,
    XDG_CONFIG_HOME: path.join(opts.home, '.config'),
    XDG_CACHE_HOME: path.join(opts.home, '.cache'),
    XDG_DATA_HOME: path.join(opts.home, '.local/share'),
    // The first run looks for the daemon in the default state dir: under XDG_STATE_HOME it would find the developer's own.
    XDG_STATE_HOME: path.join(opts.home, '.local/state'),
    // Without a state dir the app has no fixed host: the host list is its own, in its user-data dir.
    ...(opts.state ? { AGENT_MESH_DESKTOP_STATE: opts.state } : {}),
    AGENT_MESH_DESKTOP_USERDATA: userData,
    AGENT_MESH_DESKTOP_SHELL_LOG: shellLog,
    ELECTRON_ENABLE_LOGGING: '1',
    ...opts.env,
  }
  const proc = spawn(electron, ['.', '--no-sandbox', '--remote-debugging-port=0', ...(opts.args ?? [])], { cwd: desktopDir, env, stdio: ['ignore', 'pipe', 'pipe'] })
  const ws = await new Promise<string>((resolve, reject) => {
    let log = ''
    const timer = setTimeout(() => reject(new Error(`electron printed no DevTools address:\n${log}`)), 30_000)
    const onData = (b: Buffer) => {
      log += b.toString()
      const m = /DevTools listening on (ws:\/\/\S+)/.exec(log)
      if (m) {
        clearTimeout(timer)
        resolve(m[1]!)
      }
    }
    proc.stderr?.on('data', onData)
    proc.stdout?.on('data', onData)
    proc.on('exit', (code) => reject(new Error(`electron exited (${code}) before it was ready:\n${log}`)))
  })
  const browser = await chromium.connectOverCDP(ws)
  const context = browser.contexts()[0]!
  const page = context.pages()[0] ?? (await context.waitForEvent('page'))
  await page.waitForLoadState('domcontentloaded')
  return {
    shellLog,
    page,
    browser,
    proc,
    async openLink(link) {
      // The second process finds the first one's lock, hands it the link and exits.
      const second = spawn(electron, ['.', '--no-sandbox', link], { cwd: desktopDir, env, stdio: 'ignore' })
      await new Promise((r) => second.once('exit', r))
    },
    async stop() {
      await browser.close().catch(() => {})
      proc.kill('SIGTERM')
      await new Promise((r) => (proc.exitCode != null ? r(null) : proc.once('exit', r)))
    },
  }
}

/**
 * Opens an agent from the sidebar by its name: a lead's row is named by its run ("<title>, lead <name>"), a worker's by
 * its own name, and a worker shows once its lead is unfolded, so folded leads are opened until it is there.
 */
export async function openFromSidebar(page: Page, name: string, timeout = 20_000): Promise<void> {
  const nav = page.getByRole('navigation', { name: 'Projects' })
  const row = nav.locator(`[data-sidebar-row="agent"][aria-label="${name}"], [data-sidebar-row="agent"][aria-label$=", lead ${name}"]`).first()
  const end = Date.now() + timeout
  while (Date.now() < end) {
    if ((await row.count()) > 0) {
      await row.click()
      // A run's row opens its overview: this helper opens the agent itself, so a lead lands on its chat. Wait for the
      // lead's switch (it has Overview) so a worker already on its chat is not caught before the row's render.
      const view = page.getByRole('group', { name: 'View' }).first()
      // An agent with no terminal and no run overview has no switch: there is no view to change.
      if ((await view.count()) === 0) return
      const chat = view.getByRole('button', { name: 'Chat', exact: true })
      const overview = view.getByRole('button', { name: 'Overview', exact: true })
      const end = Date.now() + 2_000
      while (Date.now() < end && (await overview.count()) === 0) {
        if ((await chat.getAttribute('aria-pressed').catch(() => null)) === 'true') return
        await page.waitForTimeout(50)
      }
      if ((await chat.getAttribute('aria-pressed').catch(() => null)) === 'false') await chat.click()
      return
    }
    const folded = nav.locator('button[aria-label^="Show the workers of"]')
    for (let i = (await folded.count()) - 1; i >= 0; i--) await folded.nth(i).click()
    await page.waitForTimeout(200)
  }
  throw new Error(`no row for ${name} in the sidebar`)
}
