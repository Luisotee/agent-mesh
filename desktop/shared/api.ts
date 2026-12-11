// The contract between Electron's main process and the renderer: types only, so both sides compile against it.
// The renderer has no other way out of its sandbox: it reaches a host only through `request`, and the bridge
// forwards only the registry's paths (electron/bridge.ts).

/** A host the app can connect to, as the renderer sees it. A token never leaves the main process. */
export interface HostInfo {
  id: string
  name: string
  kind: 'state-dir' | 'tcp' | 'paired'
  /** The state dir, a host:port, or where a paired host is reached. */
  target: string
  /** Main's word that this is the daemon `api.local` scans for (this machine's own), not just one at a loopback address. */
  here?: boolean
}

export type NewHost =
  | { name: string; kind: 'state-dir'; path: string }
  /** A host by its pairing link (`agentmesh://pair?...`): main redeems it, and keeps the device token it gets. */
  | { name: string; kind: 'pair'; link: string; deviceName: string }

/** What a scan for a daemon on this machine found. */
export type LocalState = 'ready' | 'not-installed' | 'not-running' | 'no-listen' | 'unreachable'

/** A fix the app can run for the user, by name: main runs fixed commands for it, never one the renderer wrote. */
export type LocalFix = 'start' | 'enable-listen' | 'install'

export interface LocalCandidate {
  /** `native`, `wsl:<distro>` or `wsl` (no WSL at all). */
  id: string
  label: string
  state: LocalState
  /** What was found, in a sentence the user can act on. */
  detail: string
  fixes: LocalFix[]
  /** What the user has to run themselves, when the app can't (installing). */
  commands?: string[]
}

export interface BridgeRequest {
  method: string
  /** A registry path, such as /agentmesh.v1.MeshService/Hello. */
  path: string
  headers: Record<string, string>
  body?: Uint8Array
}

/** Why a request never got an HTTP answer. */
export type BridgeErrorCode = 'unreachable' | 'no-token' | 'unknown-host' | 'refused' | 'failed'

export type BridgeEvent =
  | { type: 'head'; status: number; headers: Record<string, string> }
  | { type: 'data'; chunk: Uint8Array }
  | { type: 'end' }
  | { type: 'error'; code: BridgeErrorCode; message: string }

/** What a terminal stream's socket reports; frames are binary (agentmesh.term.v1.TermFrame). */
export type SocketEvent =
  | { type: 'open' }
  | { type: 'message'; data: Uint8Array }
  | { type: 'close'; code: number; reason: string }
  | { type: 'error'; code: BridgeErrorCode; message: string }

export interface SocketHandle {
  send(data: Uint8Array): void
  close(): void
}

/**
 * The renderer's own figures, read by the preload for the journal: V8's heap and Blink's allocations (KB), and counts of
 * what the page holds, which say what a jump in private memory outside both was (decoded images and canvases, terminals).
 */
export interface RendererMetrics {
  heapUsed: number
  heapTotal: number
  blinkAllocated: number
  blinkTotal: number
  /** DOM elements drawn. */
  elements?: number
  /** `<img>` elements and their decoded pixels (width × height, summed). */
  images?: number
  imagePixels?: number
  /** `<canvas>` elements and their pixels. */
  canvases?: number
  canvasPixels?: number
  /** xterm terminals mounted. */
  terminals?: number
}

export type AgentTabId = 'chat' | 'terminal'

/** A desktop notification the renderer asks main to show. A later one with the same tag replaces the earlier. */
export interface NoticeWire {
  tag: string
  title: string
  body: string
  /** Play the system sound with it. */
  sound: boolean
  /** Where a click goes. */
  hostId: string
  agentId: string
  tab: AgentTabId
}

export interface NoticeClick {
  hostId: string
  agentId: string
  tab: AgentTabId
}

/** What only the main process can do for the app: notifications, the tray, what closing the window means. */
export interface ShellApi {
  notify(n: NoticeWire): void
  /** How many things wait on the user, for the tray's icon and tooltip. */
  setWaiting(count: number): void
  configure(c: { closeToTray: boolean }): void
  /** A click on a notification; returns how to stop listening. */
  onNotificationClick(cb: (n: NoticeClick) => void): () => void
}

/** The page's recorder, as main hears of it (`recorder:state`). `arming`: asking for the microphone and the screen's audio. */
export interface RecorderState {
  phase: 'idle' | 'arming' | 'recording'
  /** A short line for the taskbar while recording ("Recording 12:34"). */
  label?: string
}

/**
 * How this computer's own audio (the other side of a call) can be recorded here. `loopback`: Windows, and macOS 14.2 or later
 * (the browser engine's `getDisplayMedia({ audio })`, granted by main). `monitor`: Linux with PulseAudio or PipeWire, where the
 * default output's monitor source is an input like a microphone; `monitor` is its description, which is its label in
 * `enumerateDevices()`. `none`: it can't, and `reason` says why in words the user can act on.
 */
export interface SystemAudio {
  method: 'loopback' | 'monitor' | 'none'
  monitor?: string
  reason?: string
}

export interface RecorderApi {
  /** Asks main how this computer's own audio can be recorded (it runs fixed commands, never one built from the page's text). */
  systemAudio(): Promise<SystemAudio>
  /**
   * Tells main the recorder's phase. Main allows screen capture (the way Windows' system audio is reached) only while it is
   * not idle, puts a red dot and the time on the taskbar, and asks before quitting with a recording running.
   */
  state(s: RecorderState): void
  /** Main asks the page to stop and save the recording (the user chose "Stop and save" on quitting); returns how to stop listening. */
  onStopRequest(cb: () => void): () => void
}

/** A pairing link the operating system opened the app with (`agentmesh://pair?...`), already read and checked by main. */
export interface OpenedLink {
  link: string
  /** The host's own name, as the link says it. */
  hostName: string
}

/** What the app itself can say about its own update: the version running, and what a check found. */
export interface UpdateStatus {
  /** The app's own version (`app.getVersion()`); empty when the platform doesn't know it (the browser). */
  version: string
  /** Whether this install can download and install its own update (an installed NSIS/AppImage app, never the browser). */
  canSelfUpdate: boolean
  /** Whether Check for updates does a real check (a packaged app: the self-updater or the release watch; never a dev or test run, or the browser). */
  canCheck: boolean
  checking: boolean
  /** A newer version found (the self-updater's, or the release watch's newest release). */
  available?: string
  /** A verified download waiting for a restart (self-updating platforms only). */
  downloaded?: string
  /** Where to get the newer version when this platform can't install it itself (the release page). */
  url?: string
  /** The last check's failure (offline, an unverifiable download): shown instead of saying up to date. */
  error?: string
}

export interface UpdateApi {
  /** What a check knows now, without starting one. */
  status(): Promise<UpdateStatus>
  /** Checks now (verified the same way as the automatic check); says up to date, or what it found. */
  check(): Promise<UpdateStatus>
  /** Quits into the verified download (self-updating platforms, once one is ready). */
  restart(): Promise<void>
}

export interface DesktopApi {
  /** Who implements this: Electron's main process, or the browser (`src/web/api.ts`, the page meshd serves). The UI hides what the platform can't do. */
  platform: 'electron' | 'web'
  /** The app's own version and update: Electron's main process; the browser has no updater (its version is empty). */
  update: UpdateApi
  hosts: {
    list(): Promise<HostInfo[]>
    add(host: NewHost): Promise<HostInfo>
    remove(id: string): Promise<void>
    /** True when the host list is fixed by the environment (dev and tests): add and remove are refused. */
    readonly fixed: boolean
  }
  /** Send one request to a host; events arrive in order, ending with `end` or `error`. Returns an abort. */
  request(hostId: string, req: BridgeRequest, onEvent: (e: BridgeEvent) => void): () => void
  /**
   * The hosted web client's sign-in by code (docs/relay.md, "Pairing drops"), absent on Electron and on the page meshd
   * serves. A host leaves a sealed pairing link on its relay for a code; the browser reads it with the code.
   */
  browserSignIn?: BrowserSignIn
  /** Open a terminal's WebSocket (a path from OpenTerminal, ticket included). Events end with `close` or `error`. */
  openSocket(hostId: string, path: string, onEvent: (e: SocketEvent) => void): SocketHandle
  /** Pairing links opened from outside the app. They never act on their own: the renderer shows them for the user to confirm. */
  links: {
    /** The link that arrived before anyone asked (one that started the app), once. */
    take(): Promise<OpenedLink | undefined>
    /** A link that arrives while the app runs; returns how to stop listening. */
    onOpen(cb: (l: OpenedLink) => void): () => void
  }
  /** Finding a daemon on this machine (the first-run screen, and "Check this machine"). Never takes a command. */
  local: {
    detect(): Promise<LocalCandidate[]>
    /** Connects to a candidate that was `ready` and saves it as a host. */
    connect(id: string): Promise<HostInfo>
    /** Runs one fix on a candidate and returns the scan after it. */
    fix(id: string, fix: LocalFix): Promise<LocalCandidate[]>
  }
  /** Open an http(s) link in the user's browser. */
  openExternal(url: string): void
  /** Find in page (`webContents.findInPage`): `again` steps to the next match of the same text. */
  find: FindApi
  /** Whether the focus is in a terminal: main then leaves its Ctrl zoom keys to the shell (Ctrl+- and Ctrl+_ are the shell's). */
  terminalFocus(on: boolean): void
  shell: ShellApi
  recorder: RecorderApi
}

declare global {
  interface Window {
    desktop: DesktopApi
  }
}

export interface FindApi {
  start(text: string, forward: boolean, again: boolean): void
  stop(): void
  /** Which match is selected and how many there are, after each `start`. */
  onResult(cb: (r: { active: number; total: number }) => void): () => void
}

/** Signing a browser in through a relay with a code (the hosted web client: `src/web/hosted.ts`). */
export interface BrowserSignIn {
  /** The relay this page uses unless the user names another (the one a phone's host must use for a code the browser shows). */
  defaultRelay: string
  /** A fresh code for this browser to show (`XXXX-XXXX-XXXX-XXXX`). */
  newCode(): Promise<string>
  /** The `agentmesh://browser` link a phone scans to sign this browser in with `code`. */
  browserLink(code: string, relay: string): Promise<string>
  /** The pairing link a host left on `relay` for `code`, waiting up to `wait` seconds; undefined when none came. */
  readCode(code: string, relay: string, wait: number): Promise<string | undefined>
}
