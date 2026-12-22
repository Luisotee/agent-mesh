import { useEffect, useState } from 'react'
import { connectConnector, decideConnectorRequest, disconnectConnector, finishConnector, listConnectorRequests, listConnectors, setSetting } from '@/actions'
import { AccountDialog, accessWords, projectLabel } from '@/components/service-account'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/choice'
import { ConfirmDialog } from '@/components/ui/confirm'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { SkeletonLines } from '@/components/ui/skeleton'
import type { Connector, ConnectorRequest, ListConnectorsResponse } from '@/gen/agentmesh/v1/connectors_pb'
import type { HostRuntime } from '@/model'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
const HOWTO = 'https://github.com/Luisotee/agent-mesh/blob/main/docs/configuration.md#connected-services'
const ACCOUNTS: Record<string, string> = { google: 'Google', todoist: 'Todoist' }

/**
 * The user's connected services (the same as `mesh connector`): the accounts agents of every CLI may use, and the calls
 * that wait for the user, each shown whole. There may be several accounts of a service, each with the projects that use it. The sign-in stays on the knowledge home and never reaches this app.
 */
export function ServicesPanel({ host, readOnly }: { host: HostRuntime; readOnly: boolean }) {
  const [all, setAll] = useState<ListConnectorsResponse>()
  const list = all?.connectors
  const [requests, setRequests] = useState<ConnectorRequest[]>([])
  const [error, setError] = useState('')
  const [note, setNote] = useState('')
  const [again, setAgain] = useState(0)
  const [connecting, setConnecting] = useState<{ provider: string; name?: string; another?: boolean; signedOut?: boolean }>()
  const [open, setOpen] = useState<string>()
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
        setAll(c)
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
  const providers = [...new Set((list ?? []).map((c) => c.provider))]
  const accounts = all?.accounts ?? []
  const access = all?.access ?? []
  const shown = accounts.find((a) => a.id === open)
  return (
    <>
      {requests.length > 0 && (
        <section aria-label="Calls waiting for you" className="rounded-lg border bg-card">
          <h2 className="border-b px-4 py-2.5 text-[13px] font-semibold">
            Waiting for your approval <span className="font-normal text-muted-foreground">({requests.length})</span>
          </h2>
          <ul className="divide-y">
            {requests.map((q) => (
              <Waiting key={q.id} host={host} q={q} title={(list?.find((c) => c.service === q.service)?.title ?? q.service) + (q.account && ` as ${q.account}`)} onDone={(n) => { setNote(n); reload() }} />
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
          {providers.map((p) => {
            const mine = (list ?? []).filter((c) => c.provider === p)
            const signed = accounts.filter((a) => a.provider === p)
            if (signed.length > 0) {
              return (
                <li key={p} className="px-4 py-2.5 text-xs" data-testid={`service-account-${p}`}>
                  <div className="flex items-center justify-between gap-2">
                    <h3 className="text-[13px] font-medium">{ACCOUNTS[p] ?? p}</h3>
                    {!readOnly && <Button size="sm" variant="ghost" aria-label={`Add another ${ACCOUNTS[p] ?? p} account`} onClick={() => { setNote(''); setConnecting({ provider: p, another: true }) }}>Add another account</Button>}
                  </div>
                  <ul>
                    {signed.map((a) => {
                      const rules = access.filter((x) => x.accountId === a.id)
                      const off = mine.filter((c) => !a.services.includes(c.service))
                      return (
                        <li key={a.id} className="flex items-start gap-3 py-1.5" data-testid={`service-signed-${a.id}`}>
                          <div className="min-w-0 flex-1">
                            <p><span className="font-medium">{a.name}</span>{a.address && <span className="text-muted-foreground"> {a.address}</span>}</p>
                            {a.broken && <p className="text-destructive">Not working: {a.broken}</p>}
                            {off.length > 0 && <p className="text-muted-foreground">Not allowed at the sign-in: {off.map((c) => c.title).join(', ')}</p>}
                            {rules.map((x) => <p key={x.projectId} className="text-muted-foreground" title={x.path || undefined}>{projectLabel(x)}: {accessWords(x, list ?? [])}</p>)}
                            {rules.length === 0 && !readOnly && <p>No project may use it yet.</p>}
                          </div>
                          {!readOnly && <Button size="sm" variant="outline" aria-label={`Manage ${a.name}`} onClick={() => { setNote(''); setOpen(a.id) }}>Manage</Button>}
                        </li>
                      )
                    })}
                  </ul>
                </li>
              )
            }
            const on = mine.filter((c) => c.connected)
            const broken = on.find((c) => c.broken)?.broken
            const account = on.find((c) => c.account)?.account
            return (
              <li key={p} className="flex items-start gap-3 px-4 py-2.5" data-testid={`service-account-${p}`}>
                <div className="min-w-0 flex-1 text-xs">
                  <p className="text-[13px] font-medium">{ACCOUNTS[p] ?? p}{account && <span className="font-normal text-muted-foreground"> {account}</span>}</p>
                  {broken && <p className="text-destructive">Not working: {broken}</p>}
                  <p className="text-muted-foreground">{mine.map((c) => (on.length === 0 || c.connected ? c.title : `${c.title} (not allowed)`)).join(', ')}</p>
                </div>
                {!readOnly && (
                  <div className="flex gap-1">
                    {(on.length < mine.length || broken) && <Button size="sm" variant="outline" aria-label={`Connect ${ACCOUNTS[p] ?? p}`} onClick={() => { setNote(''); setConnecting({ provider: p }) }}>{on.length > 0 ? 'Connect again' : 'Connect'}</Button>}
                    {on.length > 0 && <Button size="sm" variant="ghost" aria-label={`Disconnect ${ACCOUNTS[p] ?? p}`} onClick={() => setLeaving(p)}>Disconnect</Button>}
                  </div>
                )}
              </li>
            )
          })}
        </ul>
        {accounts.length > 0 && !readOnly && all && (
          <label className="flex items-start gap-2 border-t px-4 py-2.5 text-xs">
            <Checkbox className="mt-0.5" checked={all.replaceClaude} onCheckedChange={(on) => { setError(''); void setSetting(host.client, 'connectors.replace_claude', on).then(reload, (e: unknown) => setError(say(e))) }} />
            <span>Use these instead of Claude's own connectors<span className="block text-muted-foreground">Claude's own use the account you gave claude.ai, in every project, and don't wait for your yes. Running agents change when they next start.</span></span>
          </label>
        )}
      </section>
      {connecting && (
        <ConnectDialog
          host={host}
          {...connecting}
          onClose={(id, n) => {
            setConnecting(undefined)
            if (n) setNote(n)
            if (id && connecting.another) setOpen(id)
            reload()
          }}
        />
      )}
      {shown && !connecting && (
        <AccountDialog
          key={shown.id}
          host={host}
          account={shown}
          access={access.filter((x) => x.accountId === shown.id)}
          services={list ?? []}
          onChange={(n) => { if (n) setNote(n); reload() }}
          onConnect={() => setConnecting({ provider: shown.provider, name: shown.name, signedOut: !shown.connected })}
          onClose={() => setOpen(undefined)}
        />
      )}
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
function ConnectDialog({ host, provider, name: again, another, signedOut, onClose }: {
  host: HostRuntime
  provider: string
  /** The account to sign in again. */
  name?: string
  /** One more account beside those there are. */
  another?: boolean
  /** That account is signed out, which dropped its Google client too. */
  signedOut?: boolean
  onClose: (account?: string, note?: string) => void
}) {
  const [called, setCalled] = useState('')
  const [clientId, setClientId] = useState('')
  const [secret, setSecret] = useState('')
  const [login, setLogin] = useState<{ id: string; url: string; waits: boolean }>()
  const [back, setBack] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const name = ACCOUNTS[provider] ?? provider
  // The host finishes by itself when the browser runs on it: watch for the account to appear.
  useEffect(() => {
    if (!login) return
    let alive = true
    if (login.waits) {
      const timer = setInterval(async () => {
        try {
          const r = await finishConnector(host.client, login.id, '')
          if (alive && !r.pending) onClose(r.account?.id, r.note)
        } catch (e) {
          if (alive) setError(say(e))
        }
      }, 2000)
      return () => {
        alive = false
        clearInterval(timer)
      }
    }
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
      const r = await connectConnector(host.client, { provider, clientId: clientId.trim(), clientSecret: secret.trim(), name: again ?? called.trim() })
      setSecret('')
      setLogin({ id: r.id, url: r.url, waits: r.waits })
      window.desktop?.openExternal(r.url)
    })
  const finish = () =>
    run(async () => {
      if (!login) return
      const r = await finishConnector(host.client, login.id, back.trim())
      onClose(r.account?.id, r.note)
    })
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={again ? `Sign ${again} in again` : another ? `Connect another ${name} account` : `Connect ${name}`} description={login ? 'Sign in within ten minutes in the page that opened.' : 'You sign in once. The sign-in is kept encrypted on your host, and no agent sees it.'}>
        <form className="flex flex-col gap-3 text-xs" onSubmit={(e) => { e.preventDefault(); void (login ? finish() : start()) }}>
          {!login && another && (
            <Field label="Name" hint="A short word that agents and you call it by.">
              <Input autoFocus value={called} onChange={(e) => setCalled(e.target.value)} placeholder="work" />
            </Field>
          )}
          {!login && provider === 'google' && (
            <>
              <p className="text-muted-foreground">
                Google needs a client of a project of your own, free and without billing.{' '}
                <button type="button" className="underline underline-offset-2 outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring" onClick={() => window.desktop?.openExternal(HOWTO)}>How to make one</button>.{' '}
                {another ? 'It works only for the account that made it, so this account needs its own.' : signedOut ? 'Signing out dropped the one you gave before.' : 'Leave both empty to use the one you gave before.'}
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
            <Button variant="ghost" onClick={() => onClose()}>{login ? 'Close' : 'Cancel'}</Button>
            {login ? <Button type="submit" disabled={busy || !back.trim()}>Finish</Button> : <Button type="submit" disabled={busy || (clientId.trim() === '') !== (secret.trim() === '') || (another && !called.trim()) || ((another || signedOut) && provider === 'google' && !clientId.trim())}>Sign in</Button>}
          </div>
        </form>
      </DialogContent>
    </Dialog>
  )
}
