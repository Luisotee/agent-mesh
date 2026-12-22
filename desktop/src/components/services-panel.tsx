import { useEffect, useState } from 'react'
import { connectConnector, decideConnectorRequest, disconnectConnector, finishConnector, listConnectorRequests, listConnectors } from '@/actions'
import { Button } from '@/components/ui/button'
import { Chip, Chips } from '@/components/ui/chip'
import { ConfirmDialog } from '@/components/ui/confirm'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { SkeletonLines } from '@/components/ui/skeleton'
import type { Connector, ConnectorRequest } from '@/gen/agentmesh/v1/connectors_pb'
import type { HostRuntime } from '@/model'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
const HOWTO = 'https://github.com/Luisotee/agent-mesh/blob/main/docs/configuration.md#connected-services'
const ACCOUNTS: Record<string, string> = { google: 'Google', todoist: 'Todoist' }

/**
 * The user's connected services (the same as `mesh connector`): the accounts agents of every CLI may use, and the calls
 * that wait for the user, each shown whole. The sign-in stays on the knowledge home and never reaches this app.
 */
export function ServicesPanel({ host, readOnly }: { host: HostRuntime; readOnly: boolean }) {
  const [list, setList] = useState<Connector[]>()
  const [requests, setRequests] = useState<ConnectorRequest[]>([])
  const [error, setError] = useState('')
  const [note, setNote] = useState('')
  const [again, setAgain] = useState(0)
  const [connecting, setConnecting] = useState<string>()
  const [leaving, setLeaving] = useState<string>()
  const reload = () => setAgain((n) => n + 1)
  useEffect(() => {
    let alive = true
    // The two are read apart: what waits is on this host, and shows even when the home does not answer.
    const read = async () => {
      if (!readOnly) {
        const q = await listConnectorRequests(host.client).catch(() => undefined)
        if (alive && q) setRequests(q.requests)
      }
      try {
        const c = await listConnectors(host.client)
        if (!alive) return
        setList(c.connectors)
        setError('')
      } catch (e) {
        if (alive) setError(say(e))
      }
    }
    void read()
    const timer = setInterval(() => void read(), 15_000)
    return () => {
      alive = false
      clearInterval(timer)
    }
  }, [host, readOnly, again])
  const accounts = [...new Set((list ?? []).map((c) => c.provider))]
  return (
    <>
      {requests.length > 0 && (
        <section aria-label="Calls waiting for you" className="rounded-lg border bg-card">
          <h2 className="border-b px-4 py-2.5 text-[13px] font-semibold">
            Waiting for your approval <span className="font-normal text-muted-foreground">({requests.length})</span>
          </h2>
          <ul className="divide-y">
            {requests.map((q) => (
              <Waiting key={q.id} host={host} q={q} title={list?.find((c) => c.service === q.service)?.title ?? q.service} onDone={(n) => { setNote(n); reload() }} />
            ))}
          </ul>
        </section>
      )}
      <section aria-label="Connected services" className="rounded-lg border bg-card">
        <div className="border-b px-4 py-2.5 text-xs">
          <h2 className="text-[13px] font-semibold">Connected services</h2>
          <p className="mt-0.5 text-muted-foreground">Agents on any CLI may read them and draft in them. Sending, sharing, inviting and deleting wait for you here.</p>
          {note && <p role="status" className="mt-1 whitespace-pre-wrap">{note}</p>}
          {error && <p role="alert" className="mt-1 text-destructive">{error}</p>}
        </div>
        {!list && !error && <div className="px-4 py-3"><SkeletonLines label="Reading the services" lines={2} /></div>}
        <ul className="divide-y">
          {accounts.map((p) => {
            const mine = (list ?? []).filter((c) => c.provider === p)
            const on = mine.filter((c) => c.connected)
            const broken = on.find((c) => c.broken)?.broken
            const account = on.find((c) => c.account)?.account
            return (
              <li key={p} className="flex items-start gap-3 px-4 py-2.5" data-testid={`service-account-${p}`}>
                <div className="min-w-0 flex-1 text-xs">
                  <p className="text-[13px] font-medium">{ACCOUNTS[p] ?? p}{account && <span className="font-normal text-muted-foreground"> {account}</span>}</p>
                  {broken && <p className="text-destructive">Not working: {broken}</p>}
                  {on.length === 0 && <p className="text-muted-foreground">{mine.map((c) => c.title).join(', ')}</p>}
                  {on.length > 0 && (
                    <Chips className="mt-1">
                      {mine.map((c) => <Chip key={c.service}>{c.connected ? c.title : `${c.title}: not allowed`}</Chip>)}
                    </Chips>
                  )}
                </div>
                {!readOnly && (
                  <div className="flex gap-1">
                    {(on.length < mine.length || broken) && <Button size="sm" variant="outline" aria-label={`Connect ${ACCOUNTS[p] ?? p}`} onClick={() => { setNote(''); setConnecting(p) }}>{on.length > 0 ? 'Connect again' : 'Connect'}</Button>}
                    {on.length > 0 && <Button size="sm" variant="ghost" aria-label={`Disconnect ${ACCOUNTS[p] ?? p}`} onClick={() => setLeaving(p)}>Disconnect</Button>}
                  </div>
                )}
              </li>
            )
          })}
        </ul>
      </section>
      {connecting && <ConnectDialog host={host} provider={connecting} onClose={() => { setConnecting(undefined); reload() }} />}
      <ConfirmDialog
        open={!!leaving}
        onOpenChange={(o) => !o && setLeaving(undefined)}
        title={`Disconnect ${ACCOUNTS[leaving ?? ''] ?? leaving}?`}
        description="Agents can no longer use its services, on any of your hosts. You can sign in again later."
        action="Disconnect"
        run={async () => {
          if (!leaving) return
          setNote((await disconnectConnector(host.client, leaving)).note)
          reload()
        }}
      />
    </>
  )
}

/** One call that waits: all of what it would do, as the host froze it. */
function Waiting({ host, q, title, onDone }: { host: HostRuntime; q: ConnectorRequest; title: string; onDone: (note: string) => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function decide(p: { decline?: boolean; forAgent?: boolean }) {
    setBusy(true)
    setError('')
    try {
      onDone((await decideConnectorRequest(host.client, { id: q.id, ...p })).note)
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  const what = `${title}: ${q.tool.replace(/[_-]/g, ' ')}`
  return (
    <li className="px-4 py-2.5 text-xs" data-testid={`service-request-${q.id}`}>
      <p className="text-[13px] font-medium">{what}</p>
      <p className="text-muted-foreground">{q.agentName}: {q.why}</p>
      <p className="text-muted-foreground">It waits since {q.reason}.</p>
      <pre className="mt-2 max-h-80 overflow-auto rounded border bg-background p-2 font-sans whitespace-pre-wrap [overflow-wrap:anywhere]" tabIndex={0} aria-label="What it would do">{q.preview}</pre>
      {error && <p role="alert" className="mt-1 text-destructive">{error}</p>}
      <div className="mt-2 flex flex-wrap gap-1">
        <Button size="sm" disabled={busy} aria-label={`Approve ${what}`} onClick={() => void decide({})}>Approve once</Button>
        {q.oneFile && <Button size="sm" variant="outline" disabled={busy} onClick={() => void decide({ forAgent: true })}>Approve, and let it keep editing this file</Button>}
        <Button size="sm" variant="ghost" disabled={busy} aria-label={`Decline ${what}`} onClick={() => void decide({ decline: true })}>Decline</Button>
      </div>
    </li>
  )
}

/** The sign-in: Google first asks for the client of the user's own project; then the browser opens. */
function ConnectDialog({ host, provider, onClose }: { host: HostRuntime; provider: string; onClose: () => void }) {
  const [clientId, setClientId] = useState('')
  const [secret, setSecret] = useState('')
  const [login, setLogin] = useState<{ id: string; url: string }>()
  const [back, setBack] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const name = ACCOUNTS[provider] ?? provider
  // The host finishes by itself when the browser runs on it: watch for the account to appear.
  useEffect(() => {
    if (!login) return
    let alive = true
    const before = listConnectors(host.client).then((c) => c.connectors.some((x) => x.provider === provider && x.connected && !x.broken)).catch(() => false)
    const timer = setInterval(async () => {
      if (await before) return // a second sign-in looks the same from here: the user closes the dialog
      const c = await listConnectors(host.client).catch(() => undefined)
      if (alive && c?.connectors.some((x) => x.provider === provider && x.connected && !x.broken)) onClose()
    }, 3000)
    return () => {
      alive = false
      clearInterval(timer)
    }
    // onClose is made anew at each render of the panel.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [login, host, provider])
  async function run(f: () => Promise<void>) {
    setBusy(true)
    setError('')
    try {
      await f()
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  const start = () =>
    run(async () => {
      const r = await connectConnector(host.client, { provider, clientId: clientId.trim(), clientSecret: secret.trim() })
      setSecret('')
      setLogin({ id: r.id, url: r.url })
      window.desktop?.openExternal(r.url)
    })
  const finish = () =>
    run(async () => {
      if (!login) return
      await finishConnector(host.client, login.id, back.trim())
      onClose()
    })
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={`Connect ${name}`} description={login ? 'Sign in within ten minutes in the page that opened.' : 'You sign in once. The sign-in is kept encrypted on your host, and no agent sees it.'}>
        <form className="flex flex-col gap-3 text-xs" onSubmit={(e) => { e.preventDefault(); void (login ? finish() : start()) }}>
          {!login && provider === 'google' && (
            <>
              <p className="text-muted-foreground">
                Google needs a client of a project of your own, free and without billing.{' '}
                <button type="button" className="underline underline-offset-2 outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring" onClick={() => window.desktop?.openExternal(HOWTO)}>How to make one</button>. Leave both empty to use the one you gave before.
              </p>
              <Field label="Client ID"><Input value={clientId} onChange={(e) => setClientId(e.target.value)} placeholder="….apps.googleusercontent.com" /></Field>
              <Field label="Client secret"><Input type="password" autoComplete="off" value={secret} onChange={(e) => setSecret(e.target.value)} /></Field>
            </>
          )}
          {login && (
            <>
              <p className="text-muted-foreground">
                No page opened?{' '}
                <button type="button" className="underline underline-offset-2 outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring" onClick={() => window.desktop?.openExternal(login.url)}>Open it again</button>.
              </p>
              <Field label="Ended on a page that does not load?" hint="That happens when the browser is not on the host. Paste that page's whole address.">
                <Input value={back} onChange={(e) => setBack(e.target.value)} placeholder="http://127.0.0.1:…" />
              </Field>
            </>
          )}
          {error && <p role="alert" className="text-destructive">{error}</p>}
          <div className="flex justify-end gap-2">
            <Button variant="ghost" onClick={onClose}>{login ? 'Close' : 'Cancel'}</Button>
            {login ? <Button type="submit" disabled={busy || !back.trim()}>Finish</Button> : <Button type="submit" disabled={busy || (clientId.trim() === '') !== (secret.trim() === '')}>Sign in</Button>}
          </div>
        </form>
      </DialogContent>
    </Dialog>
  )
}
