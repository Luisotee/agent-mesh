import type { Transport } from '@connectrpc/connect'
import { createConnectTransport } from '@connectrpc/connect-web'
import type { BridgeErrorCode, DesktopApi, HostInfo, NoticeClick, SocketEvent } from '../../shared/api'
import { type WebHost, sameOriginHost } from './host'
import { pairingToken, signIn } from './pairing'
import { pushActive } from './push'

/**
 * `DesktopApi` for a browser, the second implementation beside Electron's bridge (`electron/preload.cts`): the page that
 * meshd serves talks to meshd straight, same-origin, with its device token. Everything the renderer asks of its
 * platform is here, so the rest of the app is the same code in both. What a browser can't do is a no-op or says so:
 * a tray, an auto-update and a local-daemon scan are Electron's.
 */
export function createWebApi(host: WebHost = sameOriginHost()): DesktopApi {
  const clicks = new Set<(c: NoticeClick) => void>()
  // A click on a pushed notification (public-web/sw.js): it reaches an open page as a message, and starts a closed one at
  // /?agent=…&tab=…, read once and taken out of the address. One that arrives before the app listens waits for it.
  let waiting: NoticeClick | undefined
  const clicked = (agentId: unknown, tab: unknown) => {
    if (typeof agentId !== 'string' || !agentId) return
    const c: NoticeClick = { hostId: host.id, agentId, tab: tab === 'terminal' ? 'terminal' : 'chat' }
    if (clicks.size === 0) waiting = c
    else clicks.forEach((cb) => cb(c))
  }
  const params = new URLSearchParams(location.search)
  if (params.has('agent')) {
    clicked(params.get('agent'), params.get('tab'))
    history.replaceState(null, '', location.pathname + location.hash)
  }
  navigator.serviceWorker?.addEventListener('message', (e: MessageEvent) => {
    if (e.data?.type === 'notice-click') clicked(e.data.agent, e.data.tab)
  })
  const info = (): HostInfo => ({ id: host.id, name: host.name(), kind: 'tcp', target: new URL(host.origin).host })
  const wsOrigin = host.origin.replace(/^http/, 'ws')
  // The pairing service takes no device token, so its calls are made on a plain transport to the same origin.
  const pairing = createConnectTransport({ baseUrl: host.origin, useBinaryFormat: true })

  return {
    platform: 'web',
    hosts: {
      async list() {
        await redeemFragment(host, pairing)
        return host.token() ? [info()] : []
      },
      async add(h) {
        if (h.kind !== 'pair') throw new Error('a browser signs in with a pairing link')
        await signIn(host, pairing, h.link, h.deviceName)
        return info()
      },
      async remove() {
        host.signOut()
      },
      fixed: false,
    },
    request(_hostId, req, onEvent) {
      const token = host.token()
      if (!token) {
        queueMicrotask(() => onEvent({ type: 'error', code: 'no-token', message: 'this browser is not signed in' }))
        return () => {}
      }
      const ctl = new AbortController()
      let live = true
      const emit: typeof onEvent = (e) => live && onEvent(e)
      void (async () => {
        try {
          const res = await fetch(host.origin + req.path, {
            method: req.method,
            headers: { ...req.headers, authorization: `Bearer ${token}` },
            body: req.body as BodyInit | undefined,
            signal: ctl.signal,
            cache: 'no-store',
            credentials: 'omit',
            redirect: 'error',
          })
          if (res.status === 401) {
            // The host no longer knows this device (it was revoked there): signed out, back to the sign-in screen.
            host.signOut()
            location.reload()
          }
          const headers: Record<string, string> = {}
          res.headers.forEach((v, k) => (headers[k] = v))
          emit({ type: 'head', status: res.status, headers })
          const reader = res.body?.getReader()
          for (;;) {
            const r = await reader?.read()
            if (!r || r.done) break
            emit({ type: 'data', chunk: r.value })
          }
          emit({ type: 'end' })
        } catch (e) {
          if (!ctl.signal.aborted) emit({ type: 'error', code: 'unreachable' satisfies BridgeErrorCode, message: e instanceof Error ? e.message : String(e) })
        }
      })()
      return () => {
        live = false
        ctl.abort()
      }
    },
    openSocket(_hostId, path, onEvent) {
      const ws = new WebSocket(wsOrigin + path)
      ws.binaryType = 'arraybuffer'
      const emit = (e: SocketEvent) => onEvent(e)
      ws.onopen = () => emit({ type: 'open' })
      ws.onmessage = (m) => m.data instanceof ArrayBuffer && emit({ type: 'message', data: new Uint8Array(m.data) })
      ws.onclose = (c) => emit({ type: 'close', code: c.code, reason: c.reason })
      ws.onerror = () => emit({ type: 'error', code: 'unreachable', message: 'the terminal connection failed' })
      return {
        send: (data) => ws.readyState === WebSocket.OPEN && ws.send(data as BufferSource),
        close: () => ws.close(),
      }
    },
    links: { take: async () => undefined, onOpen: () => () => {} },
    local: {
      detect: async () => [],
      connect: () => Promise.reject(new Error('a browser has no daemon of its own to look for')),
      fix: () => Promise.reject(new Error('a browser has no daemon of its own to look for')),
    },
    openExternal: (url) => void window.open(url, '_blank', 'noopener,noreferrer'),
    // A browser has no updater of its own: no check to run, no install to restart into. The version stays empty:
    // the UI shows it only when it knows it.
    update: {
      status: async () => ({ version: '', canSelfUpdate: false, canCheck: false, checking: false }),
      check: async () => ({ version: '', canSelfUpdate: false, canCheck: false, checking: false }),
      restart: async () => {
        throw new Error('a browser has no update to install')
      },
    },
    // The browser keeps its own zoom and shortcuts.
    terminalFocus: () => {},
    find: {
      // `window.find` selects the next match and scrolls to it; it has no count, so the bar shows none.
      start: (text, forward) => void (window as unknown as { find(s: string, c: boolean, back: boolean, wrap: boolean): boolean }).find(text, false, !forward, true),
      stop: () => window.getSelection()?.removeAllRanges(),
      onResult: () => () => {},
    },
    shell: {
      notify(n) {
        // Only when the user allowed it (Settings asks); a browser blocks the ask unless a click made it.
        if (typeof Notification === 'undefined' || Notification.permission !== 'granted') return
        // Subscribed to web push: the host pushes this notice too, and the service worker shows it.
        if (pushActive()) return
        const note = new Notification(n.title, { body: n.body, tag: n.tag, silent: !n.sound })
        note.onclick = () => {
          window.focus()
          note.close()
          clicks.forEach((cb) => cb({ hostId: n.hostId, agentId: n.agentId, tab: n.tab }))
        }
      },
      setWaiting(count) {
        document.title = count > 0 ? `(${count}) agent-mesh` : 'agent-mesh'
        const nav = navigator as Navigator & { setAppBadge?: (n: number) => Promise<void>; clearAppBadge?: () => Promise<void> }
        void (count > 0 ? nav.setAppBadge?.(count) : nav.clearAppBadge?.())?.catch(() => {})
      },
      configure: () => {},
      onNotificationClick(cb) {
        clicks.add(cb)
        if (waiting) {
          // The app holds it until its host list is read (`model.ts` `coldClick`).
          const c = waiting
          waiting = undefined
          cb(c)
        }
        return () => clicks.delete(cb)
      },
    },
    recorder: {
      systemAudio: async () => ({ method: 'none', reason: "A browser can't record this computer's own audio: the recording has your microphone only." }),
      state: () => {},
      onStopRequest: () => () => {},
    },
  }
}

const SIGN_IN_ERROR = 'agent-mesh.web.sign-in-error'

/** Why the link the page was opened with did not sign it in, once; the sign-in screen shows it. */
export function takeSignInError(): string | undefined {
  const e = sessionStorage.getItem(SIGN_IN_ERROR) ?? undefined
  sessionStorage.removeItem(SIGN_IN_ERROR)
  return e
}

/**
 * `mesh pair --web` opens the page at `#pair=<token>`: the token is in the fragment, which a browser never sends to a
 * server. Redeemed once, and taken out of the address (so it is not in the history or a bookmark).
 */
async function redeemFragment(host: WebHost, pairing: Transport): Promise<void> {
  const hash = location.hash
  if (!hash.startsWith('#pair=')) return
  history.replaceState(null, '', location.pathname + location.search)
  try {
    const token = pairingToken(hash)
    if (token) await signIn(host, pairing, token)
  } catch (e) {
    sessionStorage.setItem(SIGN_IN_ERROR, e instanceof Error ? e.message : String(e))
  }
}
