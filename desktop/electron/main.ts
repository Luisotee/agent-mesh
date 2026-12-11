import { existsSync, readFileSync, writeFileSync } from 'node:fs'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { allowsPermission } from './permissions.js'
import { BrowserWindow, Menu, app, clipboard, ipcMain, net, session, shell, type MenuItemConstructorOptions } from 'electron'
import type { BridgeEvent, BridgeRequest, LocalFix, NewHost, RecorderState, RendererMetrics, SocketEvent, UpdateStatus } from '../shared/api.js'
import { forward } from './bridge.js'
import { Hosts } from './hosts.js'
import { LinkInbox, PROTOCOL, linkIn, openedLink } from './links.js'
import { Local, realDeps } from './local.js'
import { installDaemon, releaseTarget } from './localinstall.js'
import { redeemPairing } from './pair.js'
import { Shell } from './shell.js'
import { validNotice } from './shell-rules.js'
import { Recorder } from './recorder.js'
import { systemAudioSupport } from './system-audio.js'
import { openSocket, type Socket } from './socket.js'
import { NSIS_UNINSTALLER, canSelfUpdate, startUpdates, type UpdateHandle } from './updates.js'
import { fetchLimited, sha256FileIs, verifyRelease } from './releasesig.js'
import { macMenuTemplate } from './app-menu.js'
import { startReleaseWatch, type ReleaseHandle } from './macupdate.js'
import { followRelays } from './relay-follow.js'
import { menuFor, nextZoom, zoomFrom, zoomOf } from './window-input.js'
import { appendMetrics, metricsLine, validRendererMetrics, type ProcessLine } from './metrics.js'

const here = path.dirname(fileURLToPath(import.meta.url))

/** Follows a paired host that moved its relay (`relay-follow.ts`): now, and every ten minutes. */
function startRelayFollow(): void {
  const run = () => void followRelays(hosts, forward).catch(() => {})
  run()
  setInterval(run, 10 * 60_000).unref()
}

// Dev and tests give the app a state dir of its own and one fixed host; nothing else is read from the user's
// real directories then.
const userData = process.env.AGENT_MESH_DESKTOP_USERDATA
if (userData) app.setPath('userData', userData)
const hosts = new Hosts(path.join(app.getPath('userData'), 'hosts.json'), process.env.AGENT_MESH_DESKTOP_STATE, (link, name) =>
  redeemPairing(link, name, path.join(app.getPath('userData'), 'redeem.key')),
)
// A packaged Linux or macOS app can install the daemon from the newest signed release; a dev run, and Windows (its
// installer sets the daemon up), never offer it.
const localDeps = realDeps()
const local = new Local(hosts, {
  ...localDeps,
  install:
    app.isPackaged && !userData && releaseTarget(localDeps.platform, process.arch)
      ? () =>
          installDaemon({
            platform: localDeps.platform,
            arch: process.arch,
            pubkey: () => readFile(path.join(process.resourcesPath, 'minisign.pub'), 'utf8'),
            fetchBytes: (url, max) => fetchLimited(url, max, net.fetch),
            fetchJson: async (url) => JSON.parse(Buffer.from(await fetchLimited(url, 1 << 20, net.fetch)).toString('utf8')) as unknown,
            run: (file, args, timeoutMs) => localDeps.run(file, args, undefined, timeoutMs),
            log: (m) => console.warn(m),
            tempDir: app.getPath('temp'),
          })
      : undefined,
})

let mainWindow: BrowserWindow | undefined
const recorder = new Recorder()
const appShell = new Shell(
  () => mainWindow,
  (click) => mainWindow?.webContents.send('shell:click', click),
  process.env.AGENT_MESH_DESKTOP_SHELL_LOG,
)

// Pairing links from outside the app (agentmesh://pair?...) wait here for the window; none is acted on without the user.
const links = new LinkInbox(() => {
  if (mainWindow && !mainWindow.isDestroyed()) mainWindow.webContents.send('links:open')
})
function offerLink(link: ReturnType<typeof openedLink>): void {
  if (!link) return
  links.offer(link)
  appShell.show()
}

const aborts = new Map<string, () => void>()
const sockets = new Map<string, Socket>()

// What the app's own update says: the self-updater on Windows/Linux, the release watch on macOS. Kept so the
// renderer's Check for updates button reads and runs the same verified check the automatic one does.
let updateHandle: UpdateHandle | undefined
let releaseHandle: ReleaseHandle | undefined
const nsisInstall = () => existsSync(path.join(path.dirname(process.execPath), NSIS_UNINSTALLER))

function updateStatus(): UpdateStatus {
  const version = app.getVersion()
  // A dev or test run (not packaged, or its own user-data dir) never checks: the button hides there.
  const packaged = app.isPackaged && !userData
  if (process.platform === 'darwin') {
    const s = releaseHandle?.status() ?? { checking: false }
    return {
      version,
      canSelfUpdate: false,
      canCheck: packaged,
      checking: s.checking,
      ...(s.latest ? { available: s.latest.version, url: s.latest.url } : {}),
      ...(s.error && !s.latest ? { error: s.error } : {}),
    }
  }
  const selfUpdating = canSelfUpdate(process.platform, process.env, nsisInstall())
  const s = updateHandle?.status() ?? { checking: false }
  // An installed app with no self-update (a deb, the Windows zip) watches the releases instead and links to the page.
  const r = selfUpdating ? undefined : releaseHandle?.status()
  const found = s.downloaded ?? s.available ?? r?.latest?.version
  const error = !found ? (s.error ?? r?.error) : undefined
  return {
    version,
    canSelfUpdate: selfUpdating,
    canCheck: packaged,
    checking: s.checking || !!r?.checking,
    ...(s.available ? { available: s.available } : {}),
    ...(s.downloaded ? { downloaded: s.downloaded } : {}),
    ...(!s.downloaded && r?.latest ? { available: r.latest.version, url: r.latest.url } : {}),
    ...(error ? { error } : {}),
  }
}

// The memory journal (`metrics.ts`): main asks the page for its figures once, then writes the line; a page that doesn't
// answer in two seconds is written as gone rather than holding the sample.
let waitingMetrics: ((r: RendererMetrics | undefined) => void) | undefined
function rendererMetrics(win: BrowserWindow): Promise<RendererMetrics | undefined> {
  return new Promise((resolve) => {
    const done = (r: RendererMetrics | undefined) => {
      if (waitingMetrics === done) waitingMetrics = undefined
      resolve(r)
    }
    waitingMetrics = done
    try {
      win.webContents.send('metrics:ask')
    } catch {
      return done(undefined)
    }
    setTimeout(() => done(undefined), 2000)
  })
}

/** Ends every host request a renderer has open (it reloaded or closed): its ids start over, and nobody reads the chunks. */
function abortAll(senderId: number): void {
  for (const [key, abort] of aborts) {
    if (key.startsWith(`${senderId}:`)) {
      abort()
      aborts.delete(key)
    }
  }
  for (const [key, s] of sockets) {
    if (key.startsWith(`${senderId}:`)) {
      s.close()
      sockets.delete(key)
    }
  }
}

function wire(): void {
  ipcMain.on('hosts:fixed', (e) => {
    e.returnValue = hosts.fixed
  })
  ipcMain.handle('hosts:list', () => hosts.all().map((h) => local.info(h)))
  ipcMain.handle('hosts:add', async (_e, n: NewHost) => local.info(await hosts.add(n)))
  ipcMain.handle('hosts:remove', (_e, id: string) => hosts.remove(id))
  ipcMain.handle('local:detect', () => (hosts.fixed ? [] : local.detect()))
  ipcMain.handle('local:connect', async (_e, id: unknown) => {
    if (typeof id !== 'string') throw new Error('no daemon given')
    return local.connect(id)
  })
  ipcMain.handle('local:fix', (_e, id: unknown, fix: unknown) => {
    if (typeof id !== 'string' || (fix !== 'start' && fix !== 'enable-listen' && fix !== 'install')) throw new Error('no such fix')
    return local.fix(id, fix as LocalFix)
  })
  ipcMain.on('bridge:request', (e, id: unknown, hostId: unknown, req: BridgeRequest) => {
    if (typeof id !== 'string' || typeof hostId !== 'string') return
    const key = `${e.sender.id}:${id}`
    let finished = false
    const emit = (ev: BridgeEvent) => {
      if (!e.sender.isDestroyed()) e.sender.send('bridge:event', id, ev)
      if (ev.type === 'end' || ev.type === 'error') {
        finished = true
        aborts.delete(key)
      }
    }
    const abort = forward(hosts.get(hostId), req, emit)
    // A request refused on the spot has finished before it returns: there is nothing to keep.
    if (!finished) aborts.set(key, abort)
  })
  ipcMain.on('socket:open', (e, id: unknown, hostId: unknown, p: unknown) => {
    if (typeof id !== 'string' || typeof hostId !== 'string') return
    const key = `${e.sender.id}:${id}`
    let finished = false
    const emit = (ev: SocketEvent) => {
      if (!e.sender.isDestroyed()) e.sender.send('socket:event', id, ev)
      if (ev.type === 'close' || ev.type === 'error') {
        finished = true
        sockets.delete(key)
      }
    }
    const sock = openSocket(hosts.get(hostId), p, emit)
    // A refusal on the spot has finished before it returns: nothing to keep.
    if (!finished) sockets.set(key, sock)
  })
  ipcMain.on('socket:send', (e, id: unknown, data: unknown) => {
    if (typeof id === 'string' && data instanceof Uint8Array) sockets.get(`${e.sender.id}:${id}`)?.send(data)
  })
  ipcMain.on('socket:close', (e, id: unknown) => {
    if (typeof id !== 'string') return
    const key = `${e.sender.id}:${id}`
    sockets.get(key)?.close()
    sockets.delete(key)
  })
  ipcMain.handle('links:take', () => links.take())
  ipcMain.on('find:start', (e, text: unknown, forward: unknown, again: unknown) => {
    if (typeof text === 'string' && text) e.sender.findInPage(text.slice(0, 500), { forward: forward !== false, findNext: again !== true })
  })
  ipcMain.on('find:stop', (e) => e.sender.stopFindInPage('keepSelection'))
  ipcMain.on('shell:notify', (_e, n: unknown) => {
    const valid = validNotice(n)
    if (valid) appShell.notify(valid)
  })
  ipcMain.on('shell:waiting', (_e, n: unknown) => {
    if (typeof n === 'number' && Number.isInteger(n) && n >= 0 && n < 100_000) appShell.setWaiting(n)
  })
  ipcMain.on('shell:configure', (_e, c: unknown) => {
    if (typeof c === 'object' && c !== null && typeof (c as { closeToTray?: unknown }).closeToTray === 'boolean') appShell.configure({ closeToTray: (c as { closeToTray: boolean }).closeToTray })
  })
  ipcMain.handle('recorder:systemAudio', () => systemAudioSupport())
  ipcMain.on('recorder:state', (_e, st: unknown) => {
    const phase = (st as { phase?: unknown } | null)?.phase
    if (phase !== 'idle' && phase !== 'arming' && phase !== 'recording') return
    const label = (st as { label?: unknown }).label
    const next: RecorderState = { phase, ...(typeof label === 'string' ? { label: label.slice(0, 60) } : {}) }
    recorder.set(next, mainWindow)
  })
  ipcMain.on('shell:openExternal', (_e, url: unknown) => {
    // Links in a terminal open in the user's browser; only web links.
    if (typeof url === 'string' && /^https?:\/\//i.test(url) && url.length < 2048) void shell.openExternal(url)
  })
  ipcMain.on('metrics:reply', (_e, r: unknown) => {
    const valid = validRendererMetrics(r)
    if (valid) waitingMetrics?.(valid)
  })
  ipcMain.on('bridge:abort', (e, id: unknown) => {
    if (typeof id !== 'string') return
    const key = `${e.sender.id}:${id}`
    aborts.get(key)?.()
    aborts.delete(key)
  })
  ipcMain.handle('update:status', (): UpdateStatus => updateStatus())
  ipcMain.handle('update:check', async (): Promise<UpdateStatus> => {
    if (process.platform === 'darwin') await releaseHandle?.checkNow()
    else {
      // The self-updater where one runs (idle elsewhere), and the release watch where it does.
      await updateHandle?.checkNow()
      await releaseHandle?.checkNow()
    }
    return updateStatus()
  })
  ipcMain.handle('update:restart', async (): Promise<void> => {
    const s = updateStatus()
    if (!s.downloaded) throw new Error('no update is ready to install')
    // The quit handler installs the verified file on a clean quit.
    app.quit()
  })
}

function createWindow(): BrowserWindow {
  const win = new BrowserWindow({
    width: 1280,
    height: 800,
    minWidth: 720,
    minHeight: 480,
    title: 'agent-mesh',
    backgroundColor: '#282a36',
    webPreferences: {
      preload: path.join(here, 'preload.cjs'),
      contextIsolation: true,
      sandbox: true,
      nodeIntegration: false,
    },
  })
  win.setMenuBarVisibility(false)
  wireInput(win)
  // The app is one page: no navigation, no new windows.
  win.webContents.on('will-navigate', (e) => e.preventDefault())
  win.webContents.setWindowOpenHandler(() => ({ action: 'deny' }))
  const wc = win.webContents
  const id = wc.id
  wc.on('did-start-navigation', (_e, _url, _inPlace, isMainFrame) => {
    if (isMainFrame) {
      abortAll(id)
      recorder.set({ phase: 'idle' }, win) // a reloaded page has no recorder: main must not keep allowing capture or holding the close
    }
  })
  wc.on('render-process-gone', () => recorder.set({ phase: 'idle' }, win))
  wc.once('destroyed', () => abortAll(id))
  win.on('close', (e) => {
    if (appShell.closing()) {
      e.preventDefault()
      win.hide() // closing to the tray: a recording goes on
    } else if (recorder.holdClose(win)) e.preventDefault()
  })
  void win.loadFile(path.join(here, '../../dist/index.html'))
  win.on('closed', () => {
    if (mainWindow === win) mainWindow = undefined
  })
  mainWindow = win
  return win
}

/** Every minute, one line of the app's memory in `<userData>/metrics.jsonl` (see `metrics.ts`). */
function startMetrics(): void {
  const file = path.join(app.getPath('userData'), 'metrics.jsonl')
  const sample = async (): Promise<void> => {
    const win = mainWindow
    const renderer = win && !win.isDestroyed() ? await rendererMetrics(win) : undefined
    const apps: ProcessLine[] = app.getAppMetrics().map((p) => ({
      type: p.type,
      pid: p.pid,
      workingSet: p.memory?.workingSetSize ?? 0,
      private: p.memory?.privateBytes ?? 0,
      cpu: p.cpu?.percentCPUUsage ?? 0,
    }))
    appendMetrics(file, metricsLine(new Date().toISOString(), apps, renderer, app.getVersion()))
  }
  void sample()
  const timer = setInterval(() => void sample(), 60_000)
  timer.unref?.()
}

/** The window's zoom (kept in the user-data folder: it is this device's), the text menu and find in page. */
function wireInput(win: BrowserWindow): void {
  const wc = win.webContents
  const file = path.join(app.getPath('userData'), 'zoom.json')
  let level = 0
  try {
    level = zoomFrom(readFileSync(file, 'utf8'))
  } catch {
    // No saved zoom: the default.
  }
  wc.on('did-finish-load', () => wc.setZoomLevel(level))
  // The renderer says when a terminal has the focus: its Ctrl keys are the shell's then.
  let inTerminal = false
  wc.ipc.on('input:terminal', (_e, on: unknown) => (inTerminal = on === true))
  wc.on('did-start-navigation', () => (inTerminal = false))
  wc.on('before-input-event', (e, input) => {
    const z = zoomOf(input, process.platform === 'darwin', inTerminal)
    if (!z) return
    e.preventDefault()
    level = nextZoom(level, z)
    wc.setZoomLevel(level)
    try {
      writeFileSync(file, JSON.stringify({ level }))
    } catch {
      // Not kept: the zoom still applies now.
    }
  })
  wc.on('context-menu', (_e, p) => {
    const items = menuFor(p)
    if (items.length === 0) return
    const template = items.map((i): MenuItemConstructorOptions => {
      switch (i.kind) {
        case 'role':
          return { role: i.role, label: i.label, enabled: i.enabled }
        case 'replace':
          return { label: i.word, click: () => wc.replaceMisspelling(i.word) }
        case 'learn':
          return { label: 'Add to dictionary', click: () => wc.session.addWordToSpellCheckerDictionary(i.word) }
        case 'copyLink':
          return { label: 'Copy link', click: () => clipboard.writeText(i.url) }
        case 'separator':
          return { type: 'separator' }
      }
    })
    Menu.buildFromTemplate(template).popup({ window: win })
  })
  // Find in page: the renderer's find bar sends the text; main finds and tells it how many matched.
  // Only the final result of a search: the ones before it (a large page) would flash "No match" or step twice.
  wc.on('found-in-page', (_e, r) => {
    if (r.finalUpdate) wc.send('find:result', { active: r.activeMatchOrdinal, total: r.matches })
  })
}

// Windows shows a toast only for an app whose AppUserModelID has a Start-menu shortcut: the installer's shortcuts carry
// the `appId` of electron-builder.json (checked on a real install, 2026-12-03), and without this call Electron posts
// under its own `electron.app.<name>` id, which no shortcut has, so every notification is dropped silently. Keep the two
// ids equal.
if (process.platform === 'win32') app.setAppUserModelId('dev.agentmesh.desktop')

if (!app.requestSingleInstanceLock()) {
  app.quit()
} else {
  void app.whenReady().then(async () => {
    session.defaultSession.setPermissionRequestHandler((_wc, perm, cb, details) =>
      cb(allowsPermission(perm, { mediaTypes: (details as { mediaTypes?: readonly string[] }).mediaTypes, recording: recorder.active })),
    )
    recorder.install(session.defaultSession)
    // The OS opens this app on a pairing link only once the app is installed that way: a dev or test run (its own
    // user-data dir, or not packaged) must never take the scheme from the user's real install.
    if (app.isPackaged && !userData) app.setAsDefaultProtocolClient(PROTOCOL)
    await hosts.load()
    startRelayFollow()
    wire()
    // macOS fills an unset menu with Electron's default, whose Close Window takes Cmd+W before the page: set one without it.
    if (process.platform === 'darwin') Menu.setApplicationMenu(Menu.buildFromTemplate(macMenuTemplate(app.name)))
    createWindow()
    startMetrics()
    appShell.start()
    // Launched by a link (Windows and Linux hand it over as an argument).
    offerLink(linkIn(process.argv))
    // An installed app looks for a newer release on GitHub (electron-builder.json, "publish"): the installer downloads it
    // and applies it when the app quits. electron-updater is loaded only here, so dev and test runs never read it.
    updateHandle = startUpdates({
      packaged: app.isPackaged,
      isolated: !!userData,
      platform: process.platform,
      env: process.env,
      nsis: nsisInstall(),
      load: async () => {
        const updater = (await import('electron-updater')).default.autoUpdater
        // Every release so far is a GitHub pre-release, which electron-updater skips unless this is on: without it an
        // installed app (v0.1.1 and older) never sees one.
        updater.allowPrerelease = true
        return updater
      },
      log: (m) => console.warn(m),
      notify: (version) => appShell.notifyUpdate(version),
      // The release key the app ships (electron-builder.json extraResources: release/minisign.pub): no key, no update.
      verify: async (version, files) =>
        verifyRelease({
          version,
          files,
          platform: process.platform,
          pubkey: await readFile(path.join(process.resourcesPath, 'minisign.pub'), 'utf8'),
          fetchBytes: (url, max) => fetchLimited(url, max, net.fetch),
        }),
      unchanged: sha256FileIs,
      onQuit: (fn) => app.once('quit', (_e, code) => fn(code)),
    })
    // macOS can't install an update itself (the app is not Developer ID signed): it says a release exists and opens its page.
    // The same watch covers an installed app with no self-update (a deb, the Windows zip). Dev and test runs start
    // neither: they must never fetch an update.
    const selfUpdating = canSelfUpdate(process.platform, process.env, nsisInstall())
    releaseHandle = startReleaseWatch({
      packaged: app.isPackaged && (process.platform === 'darwin' || !selfUpdating),
      isolated: !!userData,
      platform: process.platform,
      current: app.getVersion(),
      fetchJson: async (url) => JSON.parse(Buffer.from(await fetchLimited(url, 1 << 20, net.fetch)).toString('utf8')),
      notify: (r) => appShell.notifyRelease(r.version, () => void shell.openExternal(r.url)),
      log: (m) => console.warn(m),
    })
  })
  // A second launch (another link clicked) reaches this running app; macOS opens links through this event instead.
  app.on('second-instance', (_e, argv) => {
    appShell.show()
    offerLink(linkIn(argv))
  })
  app.on('open-url', (e, url) => {
    e.preventDefault()
    offerLink(openedLink(url))
  })
  // macOS: a click on the Dock icon brings back a window hidden to the tray.
  app.on('activate', () => appShell.show())
  app.on('window-all-closed', () => app.quit())
}
