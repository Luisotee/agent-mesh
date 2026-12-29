import { refusal } from '@/models'
import type { PlatformApi, HostInfo } from '../../shared/api'
import { t } from '@/lang'
import { createWebApi } from './api'
import { codeOf } from './sign-in-link'
import { deviceName } from './pairing'
import { forgetPush } from './push'
import { meshWasm } from './wasm'

/**
 * `PlatformApi` for the hosted web client (`hosted.html`): the same browser platform as the page meshd serves
 * (`createWebApi`), but every host is reached through its relay by the WebAssembly client (`wasm.ts`), over TLS pinned
 * end to end, and a browser signs in with a code (docs/relay.md, "Browser clients" and "Pairing drops"). This file and
 * `api.ts` are the only ones of the web client that reach the network.
 */

/** What this browser keeps of a host it signed in to (daemon/internal/webdial `Host`). */
interface RelayHost {
  hostId: string
  hostName: string
  fingerprint: string
  relayUrl: string
  relayToken: string
  deviceToken: string
}

const HOSTS_KEY = 'agent-mesh.web.hosts'

/**
 * The hosts this browser signed in to, in this origin's `localStorage` (the device tokens included, as the page meshd
 * serves keeps its one): a script of the page could read them, which is why the hosted page's CSP allows no inline
 * script and no other origin's (docs/relay.md, "Browser clients").
 */
function loadHosts(): RelayHost[] {
  try {
    const v = JSON.parse(localStorage.getItem(HOSTS_KEY) ?? '[]') as unknown
    return Array.isArray(v) ? (v as RelayHost[]).filter((h) => h && typeof h.hostId === 'string' && typeof h.deviceToken === 'string') : []
  } catch {
    return []
  }
}

function saveHosts(hosts: RelayHost[]) {
  localStorage.setItem(HOSTS_KEY, JSON.stringify(hosts))
}

const info = (h: RelayHost): HostInfo => ({ id: h.hostId, name: h.hostName || h.hostId, kind: 'paired', target: h.relayUrl })

/** The default relay of this build (`VITE_DEFAULT_RELAY`), else the page's own origin (a relay that serves the page). */
const defaultRelay = (import.meta.env.VITE_DEFAULT_RELAY as string | undefined) || location.origin

export function createHostedApi(): PlatformApi {
  const base = createWebApi(undefined, () => loadHosts()[0]?.hostId)
  const find = (id: string) => loadHosts().find((h) => h.hostId === id)

  /**
   * Redeems a pairing link. A relay that has only just been told of a code may refuse it once, so its refusal
   * (`wire.ErrAuth`) is believed the second time; a spent code is said in the words every client uses.
   */
  async function redeemLink(w: Awaited<ReturnType<typeof meshWasm>>, link: string, name: string): Promise<string> {
    const relayRefused = (e: unknown) => refusal(e).includes('relay rejected client token')
    const spent = (e: unknown) => relayRefused(e) || /the host refused the sign-in: .*(expired|already used|unknown)/.test(refusal(e))
    const once = () => w.redeem(link, name)
    try {
      return await once().catch(async (e: unknown) => {
        if (!relayRefused(e)) throw e
        await new Promise((r) => setTimeout(r, 2000))
        return once()
      })
    } catch (e) {
      throw spent(e) ? new Error(t('This code no longer works: it expired or was used. Make a new one on your computer.')) : e
    }
  }

  async function redeem(link: string, name: string): Promise<HostInfo> {
    const w = await meshWasm()
    const c = codeOf(link)
    let pairLink = link
    if (c) {
      const got = await w.readDrop(c.relay, c.code, 10)
      if (!got) throw new Error(t('No sign-in waits on the relay for this code: it was used already, or it expired (a code works for 5 minutes). Make a new one.'))
      pairLink = got
    }
    if (!pairLink.startsWith('agentmesh://pair')) throw new Error(t('That is not a sign-in code or link: enter the code your phone shows (XXXX-XXXX-XXXX-XXXX).'))
    // A host keeps its certificate for life, and a host id is no secret: a sign-in for a saved host must name the
    // certificate it is pinned to, or anyone's host could take its place here (as Android's PairingFlow.conflict).
    // Checked on the link before redeeming, so its one-time token is not spent; Redeem then holds the host to the link.
    const q = new URLSearchParams(pairLink.slice(pairLink.indexOf('?') + 1))
    const norm = (fp: string) => fp.toLowerCase().replace(/^sha256:/, '').replace(/[^0-9a-f]/g, '')
    const old = loadHosts().find((x) => x.hostId === q.get('h'))
    if (old && norm(old.fingerprint) !== norm(q.get('fp') ?? '')) {
      throw new Error(t('{host} is already signed in here with another certificate: this code is for a different machine using its id. If that host really was set up again, remove it first, then sign in.', { host: old.hostName || old.hostId }))
    }
    const h = JSON.parse(await redeemLink(w, pairLink, name)) as RelayHost
    saveHosts([...loadHosts().filter((x) => x.hostId !== h.hostId), h])
    return info(h)
  }

  // The hosted page opened at `#pair=<code>&r=<relay>` (a phone's QR code): taken out of the address at once, and
  // handed to the sign-in form for the user to confirm, never redeemed on its own (a link from someone else would
  // sign this browser in to their host).
  let opened: string | undefined = codeOf(location.hash) ? location.hash : undefined
  if (opened) history.replaceState(null, '', location.pathname + location.search)

  return {
    ...base,
    hosts: {
      async list() {
        return loadHosts().map(info)
      },
      async add(h) {
        return redeem(h.link.trim(), h.deviceName || deviceName())
      },
      async remove(id) {
        const h = find(id)
        if (!h) return
        // Signing out also unpairs this browser on the host (RevokeSelf), so its token is no use to anyone who copies it.
        // The relay client loads first: a page that can't load it keeps the host (and says so) rather than forget a
        // token the host still accepts. A host that doesn't answer within 10 s is forgotten here all the same.
        const w = await meshWasm()
        await new Promise<void>((done) => {
          const t = setTimeout(done, 10000)
          w.request(JSON.stringify(h), { method: 'POST', path: '/agentmesh.v1.MeshService/RevokeSelf', headers: { 'content-type': 'application/json' }, body: new TextEncoder().encode('{}') }, (e) => {
            if (e.type === 'end' || e.type === 'error') {
              clearTimeout(t)
              done()
            }
          })
        })
        saveHosts(loadHosts().filter((x) => x.hostId !== id))
        await forgetPush(id, loadHosts().length === 0).catch(() => {})
        w.forget(JSON.stringify(h))
      },
    },
    request(hostId, req, onEvent) {
      const h = find(hostId)
      if (!h) {
        queueMicrotask(() => onEvent({ type: 'error', code: 'unknown-host', message: t('this browser is not signed in to that host') }))
        return () => {}
      }
      let cancel: (() => void) | undefined
      let live = true
      void meshWasm().then(
        (w) => {
          if (!live) return
          cancel = w.request(JSON.stringify(h), req, (e) => {
            if (!live) return
            if (e.type === 'head' && e.status === 401) {
              // The host no longer knows this device (it was revoked there): signed out of it, back to the list.
              saveHosts(loadHosts().filter((x) => x.hostId !== hostId))
              location.reload()
            }
            // The relay drops a revoked device's token, so the host never answers its 401: say what to do. Not a sign-out:
            // that would take the relay's word for it.
            const refused = e.type === 'error' && e.message.includes('relay rejected client token')
            onEvent(refused ? { ...e, message: t('this browser’s sign-in is refused (revoked there?): remove the host under Hosts and sign in again') } : e)
          })
        },
        (err: unknown) => live && onEvent({ type: 'error', code: 'unreachable', message: err instanceof Error ? err.message : String(err) }),
      )
      return () => {
        live = false
        quietly(cancel)
      }
    },
    openSocket(hostId, path, onEvent) {
      const h = find(hostId)
      let sock: ReturnType<Awaited<ReturnType<typeof meshWasm>>['openSocket']> | undefined
      let closed = false
      if (!h) queueMicrotask(() => onEvent({ type: 'error', code: 'unknown-host', message: t('this browser is not signed in to that host') }))
      else
        void meshWasm().then(
          (w) => {
            if (!closed) sock = w.openSocket(JSON.stringify(h), path, onEvent)
          },
          (err: unknown) => onEvent({ type: 'error', code: 'unreachable', message: err instanceof Error ? err.message : String(err) }),
        )
      return {
        send: (data) => quietly(() => sock?.send(data)),
        close: () => {
          closed = true
          quietly(() => sock?.close())
        },
      }
    },
    takeLink() {
      const link = opened
      opened = undefined
      return link ? { link, hostName: '' } : undefined
    },
    browserSignIn: {
      defaultRelay,
      newCode: async () => (await meshWasm()).newCode(),
      browserLink: async (code, relay) => (await meshWasm()).browserURI(code, relay),
      async readCode(code, relay, wait) {
        return (await (await meshWasm()).readDrop(relay, code, wait)) || undefined
      },
    },
  }
}

/** Calls a handle of the relay client that may be released already (its call or socket ended): that throws, and there is nothing left to do. */
function quietly(f: (() => void) | undefined) {
  try {
    f?.()
  } catch {
    // released: the call or socket already ended
  }
}
