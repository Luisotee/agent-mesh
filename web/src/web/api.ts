import type { Transport } from '@connectrpc/connect'
import { createConnectTransport } from '@connectrpc/connect-web'
import type { BridgeErrorCode, PlatformApi, HostInfo, NoticeClick, SocketEvent } from '../../shared/api'
import { type WebHost, sameOriginHost } from './host'
import { t } from '@/lang'
import { pairingToken, signIn } from './pairing'
import { pushActive } from './push'

/**
 * `PlatformApi` for the page that meshd serves: it talks to meshd straight, same-origin, with its device token. Everything the
 * app asks of the browser is here.
 */
export function createWebApi(host: WebHost = sameOriginHost(), relayed?: () => string | undefined): PlatformApi {
  const clicks = new Set<(c: NoticeClick) => void>()
  const shown = new Map<string, { note: Notification; agentId: string }>() // lang:ok: generic type
  // A click on a pushed notification (public-web/sw.js): it reaches an open page as a message, and starts a closed one at
  // ?agent=…&tab=…&daemon=…, read once and taken out of the address. One that arrives before the app listens waits for it.
  let waiting: NoticeClick | undefined
  // The hosted page (`relayed`: its first host, for a push that names none) has many hosts, and the push names which.
  const clicked = (agentId: unknown, tab: unknown, daemon: unknown) => {
    if (typeof agentId !== 'string' || !agentId) return
    const hostId = relayed ? (typeof daemon === 'string' && daemon ? daemon : relayed()) : host.id
    if (!hostId) return
    const c: NoticeClick = { hostId, agentId, tab: tab === 'terminal' ? 'terminal' : 'chat' }
    if (clicks.size === 0) waiting = c
    else clicks.forEach((cb) => cb(c))
  }
  const params = new URLSearchParams(location.search)
  if (params.has('agent')) {
    clicked(params.get('agent'), params.get('tab'), params.get('daemon'))
    history.replaceState(null, '', location.pathname + location.hash)
  }
  navigator.serviceWorker?.addEventListener('message', (e: MessageEvent) => {
    if (e.data?.type === 'notice-click') clicked(e.data.agent, e.data.tab, e.data.daemon)
  })
  const info = (): HostInfo => ({ id: host.id, name: host.name(), kind: 'tcp', target: new URL(host.origin).host })
  const wsOrigin = host.origin.replace(/^http/, 'ws')
  // The pairing service takes no device token, so its calls are made on a plain transport to the same origin.
  const pairing = createConnectTransport({ baseUrl: host.origin, useBinaryFormat: true })

  return {
    hosts: {
      async list() {
        await redeemFragment(host, pairing)
        return host.token() ? [info()] : []
      },
      async add(h) {
        await signIn(host, pairing, h.link, h.deviceName)
        return info()
      },
      async remove() {
        host.signOut()
      },
    },
    request(_hostId, req, onEvent) {
      const token = host.token()
      if (!token) {
        queueMicrotask(() => onEvent({ type: 'error', code: 'no-token', message: t('this browser is not signed in') }))
        return () => {}
      }
      const ctl = new AbortController()
      let live = true
      const emit: typeof onEvent = (e) => live && onEvent(e)
      void (async () => {
        try {
          const res = await fetch(host.origin + req.path, {
            method: req.method,
            // lang:ok: HTTP header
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
      ws.onerror = () => emit({ type: 'error', code: 'unreachable', message: t('the terminal connection failed') })
      return {
        send: (data) => ws.readyState === WebSocket.OPEN && ws.send(data as BufferSource),
        close: () => ws.close(),
      }
    },
    takeLink: () => undefined,
    openExternal: (url) => void window.open(url, '_blank', 'noopener,noreferrer'),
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
        if (pushActive(relayed ? n.hostId : '')) return
        const note = new Notification(n.title, { body: n.body, tag: n.tag, silent: !n.sound })
        shown.set(n.tag, { note, agentId: n.agentId })
        note.onclick = () => {
          window.focus()
          note.close()
          clicks.forEach((cb) => cb({ hostId: n.hostId, agentId: n.agentId, tab: n.tab }))
        }
      },
      retract(gone) {
        for (const [tag, { note, agentId }] of shown)
          if (agentId && gone(agentId)) {
            note.close()
            shown.delete(tag)
          }
        // What the worker showed of a push: the page's registration and, on the hosted page, each host's.
        void navigator.serviceWorker?.getRegistrations().then(async (regs) => {
          for (const reg of regs) for (const note of await reg.getNotifications()) if (note.data?.agent && gone(note.data.agent)) note.close()
        }).catch(() => {})
      },
      setWaiting(count) {
        document.title = count > 0 ? `(${count}) agent-mesh` : 'agent-mesh'
        const nav = navigator as Navigator & { setAppBadge?: (n: number) => Promise<void>; clearAppBadge?: () => Promise<void> }
        void (count > 0 ? nav.setAppBadge?.(count) : nav.clearAppBadge?.())?.catch(() => {})
      },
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
