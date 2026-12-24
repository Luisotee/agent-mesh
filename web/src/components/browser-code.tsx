import { useEffect, useState } from 'react'
import { pairBrowser } from '@/actions'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { useHostState } from '@/context'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import type { PairBrowserResponse } from '@/gen/agentmesh/v1/mesh_pb'
import type { HostRuntime } from '@/model'
import { QrCode } from './qr-code'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))

/** The hosted relay's HTTP/WebSocket address (daemon/internal/relay/hosted.go): a host on another relay needs its own page. */
const HOSTED_RELAY_URL = 'https://relay.agent-mesh.luisotee.com'

const normRelay = (r: string) => r.trim().replace(/\/+$/, '').toLowerCase()

/** Whether this app may sign a browser in to the host by a code: a full device (not read-only) of a host with a relay. */
export function canSignInBrowser(s: ReturnType<HostRuntime['store']['getState']>): boolean {
  return s.conn.kind === 'ready' && s.conn.hello.actor?.class === ActorClass.DEVICE && (s.daemon?.capabilities ?? []).includes('relay')
}

/**
 * Sign a browser in to the host through its relay (the hosted web client, docs/relay.md "Pairing drops"): show a code
 * the browser types, or approve the code a browser shows. Approving gives that browser this device's access,
 * which is what device-code phishing abuses, so the screen says so before the button and again on it.
 */
export function RelayBrowserSignIn({ host }: { host: HostRuntime }) {
  const [shown, setShown] = useState<PairBrowserResponse>()
  const [code, setCode] = useState('')
  const [readOnly, setReadOnly] = useState(false)
  const [confirming, setConfirming] = useState(false)
  const [approved, setApproved] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const skew = useHostState(host, (s) => s.clockSkewMs)
  const hostRelay = useHostState(host, (s) => s.daemon?.relayUrl ?? '')
  const left = useSecondsLeft(shown?.expiresAt, skew)
  const relay = shown?.relayUrl || hostRelay
  const customRelay = relay !== '' && normRelay(relay) !== normRelay(HOSTED_RELAY_URL)

  async function run(input: { code: string }, done: (r: PairBrowserResponse) => void) {
    setBusy(true)
    setError('')
    try {
      done(await pairBrowser(host.client, { code: input.code, readOnly }))
    } catch (err) {
      setError(say(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="flex max-w-xl flex-col gap-3">
      <h2 className="text-sm font-semibold">Sign in a browser through the relay</h2>
      <p className="text-xs text-muted-foreground">
        For the hosted web client, in a browser anywhere: it reaches {host.info.name} through its relay, encrypted end to end. A browser signed in this way has the same control of {host.info.name} as this app (its agents, terminals and settings) unless it is read-only, and stays signed in until you revoke it.
      </p>
      {customRelay && (
        <p role="note" className="rounded-md border border-state-needs p-2 text-xs">
          This host uses its own relay ({relay}). Sign in by opening the link or scanning the QR code this screen shows — they carry the relay — which works only if that relay has a public HTTPS certificate. Otherwise move this host to the hosted relay: <code className="font-mono">mesh set --key relay.url --value ''</code>, <code className="font-mono">mesh set --key relay.tcp --value ''</code> and <code className="font-mono">mesh set --key relay.hosted --value true</code> (a --relay-url flag or AGENT_MESH_RELAY_URL / AGENT_MESH_RELAY_TCP in a systemd drop-in wins over settings).
        </p>
      )}
      <label className="flex items-center gap-2 text-xs">
        <input type="checkbox" checked={readOnly} onChange={(e) => setReadOnly(e.target.checked)} />
        Read-only (the browser can look but not act)
      </label>

      <div className="flex flex-col gap-2 rounded-lg border bg-card p-3">
        <h3 className="text-xs font-semibold">Show a code for the browser</h3>
        {shown && left > 0 ? (
          <div className="flex flex-col items-start gap-2">
            {shown.url && <QrCode text={shown.url} label="Sign-in link for the browser" />}
            <p className="font-mono text-lg tracking-wider">{shown.code}</p>
            <p className="text-xs text-muted-foreground">
              Type it on the hosted page, {shown.url ? 'or open the link (its QR code holds the relay it needs), ' : ''}within {Math.ceil(left / 60)} min. Whoever enters it first signs in: don't share it.
            </p>
            <Button variant="secondary" size="sm" onClick={() => setShown(undefined)}>Done</Button>
          </div>
        ) : (
          <div>
            <Button variant="outline" disabled={busy} onClick={() => void run({ code: '' }, setShown)}>Show a code</Button>
          </div>
        )}
      </div>

      <form
        className="flex flex-col gap-2 rounded-lg border bg-card p-3"
        onSubmit={(e) => {
          e.preventDefault()
          if (!confirming) return setConfirming(true)
          void run({ code: code.trim() }, (r) => {
            setApproved(r.code)
            setCode('')
            setConfirming(false)
          })
        }}
      >
        <h3 className="text-xs font-semibold">Approve the code a browser shows</h3>
        <Field label="The browser's code" hint="As the hosted page shows it under Show a code (XXXX-XXXX-XXXX-XXXX), or paste its full link.">
          <Input
            value={code}
            onChange={(e) => {
              setCode(e.target.value)
              setConfirming(false)
              setApproved('')
            }}
            placeholder="XXXX-XXXX-XXXX-XXXX"
            autoComplete="off"
            spellCheck={false}
            className="font-mono"
          />
        </Field>
        {confirming && (
          <p role="alert" className="rounded-md border border-state-needs p-2 text-xs">
            This gives the browser showing this code {readOnly ? 'read-only access to' : 'full control of'} {host.info.name}. Approve it only if that browser is in front of you now. If someone sent you this code or asked you to enter it, stop: it would sign their browser in.
          </p>
        )}
        <div>
          <Button type="submit" variant={confirming ? 'default' : 'outline'} disabled={busy || !code.trim()}>
            {confirming ? `Yes, sign this browser in to ${host.info.name}` : 'Approve…'}
          </Button>
        </div>
        {approved && <p role="status" className="text-xs text-muted-foreground">Sent: the browser showing {approved} signs in within a few seconds. It appears in the paired devices.</p>}
      </form>
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
    </div>
  )
}

/** Seconds until `at` by the host's clock (`skewMs` is the host's clock minus ours), ticking each second; 0 once past. */
function useSecondsLeft(at: { seconds: bigint } | undefined, skewMs: number): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!at) return
    const t = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(t)
  }, [at])
  return at ? Math.max(0, Math.floor((Number(at.seconds) * 1000 - (now + skewMs)) / 1000)) : 0
}
