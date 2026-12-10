/**
 * The host a web page talks to, and its sign-in. This is the seam for reaching a host from a browser: today it is the
 * one the page came from (meshd serves the page, so every call is same-origin and needs no CORS), kept with its device
 * token in this origin's own storage; a remote host through the relay (another origin, end-to-end encrypted) adds
 * another implementation of this interface and changes nothing else in the web client.
 */
export interface WebHost {
  /** The host's id in the app (`HostInfo.id`). */
  readonly id: string
  /** Where requests go: `origin` + a registry path. */
  readonly origin: string
  /** The device token for requests, or undefined when this browser is not signed in. */
  token(): string | undefined
  /** The host's own name, as it told at sign-in. */
  name(): string
  /** Keeps what a sign-in gave. */
  signedIn(token: string, name: string): void
  /** Forgets the sign-in (the device stays in the host's list until it is revoked there). */
  signOut(): void
}

const TOKEN_KEY = 'agent-mesh.web.token'
const NAME_KEY = 'agent-mesh.web.host-name'

/**
 * The host that served this page. The token lives in `localStorage`, which only this origin can read: a script of the
 * page could read it, which is why meshd serves the page with a CSP that allows no inline script and no other origin.
 */
export function sameOriginHost(storage: Storage = localStorage, origin: string = location.origin): WebHost {
  return {
    id: 'web',
    origin,
    token: () => storage.getItem(TOKEN_KEY) ?? undefined,
    name: () => storage.getItem(NAME_KEY) || new URL(origin).hostname,
    signedIn(token, name) {
      storage.setItem(TOKEN_KEY, token)
      storage.setItem(NAME_KEY, name)
    },
    signOut() {
      storage.removeItem(TOKEN_KEY)
      storage.removeItem(NAME_KEY)
    },
  }
}
