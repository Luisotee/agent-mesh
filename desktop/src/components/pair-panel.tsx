import { Check, Copy, Smartphone } from 'lucide-react'
import { useEffect, useMemo, useRef, useState } from 'react'
import { createPairing, listDevices, revokeDevice, setHostOwned } from '@/actions'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { SkeletonLines } from '@/components/ui/skeleton'
import { Input, Select } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { useApp, useHostState } from '@/context'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import type { CreatePairingResponse } from '@/gen/agentmesh/v1/mesh_pb'
import type { Device } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { setDevices } from '@/store'
import { RelayBrowserSignIn } from './browser-code'
import { QrCode } from './qr-code'
import { TailnetPanel } from './tailnet-panel'

const NONE: string[] = []

const LIFETIMES = [
  { label: '10 minutes', seconds: 600 },
  { label: '1 hour', seconds: 3600 },
  { label: '24 hours', seconds: 86400 },
]

/** The id of the host's own device (docs/relay.md): the only one that may pair, list or revoke devices. */
export const LOCAL_DEVICE = 'device-local'

/** Whether this app is the host's own device, so the host will let it manage paired devices. */
export function canPair(host: HostRuntime['store']): boolean {
  const s = host.getState()
  return s.conn.kind === 'ready' && s.conn.hello.actor?.id === LOCAL_DEVICE
}

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
/** Which of the new devices used a link, when the host doesn't say: the one that has its name, or with no name the only one. */
function guess(fresh: Device[], name: string): Device | undefined {
  return name ? fresh.find((d) => d.name === name) : fresh.length === 1 ? fresh[0] : undefined
}
const when = (d: Device) => (d.createdAt ? new Date(Number(d.createdAt.seconds) * 1000).toLocaleString() : '')

/**
 * Pair a device: a one-time link and its QR code for another app (an Android phone, another desktop) to add this
 * host, and the list of devices already paired with a way to revoke each. Only the host's own device may do it,
 * so the screen is offered only there; the host refuses anyone else.
 */
export function PairPanel({ host }: { host: HostRuntime }) {
  // By the last hello, as the sidebar's menu does: a connection that drops for a moment must not unmount the panel
  // and lose a link or code just made.
  const local = useHostState(host, (s) => (s.conn.kind === 'ready' ? s.conn.hello.actor?.id : s.daemon?.actor?.id) === LOCAL_DEVICE)
  if (local) return <LocalPairPanel host={host} />
  // A paired device may not pair devices or list them, but it may sign a browser in by a code.
  return (
    <section aria-label="Sign in a browser" className="flex min-h-0 flex-1 flex-col gap-6 overflow-y-auto p-6">
      <header className="flex flex-col gap-1">
        <h1 className="text-base font-semibold">Sign in a browser to {host.info.name}</h1>
      </header>
      <RelayBrowserSignIn host={host} />
    </section>
  )
}

function LocalPairPanel({ host }: { host: HostRuntime }) {
  const app = useApp()
  const devices = useHostState(host, (s) => s.devices)
  const caps = useHostState(host, (s) => s.daemon?.capabilities ?? NONE)
  // A direct route is the --listen address, or the built-in Tailscale node (--tailscale) while it runs: a node that
  // needs a login or is stopped has no address to put in a link. Until the node has answered, it is not called down.
  const [tailnetUp, setTailnetUp] = useState<boolean>()
  const direct = caps.includes('tls') || (caps.includes('tailscale') && tailnetUp !== false)
  const reachable = direct || caps.includes('relay')
  const [name, setName] = useState('')
  const [readOnly, setReadOnly] = useState(false)
  const [lifetime, setLifetime] = useState(600)
  const [directUrl, setDirectUrl] = useState('')
  const [made, setMade] = useState<{ res: CreatePairingResponse; known: Set<string>; name: string }>()
  // A made link opens at its heading: the form it replaces was far down the page, and the page would stay scrolled past it.
  const madeRef = useRef<HTMLDivElement>(null)
  const madeId = made?.res.uri
  useEffect(() => {
    if (madeId) madeRef.current?.scrollIntoView({ block: 'start' })
  }, [madeId])
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [loaded, setLoaded] = useState(false)
  const [copied, setCopied] = useState(false)

  useEffect(() => {
    let live = true
    listDevices(host.client).then(
      (r) => {
        if (live) host.store.setState(setDevices(r.devices))
        if (live) setLoaded(true)
      },
      (e: unknown) => {
        if (live) setError(say(e))
      },
    )
    return () => {
      live = false
    }
  }, [host])

  // The host says which link a device came through (`DevicePaired.pairingId`), so the new device is the one whose link
  // is this one. A device it says nothing about (a host from before the field, or an event we missed): then the name the link was made with (the device may give
  // its own instead), or, with no name, the only device that appeared since, is what there is to go by. Anything else
  // is left open: the link stays, and the note says who appeared, not whether the link was used.
  const pairedVia = useHostState(host, (s) => s.pairedVia)
  const fresh = made ? devices.filter((d) => !made.known.has(d.id)) : []
  const exact = made?.res.pairingId ? fresh.find((d) => pairedVia[d.id] === made.res.pairingId) : undefined
  // A device the host says another link made is not this one; one it says nothing about (its event was missed) may be.
  const paired = made ? exact ?? guess(fresh.filter((d) => !pairedVia[d.id]), made.name) : undefined
  const others = fresh.filter((d) => d !== paired)
  const skew = useHostState(host, (s) => s.clockSkewMs)
  const expired = useExpired(made?.res.expiresAt, skew)
  async function create(e: React.FormEvent) {
    e.preventDefault()
    // The devices already paired are what tells a new one from them: wait for the list.
    if (busy || !loaded) return
    setBusy(true)
    setError('')
    try {
      const res = await createPairing(host.client, { name: name.trim(), readOnly, ttlSeconds: lifetime, directUrl: directUrl.trim() })
      setMade({ res, known: new Set(host.store.getState().devices.map((d) => d.id)), name: name.trim() })
      setCopied(false)
    } catch (err) {
      setError(say(err))
    } finally {
      setBusy(false)
    }
  }

  async function copy(text: string) {
    try {
      await navigator.clipboard.writeText(text)
      setCopied(true)
    } catch {
      setError("couldn't copy: select the link and copy it")
    }
  }

  return (
    <section aria-label="Pair a device" className="flex min-h-0 flex-1 flex-col gap-6 overflow-y-auto p-6">
      <header className="flex flex-col gap-1">
        <h1 className="text-base font-semibold">Pair a device with {host.info.name}</h1>
        <p className="text-xs text-muted-foreground">
          Make a one-time link for another app (a phone, another desktop). It works once and expires; whoever has it can pair until then, so treat it like a password.
        </p>
        <p className="text-xs text-muted-foreground" data-testid="relay-notice">
          By default devices reach this host through agent-mesh's hosted relay: end-to-end encrypted, nothing stored, short logs; it can see IPs, timing and volume.{' '}
          <button type="button" onClick={() => app.api.openExternal('https://github.com/Luisotee/agent-mesh/blob/main/docs/relay-privacy.md')} className="underline underline-offset-2 outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring">Privacy</button>
          {' · '}
          <button type="button" onClick={() => app.api.openExternal('https://github.com/Luisotee/agent-mesh/blob/main/docs/self-hosting.md')} className="underline underline-offset-2 outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring">Self-host it</button>
        </p>
      </header>

      <TailnetPanel key={host.info.id} host={host} onUse={made ? undefined : setDirectUrl} onRunning={setTailnetUp} />

      {caps.includes('web') && onThisMachine(host.info) && <BrowserLink host={host} />}
      {caps.includes('relay') && <RelayBrowserSignIn host={host} />}

      {!made && (
        <form onSubmit={create} className="flex max-w-md flex-col gap-3">
          <Field label="Name of the device" hint="Optional; the device may give its own name.">
            <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="Pixel 9" />
          </Field>
          <Field label="Link lasts">
            <Select value={lifetime} onChange={(e) => setLifetime(Number(e.target.value))}>
              {LIFETIMES.map((l) => (
                <option key={l.seconds} value={l.seconds}>{l.label}</option>
              ))}
            </Select>
          </Field>
          <Field
            label="Address the device reaches this host at"
            hint={
              direct
                ? 'https://host:port of this host\'s --listen address, or its tailnet address above, if another device reaches it directly (the host\'s own tailnet or listen address when empty). A relay needs no address.'
                : 'This host does not listen for other machines (no --listen, and no running --tailscale node). With a relay set up the device needs no address.'
            }
          >
            <Input value={directUrl} onChange={(e) => setDirectUrl(e.target.value)} placeholder="https://192.168.1.5:9443" spellCheck={false} />
          </Field>
          <label className="flex items-center gap-2 text-xs">
            <input type="checkbox" checked={readOnly} onChange={(e) => setReadOnly(e.target.checked)} /> Read-only: the device can look but not act
          </label>
          {!reachable && (
            <p role="note" className="text-xs text-state-needs">
              This host has no direct TLS listener, no running Tailscale node and no relay, so a device on another machine can't reach it, and the host refuses to make a link until it has one (it says why). Turn Tailscale on above, or start meshd with <code className="font-mono">--listen</code> or the relay flags; a link for a direct address needs the address typed in.
            </p>
          )}
          {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
          <Button type="submit" disabled={busy || !loaded}>Create pairing link</Button>
        </form>
      )}

      {made && (
        <div ref={madeRef} className="flex scroll-mt-4 flex-col items-start gap-4" data-testid="pairing">
          <h2 className="text-sm font-semibold">{paired ? 'Device paired' : 'Scan or copy the pairing link'}</h2>
          {paired ? (
            <p role="status" className="flex items-center gap-2 text-sm font-medium text-state-done">
              <Check className="size-4" /> Paired: {paired.name}
            </p>
          ) : expired ? (
            <p role="status" className="text-sm text-muted-foreground">This link has expired. Make another one.</p>
          ) : (
            <>
              <QrCode text={made.res.uri} label="Pairing QR code" />
              <div className="flex w-full max-w-xl flex-col gap-1.5">
                <label htmlFor="pairing-link" className="text-xs font-medium text-muted-foreground">Pairing link</label>
                <div className="flex gap-2">
                  <Input id="pairing-link" readOnly value={made.res.uri} className="font-mono text-xs" onFocus={(e) => e.currentTarget.select()} />
                  <Button variant="outline" onClick={() => void copy(made.res.uri)}>
                    {copied ? <Check /> : <Copy />} {copied ? 'Copied' : 'Copy'}
                  </Button>
                </div>
                <Expiry at={made.res.expiresAt} />
              </div>
            </>
          )}
          {!paired && others.length > 0 && (
            <p role="note" className="text-xs text-muted-foreground">
              {others.map((d) => d.name || d.id).join(', ')} paired meanwhile, and it can't be told whether through this link. The link stays until it expires or you make another.
            </p>
          )}
          {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
          <Button variant="secondary" onClick={() => setMade(undefined)}>{paired ? 'Pair another device' : 'Make another link'}</Button>
        </div>
      )}

      <div className="flex max-w-2xl flex-col gap-2">
        <h2 className="text-sm font-semibold">Paired devices</h2>
        {!loaded && !error && <SkeletonLines label="Loading the paired devices" lines={2} />}
        {loaded && devices.length === 0 && <p className="text-xs text-muted-foreground">No device is paired yet.</p>}
        {devices.length > 0 && (
          <ul aria-label="Paired devices" className="divide-y rounded-lg border bg-card">
            {devices.map((d) => (
              <DeviceRow key={d.id} host={host} device={d} />
            ))}
          </ul>
        )}
      </div>
    </section>
  )
}

/**
 * A link that signs a browser in to this host's web client (`mesh pair --web`): it needs no relay or address, since the
 * browser opens the page from the host itself. The token is in the link's fragment, which a browser never sends anywhere.
 */
/**
 * Whether the host runs on the machine this window is on: a state dir, an address at loopback, or the daemon the app
 * scans for. A browser link opens at the host's own loopback address, which is only this machine's for such a host.
 */
function onThisMachine(info: HostRuntime['info']): boolean {
  if (info.here === true || info.kind === 'state-dir') return true
  if (info.kind !== 'tcp') return false
  const name = info.target.replace(/:\d+$/, '').replace(/^\[|\]$/g, '')
  return name === 'localhost' || name === '::1' || /^127\./.test(name)
}

function BrowserLink({ host }: { host: HostRuntime }) {
  const app = useApp()
  const [url, setUrl] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [copied, setCopied] = useState(false)
  async function make() {
    setBusy(true)
    setError('')
    try {
      const res = await createPairing(host.client, { name: '', readOnly: false, ttlSeconds: 600, directUrl: '', web: true })
      setUrl(res.webUrl)
      setCopied(false)
    } catch (err) {
      setError(say(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="flex max-w-xl flex-col gap-2">
      <h2 className="text-sm font-semibold">Sign in a browser</h2>
      <p className="text-xs text-muted-foreground">
        This host serves its own web client. Make a one-time link (10 minutes) and open it in the browser on this computer; it works once and the browser stays signed in until you revoke it below.
      </p>
      {url ? (
        <div className="flex flex-col gap-1.5">
          <div className="flex gap-2">
            <Input readOnly aria-label="Browser sign-in link" value={url} className="font-mono text-xs" onFocus={(e) => e.currentTarget.select()} />
            <Button
              variant="outline"
              onClick={() => void navigator.clipboard.writeText(url).then(() => setCopied(true), () => setError("couldn't copy: select the link and copy it"))}
            >
              {copied ? <Check /> : <Copy />} {copied ? 'Copied' : 'Copy'}
            </Button>
            <Button variant="outline" onClick={() => app.api.openExternal(url)}>Open</Button>
          </div>
        </div>
      ) : (
        <div>
          <Button variant="outline" disabled={busy} onClick={() => void make()}>Make a browser link</Button>
        </div>
      )}
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
    </div>
  )
}

/** True once the host's clock says the link has stopped working (the host refuses it from then); `skewMs` is the host's clock minus ours. */
function useExpired(at: { seconds: bigint } | undefined, skewMs: number): boolean {
  const ms = at ? Number(at.seconds) * 1000 : undefined
  const [, tick] = useState(0)
  useEffect(() => {
    if (ms === undefined) return
    const left = ms - (Date.now() + skewMs)
    if (left <= 0) return
    const t = setTimeout(() => tick((n) => n + 1), left)
    return () => clearTimeout(t)
  }, [ms, skewMs])
  return ms !== undefined && Date.now() + skewMs >= ms
}

/** When the link stops working, from the host's clock. */
function Expiry({ at }: { at?: { seconds: bigint } }) {
  const text = useMemo(() => (at ? new Date(Number(at.seconds) * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : ''), [at])
  return <p className="text-xs text-muted-foreground">Works once, until {text}.</p>
}

function DeviceRow({ host, device }: { host: HostRuntime; device: Device }) {
  const [confirm, setConfirm] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  const isLocal = device.id === LOCAL_DEVICE
  async function revoke() {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await revokeDevice(host.client, device.id)
      // The DeviceRevoked event takes the row away; so does this, in case it is slow.
      host.store.setState((s) => ({ devices: s.devices.filter((x) => x.id !== device.id) }))
    } catch (e) {
      setError(say(e))
      setConfirm(false)
    } finally {
      setBusy(false)
    }
  }
  async function own(owned: boolean) {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await setHostOwned(host.client, device.id, owned)
      // The HostOwnedChanged event does the same; this is in case it is slow.
      host.store.setState((s) => ({ devices: s.devices.map((x) => (x.id === device.id ? { ...x, owned } : x)) }))
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <li className="flex items-center gap-3 px-3 py-2.5 text-[13px]">
      <Smartphone className="size-4 shrink-0 text-muted-foreground" aria-hidden />
      <div className="min-w-0 flex-1">
        <p className="truncate font-medium">
          {device.name || device.id} {device.class === ActorClass.READ_ONLY_DEVICE && <Badge>read-only</Badge>}
        </p>
        <p className="truncate text-xs text-muted-foreground">Paired {when(device)}</p>
        {device.class === ActorClass.HOST && (
          <label className="mt-1 flex items-center gap-2 text-xs text-muted-foreground">
            <input type="checkbox" checked={device.owned} disabled={busy} onChange={(e) => void own(e.target.checked)} aria-label={`${device.name || device.id} is my own host`} />
            My own host: it may use this host's knowledge and secrets
          </label>
        )}
        {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      </div>
      {!isLocal &&
        (confirm ? (
          <Button size="sm" variant="destructive" disabled={busy} onClick={() => void revoke()} aria-label={`Revoke ${device.name || device.id}`}>
            Revoke {device.name || 'device'}?
          </Button>
        ) : (
          <Button size="sm" variant="outline" onClick={() => setConfirm(true)} aria-label={`Revoke access of ${device.name || device.id}`}>
            Revoke
          </Button>
        ))}
    </li>
  )
}
