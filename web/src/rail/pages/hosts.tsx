import { Code, ConnectError } from '@connectrpc/connect'
import { CircleCheck, Clock, ExternalLink, Globe, Info, Monitor, Network, Plus, QrCode as QrIcon, Server, Smartphone } from 'lucide-react'
import { useEffect, useState } from 'react'
import { createPairing, listDevices, pairBrowser, revokeDevice, setHostOwned, setTailnet, tailnetStatus } from '@/actions'
import { QrCode } from '@/components/qr-code'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { useApp, useAppState, useHostState } from '@/context'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import type { TailnetStatusResponse } from '@/gen/agentmesh/v1/mesh_pb'
import type { Device } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { setDevices, type HostState } from '@/store'
import { safeLoginUrl, tailnetAddresses, tailnetRunning, tailnetStateLabel } from '@/tailnet'
import { ask } from '../ask'
import { Toggle } from '../parts/form'
import { href, up } from '../router'
import { HostedSignIn } from '../sign-in'
import { openForm, type FormField } from './form'
import { ago, Beside, Btn, Column, CopyButton, DetailHead, Entries, Entry, Fact, Group, More, Nothing, Page, Problem, Row, RowsSkeleton, Section, Tag, tell, useAct, useRead } from './kit'
import { t, tr, dateLocale } from '@/lang'

const DOCS = 'https://github.com/Luisotee/agent-mesh/blob/main/docs'
const HOSTED_RELAY = 'https://relay.agent-mesh.luisotee.com'
/** The id of the host's own device: the only one that may list or revoke devices, and on a host from before General pair one (docs/relay.md). */
const LOCAL_DEVICE = 'device-local'
const sameRelay = (r: string) => r.trim().replace(/\/+$/, '').toLowerCase() === HOSTED_RELAY

/** What was made to get a device in: a pairing link, or a code for a browser. */
interface Made { title: string; link: string; code: string; until: number; pairing: string; name: string; known: Set<string> }

export function HostsPage({ sub }: { sub?: string }) {
  const app = useApp()
  const hosts = useAppState((s) => s.hosts)
  const [adding, setAdding] = useState(false)
  const picked = hosts.find((h) => h.info.id === sub)
  const host = picked ?? hosts[0]!
  // The page a daemon serves is that one computer's.
  const many = !!app.api.browserSignIn
  const add = many && <Btn icon={Plus} onClick={() => setAdding(true)}>{t('Add host')}</Btn>
  return (
    <Page id="hosts" actions={add} within={many && picked ? { name: picked.info.name, up: () => up({ at: 'page', page: 'hosts' }) } : undefined}>
      {many ? <Beside open={!!picked} list={<Entries>{hosts.map((h) => <HostEntry key={h.info.id} host={h} on={h === host} />)}</Entries>}><Detail key={host.info.id} host={host} titled={!!picked} /></Beside> : <Detail host={host} />}
      <Dialog open={adding} onOpenChange={setAdding}>
        <DialogContent title={t("Add a host")}>{many && <HostedSignIn onDone={() => setAdding(false)} />}</DialogContent>
      </Dialog>
    </Page>
  )
}

function HostEntry({ host, on }: { host: HostRuntime; on: boolean }) {
  const up = useHostState(host, (s) => s.conn.kind === 'ready')
  return <Entry icon={Server} name={host.info.name} on={on} href={href({ at: 'page', page: 'hosts', sub: host.info.id })} note={up ? undefined : <span className="text-needtx">{t('offline')}</span>} />
}

function Detail({ host, titled }: { host: HostRuntime; titled?: boolean }) {
  const app = useApp()
  const conn = useHostState(host, (s) => s.conn)
  const daemon = useHostState(host, (s) => s.daemon)
  // By the last hello: a connection that drops for a moment must not take away a link just made.
  const own = useHostState(host, (s) => s.daemon?.actor?.id === LOCAL_DEVICE)
  const full = useHostState(host, (s) => s.daemon?.actor?.class === ActorClass.DEVICE || s.daemon?.actor?.id === LOCAL_DEVICE)
  const relay = !!daemon?.capabilities.includes('relay')
  const pairs = own || (full && !!daemon?.capabilities.includes('general'))
  const [made, setMade] = useState<Made>()
  const [log, setLog] = useState(false)
  const [tailnet, setTailnetNow] = useState<TailnetStatusResponse>()
  const reach = [daemon?.capabilities.includes('tls'), tailnet && tailnetRunning(tailnet), relay].some(Boolean)
  const known = () => new Set(host.store.getState().devices.map((d) => d.id))

  const pair = () => {
    const addresses = tailnet ? tailnetAddresses(tailnet) : []
    openForm({
      title: t('Pair a device'), verb: t('Make link'),
      fields: [
        ...(reach || !own ? [] : [{ kind: 'note', text: t('Other machines can’t reach this host yet: turn Tailscale on, or start meshd with --listen or a relay.') } satisfies FormField]),
        { key: 'name', label: t('Name'), kind: 'line', placeholder: t('Its own name when empty') },
        { key: 'ttl', label: t('Link lasts'), kind: 'segments', options: [['600', t('10 min')], ['3600', t('1 hour')], ['86400', t('24 hours')]] },
        { key: 'way', label: t('Reached through'), kind: 'segments', options: [['', t('Automatic')], ...(addresses.length > 0 ? [['tailnet', 'Tailscale'] as const] : []), ['address', t('Address')]] }, // lang:ok: a product name
        { key: 'address', label: t('This host’s address'), kind: 'line', placeholder: 'https://192.168.1.5:9443', when: (v) => v.raw('way') === 'address' },
        { key: 'read', label: t('Only look, not act'), kind: 'switch' },
      ],
      run: async (v) => {
        const way = v.raw('way')
        if (way === 'address' && !v.text('address')) throw new Error(t('Enter the address.'))
        const before = known()
        const r = await createPairing(host.client, { name: v.text('name'), readOnly: v.on('read'), ttlSeconds: Number(v.raw('ttl')), directUrl: way === 'tailnet' ? addresses[0]! : way === 'address' ? v.text('address') : '' })
        setMade({ title: t('Pairing link'), link: r.uri, code: '', until: Number(r.expiresAt?.seconds ?? 0n) * 1000, pairing: r.pairingId, name: v.text('name'), known: before })
      },
    })
  }
  const remove = () => ask({ title: t('Remove “{name}”?', { name: host.info.name }), text: t('Only from this browser: its agents keep running, and this browser stays paired until the host revokes it.'), action: t('Remove'), danger: true, run: () => app.removeHost(host.info.id) })

  return (
    <Column>
      <DetailHead name={host.info.name} titled={titled}>
        {pairs && <Btn main icon={Smartphone} disabled={conn.kind !== 'ready'} onClick={pair}>{t('Pair device')}</Btn>}
        <More of={host.info.name} entries={[{ label: t('Connection log'), onSelect: () => setLog(true) }, { label: t('Reconnect'), onSelect: () => host.connection.retryNow() }, 'separator', { label: t('Remove'), destructive: true, onSelect: remove }]} />
      </DetailHead>
      {conn.kind !== 'ready' && (conn.kind === 'connecting' ? <p role="status" className="text-muted-foreground">{t('Connecting')}</p> : <Problem why={t('Can’t be reached: {why}', { why: conn.kind === 'reconnecting' ? conn.error : conn.message })} onRetry={() => host.connection.retryNow()} />)}
      <Group>
        <Fact name={t('Address')} value={host.info.target} />
        {daemon && <Fact name={t('Host version')} value={daemon.version} />}
        {daemon?.relayUrl && <Fact name={t('Relay')} value={daemon.relayUrl} />}
      </Group>
      {full && (relay || (own && daemon?.capabilities.includes('web'))) && <Browsers host={host} own={own} relay={relay} known={known} onMade={setMade} />}
      {own ? <><Tailnet host={host} onStatus={setTailnetNow} /><Devices host={host} /></> : <p className="text-sm text-muted-foreground">{pairs ? t('Devices are listed and revoked on the host itself.') : t('Devices are paired and revoked on the host itself.')}</p>}
      <Dialog open={!!made} onOpenChange={(o) => !o && setMade(undefined)}>
        {made && <DialogContent title={made.title}><Shown host={host} made={made} /></DialogContent>}
      </Dialog>
      <Dialog open={log} onOpenChange={setLog}>
        <DialogContent title={t('Connection to {name}', { name: host.info.name })} className="w-[min(44rem,calc(100vw-2rem))]"><Log host={host} /></DialogContent>
      </Dialog>
    </Column>
  )
}

const Log = ({ host }: { host: HostRuntime }) => {
  const log = useHostState(host, (s) => s.log)
  return (
    <ol className="max-h-96 overflow-y-auto rounded-[10px] bg-background px-3 py-2 font-mono text-[12.5px]">
      {log.length === 0 && <li className="text-muted-foreground">{t('Nothing yet')}</li>}
      {log.map((l, i) => <li key={i} className="flex gap-3 py-0.5"><time className="shrink-0 text-muted-foreground">{new Date(l.at).toLocaleTimeString(dateLocale(), { hour: '2-digit', minute: '2-digit', second: '2-digit' })}</time><span className="min-w-0 break-words">{l.text}</span></li>)}
    </ol>
  )
}

/** Signing a browser in: with this host's own page where it runs, or from anywhere through its relay by a code. */
function Browsers({ host, own, relay, known, onMade }: { host: HostRuntime; own: boolean; relay: boolean; known: () => Set<string>; onMade: (m: Made) => void }) {
  const app = useApp()
  const { busy, act } = useAct()
  const relayUrl = useHostState(host, (s) => s.daemon?.relayUrl ?? '')
  const at = host.info.target.replace(/:\d+$/, '').replace(/^\[|\]$/g, '')
  const here = own && host.info.kind === 'tcp' && (at === 'localhost' || at === '::1' || at.startsWith('127.'))
  const note: FormField[] = relayUrl && !sameRelay(relayUrl) ? [{ kind: 'note', text: t('This host has a relay of its own ({url}): open the link or scan the QR code, and the relay needs a public HTTPS certificate.', { url: relayUrl }) }] : []
  const look: FormField = { key: 'read', label: t('Only look, not act'), kind: 'switch' }
  const show = () => openForm({
    title: t('Sign in a browser'), about: t('It gets this browser’s access, until you revoke it.'), verb: t('Show code'), fields: [...note, look],
    run: async (v) => {
      const before = known()
      const r = await pairBrowser(host.client, { code: '', readOnly: v.on('read') })
      onMade({ title: t('Browser code'), link: r.url, code: r.code, until: Number(r.expiresAt?.seconds ?? 0n) * 1000, pairing: '', name: '', known: before })
    },
  })
  const approve = () => openForm({
    title: t('Sign a browser in to {name}', { name: host.info.name }), verb: t('Sign in'),
    about: t('Only for a browser in front of you now. If someone sent you this code, stop: it signs their browser in, with control of this host.'),
    fields: [{ key: 'code', label: t('The browser’s code'), kind: 'line', placeholder: 'XXXX-XXXX-XXXX-XXXX' }, look],
    run: async (v) => {
      if (!v.text('code')) throw new Error(t('Enter the code.'))
      const r = await pairBrowser(host.client, { code: v.text('code'), readOnly: v.on('read') })
      app.notify(t('The browser showing {code} signs in now', { code: r.code }))
    },
  })
  const open = () => act(async () => {
    const r = await createPairing(host.client, { name: '', readOnly: false, ttlSeconds: 600, directUrl: '', web: true })
    if (!r.webUrl) throw new Error(t('The host gave no page to open.'))
    app.api.openExternal(r.webUrl)
  })
  return (
    <Section name={t('Browsers')}>
      <Group>
        {here && <Row icon={Monitor} name={t('On this computer')} actions={<Btn icon={ExternalLink} disabled={busy} onClick={open}>{t('Open in browser')}</Btn>} />}
        {relay && <Row icon={Globe} name={t('Anywhere')} lines={[<>{t('Through the relay, end to end encrypted.')} <a href={`${DOCS}/relay-privacy.md`} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 underline underline-offset-2 hover:text-foreground"><Info aria-hidden className="size-3.5" />{t('What the relay sees')}</a></>]} actions={<><Btn onClick={approve}>{t('Enter its code')}</Btn><Btn onClick={show}>{t('Show a code')}</Btn></>} />}
      </Group>
    </Section>
  )
}

/** Which of the new devices used a link: the one the host says; else the one with its name, or with no name the only one. */
function usedBy(m: Made, s: HostState): Device | undefined {
  const fresh = s.devices.filter((d) => !m.known.has(d.id))
  const exact = m.pairing ? fresh.find((d) => s.pairedVia[d.id] === m.pairing) : undefined
  if (exact) return exact
  const open = fresh.filter((d) => !s.pairedVia[d.id])
  return m.name ? open.find((d) => d.name === m.name) : open.length === 1 ? open[0] : undefined
}

function Shown({ host, made }: { host: HostRuntime; made: Made }) {
  const used = useHostState(host, (s) => usedBy(made, s))
  const skew = useHostState(host, (s) => s.clockSkewMs)
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(t)
  }, [])
  // By the host's clock, which is the one that ends it.
  const left = made.until ? Math.max(0, Math.floor((made.until - now - skew) / 1000)) : 1
  if (used) return <p role="status" className="flex flex-col items-center gap-3 py-5 font-semibold"><CircleCheck aria-hidden className="size-10 text-state-done" />{t('Paired: {name}', { name: used.name || used.id })}</p>
  if (left === 0) return <p role="status" className="flex flex-col items-center gap-3 py-5"><Clock aria-hidden className="size-10 text-muted-foreground" />{t('Expired: make another one')}</p>
  const copied = made.link || made.code
  return (
    <div className="flex flex-col items-center gap-4">
      {made.link && <QrCode text={made.link} label={t('{title} as a QR code', { title: made.title })} className="size-[min(260px,70vw)] rounded-xl" />}
      {made.code && <p className="font-mono text-xl select-all">{made.code}</p>}
      {made.link && <p className="text-center text-sm text-muted-foreground">{t('Can’t scan it? Copy the link and send it to that device.')}</p>}
      <CopyButton text={copied} of={made.link ? t('link') : t('code')} word={made.link ? t('Copy link') : t('Copy code')} />
      <p className="text-center text-sm text-muted-foreground tabular-nums">{t('Works once, for {time}. Whoever has it gets in.', { time: left >= 3600 ? t('{h} h {m} min', { h: Math.floor(left / 3600), m: Math.floor((left / 60) % 60) }) : `${Math.floor(left / 60)}:${String(left % 60).padStart(2, '0')}` })}</p>
    </div>
  )
}

function Devices({ host }: { host: HostRuntime }) {
  const app = useApp()
  const devices = useHostState(host, (s) => s.devices)
  const read = useRead(host, 'devices', () => listDevices(host.client).then((r) => host.store.setState(setDevices(r.devices))))
  const { busy, act } = useAct()
  const patch = (f: (d: Device[]) => Device[]) => host.store.setState((s) => ({ devices: f(s.devices) }))
  const revoke = (d: Device, name: string) => ask({
    title: t('Revoke “{name}”?', { name }), text: t('It is disconnected at once and must be paired again.'), action: t('Revoke'), danger: true,
    run: () => revokeDevice(host.client, d.id).then(() => patch((all) => all.filter((x) => x.id !== d.id))),
  })
  return (
    <Section name={t('Paired devices')} count={devices.length || undefined}>
      {read.error && <Problem why={read.error} onRetry={read.again} />}
      {read.loading && devices.length === 0 ? <RowsSkeleton rows={2} label={t("Reading the paired devices")} /> : !read.error && (
        <Group>
          {devices.length === 0 && <Nothing>{t('No device yet')}</Nothing>}
          {devices.map((d) => {
            const name = d.name || d.id
            const isHost = d.class === ActorClass.HOST
            return <Row key={d.id} icon={isHost ? Server : Smartphone} name={name} lines={[t('Paired {ago}', { ago: ago(host, Number(d.createdAt?.seconds ?? 0n) * 1000) })]}
              chips={<>{d.class === ActorClass.READ_ONLY_DEVICE && <Tag>{t('Only looks')}</Tag>}{isHost && <Tag>{t('Host')}</Tag>}</>}
              actions={<>
                {isHost && <label title={t("It may use this host’s knowledge and secrets")} className="flex cursor-pointer items-center gap-2 px-2 text-sm">{t('My own')}<Toggle aria-label={t('{name} is my own host', { name })} on={d.owned} disabled={busy} onChange={(owned) => act(() => setHostOwned(host.client, d.id, owned).then(() => patch((all) => all.map((x) => (x.id === d.id ? { ...x, owned } : x)))))} /></label>}
                {d.id !== LOCAL_DEVICE && <Btn aria-label={t('Revoke {name}', { name })} onClick={() => revoke(d, name)}>{t('Revoke')}</Btn>}
              </>} />
          })}
        </Group>
      )}
      {devices.length > 0 && <button type="button" onClick={() => app.api.openExternal(`${DOCS}/relay-privacy.md`)} className="cursor-pointer self-start text-sm text-muted-foreground underline underline-offset-2 hover:text-foreground">{t('What the relay sees')}</button>}
    </Section>
  )
}

/** The host's built-in Tailscale node. Only the host's own device may ask: its login page joins the node to the tailnet of whoever opens it. */
function Tailnet({ host, onStatus }: { host: HostRuntime; onStatus: (t: TailnetStatusResponse | undefined) => void }) {
  const app = useApp()
  const up = useHostState(host, (s) => s.conn.kind === 'ready')
  const [status, setStatus] = useState<TailnetStatusResponse>()
  const [error, setError] = useState('')
  const [none, setNone] = useState(false)
  const [qr, setQr] = useState(false)
  useEffect(() => {
    if (!up) return
    let timer: ReturnType<typeof setTimeout> | undefined
    let live = true
    // Asked often while it comes up or waits for a login, then now and then.
    const look = () => void tailnetStatus(host.client).then((t) => {
      if (!live) return
      setStatus(t)
      onStatus(t)
      setError('')
      timer = setTimeout(look, tailnetRunning(t) || !t.enabled ? 30_000 : 5_000)
    }, (e: unknown) => {
      if (!live) return
      if (e instanceof ConnectError && e.code === Code.Unimplemented) return setNone(true)
      setError(e instanceof ConnectError ? e.rawMessage : String(e))
      timer = setTimeout(look, 5_000)
    })
    look()
    return () => {
      live = false
      clearTimeout(timer)
      onStatus(undefined)
    }
  }, [host, up, onStatus])
  if (none || (!status && !error)) return null
  if (!status) return <Section name="Tailscale" /* lang:ok: a product name */><Group><Nothing>{error}</Nothing></Group></Section>
  const login = safeLoginUrl(status.authUrl)
  const change = (on: boolean) => ask({
    title: on ? t('Turn on Tailscale?') : t('Turn off Tailscale?'), text: t('The host’s daemon restarts and this page reconnects. Agents keep running.'), action: on ? t('Turn on') : t('Turn off'),
    run: () => setTailnet(host.client, on).then((r) => app.notify((r.note ? tr(r.note) : r.restartNeeded && !r.restarting ? t('Saved. Restart meshd for it to take effect.') : t('The host is restarting')))),
  })
  return (
    <Section name="Tailscale" /* lang:ok: a product name */>
      <Group>
        <Row
          icon={Network} name="Tailscale" // lang:ok: a product name
          chips={status.enabled && <Tag tone={tailnetRunning(status) ? 'done' : 'need'}>{tailnetStateLabel(status.state)}</Tag>}
          lines={[!status.enabled && t('Reach this host from your tailnet')]}
          wrong={status.problems.map((p) => tr(p)).join(' ') || error || undefined}
          actions={<>
            {login && <><Btn icon={QrIcon} aria-label={t("Show the login as a QR code")} onClick={() => setQr(true)}>{t('QR code')}</Btn><Btn main icon={ExternalLink} onClick={() => app.api.openExternal(login)}>{t('Log in')}</Btn></>}
            <Btn onClick={() => change(!status.enabled)}>{status.enabled ? t('Turn off') : t('Turn on')}</Btn>
          </>}
        />
        {status.enabled && [[t('Node'), status.hostname], ['MagicDNS', status.dnsName.replace(/\.$/, '')] /* lang:ok: a product name */, [t('Addresses'), status.addresses.join(', ')], [t('Control server'), status.controlUrl]].map(([n, v]) => v && <Fact key={n} name={n!} value={v} />)}
      </Group>
      <Dialog open={qr && !!login} onOpenChange={setQr}>
        {login && <DialogContent title={t("Log in to Tailscale")} className="w-[min(24rem,calc(100vw-2rem))]"><QrCode text={login} label={t("Tailscale login as a QR code")} className="size-64 self-center rounded-xl" /></DialogContent>}
      </Dialog>
    </Section>
  )
}
