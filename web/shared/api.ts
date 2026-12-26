// What the app asks of the browser it runs in, implemented by src/web/api.ts (the page meshd serves) and src/web/hosted.ts (the hosted
// page, whose hosts are reached through their relay). Types only.

/** A host the app can connect to. */
export interface HostInfo {
  id: string
  name: string
  kind: 'tcp' | 'paired'
  /** A host:port, or the relay a paired host is reached through. */
  target: string
}

/** A host by its pairing link or sign-in code. */
export interface NewHost {
  link: string
  deviceName: string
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

export type AgentTabId = 'chat' | 'terminal'

/** A notification to show. A later one with the same tag replaces the earlier. */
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

export interface ShellApi {
  notify(n: NoticeWire): void
  /** Takes back the notifications still up of the agents `gone` picks: what they said was read or seen elsewhere. */
  retract(gone: (agentId: string) => boolean): void
  /** How many things wait on the user, for the page's title and badge. */
  setWaiting(count: number): void
  /** A click on a notification; returns how to stop listening. */
  onNotificationClick(cb: (n: NoticeClick) => void): () => void
}

/** The sign-in link the hosted page was opened with. */
export interface OpenedLink {
  link: string
  /** The host's own name, as the link says it. */
  hostName: string
}

export interface PlatformApi {
  hosts: {
    list(): Promise<HostInfo[]>
    add(host: NewHost): Promise<HostInfo>
    remove(id: string): Promise<void>
  }
  /** Send one request to a host; events arrive in order, ending with `end` or `error`. Returns an abort. */
  request(hostId: string, req: BridgeRequest, onEvent: (e: BridgeEvent) => void): () => void
  /**
   * The hosted web client's sign-in by code (docs/relay.md, "Pairing drops"), absent on the page meshd
   * serves. A host leaves a sealed pairing link on its relay for a code; the browser reads it with the code.
   */
  browserSignIn?: BrowserSignIn
  /** Open a terminal's WebSocket (a path from OpenTerminal, ticket included). Events end with `close` or `error`. */
  openSocket(hostId: string, path: string, onEvent: (e: SocketEvent) => void): SocketHandle
  /** The link the page was opened with, once. It never acts on its own: the page shows it for the user to confirm. */
  takeLink(): OpenedLink | undefined
  /** Open an http(s) link in a new tab. */
  openExternal(url: string): void
  /** Find in page: `again` steps to the next match of the same text. */
  find: FindApi
  shell: ShellApi
}

declare global {
  interface Window {
    platform: PlatformApi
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
