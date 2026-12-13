import { ArrowDown, ArrowUp, KeyRound, LogIn, Pencil, Plus, Trash2 } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import { addAccount, loginAccount, removeAccount, setAccountKey, switchAgent, updateAccount } from '@/actions'
import { authLabel, methodLabel, planOf } from '@/accounts'
import { Button } from '@/components/ui/button'
import { Chip, Chips } from '@/components/ui/chip'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { SkeletonLines } from '@/components/ui/skeleton'
import { Tip } from '@/components/ui/tooltip'
import { useApp, useHostState } from '@/context'
import { cliName } from '@/cli'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import { AccountAuth, AgentState, type Account } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { TerminalView } from './terminal-view'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))

/** A login account is signed in by hand in its own home; the CLIs that take one use `home`, the rest a key. */
const homeKinds = ['claude', 'agy', 'copilot', 'codex']

/**
 * The host's accounts (the same as `mesh accounts`): one card per installed CLI, the user's own login first and the
 * added accounts in pick order. An account is added, renamed, moved, marked paid or free, logged in by hand or keyed,
 * and removed here; the daemon refuses what it can't bind, and its refusal is shown as it came.
 */
export function AccountsPanel({ host }: { host: HostRuntime }) {
  const accounts = useHostState(host, (s) => s.accounts)
  const agents = useHostState(host, (s) => s.agents)
  const readOnly = useHostState(host, (s) => s.daemon?.actor?.class === ActorClass.READ_ONLY_DEVICE)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [adding, setAdding] = useState('')
  const [keying, setKeying] = useState<Account>()
  const [removing, setRemoving] = useState<Account>()
  const [loggingIn, setLoggingIn] = useState<Account>()
  const reload = async () => {
    await host.reloadAccounts()
  }
  useEffect(() => {
    let alive = true
    void reload().finally(() => {
      if (alive) setLoading(false)
    })
    return () => {
      alive = false
    }
    // The screen reads once when it opens; every write reads again, since accounts emit no event.
  }, [host])
  const groups = useMemo(() => {
    const out: { kind: string; rows: Account[] }[] = []
    for (const a of accounts) {
      const g = out.find((x) => x.kind === a.cli)
      if (g) g.rows.push(a)
      else out.push({ kind: a.cli, rows: [a] })
    }
    return out
  }, [accounts])
  async function write(what: () => Promise<unknown>) {
    setBusy(true)
    setError('')
    try {
      await what()
      await reload()
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  // Where an account sits among its CLI's added ones: the pick order is 1-based without the implicit default.
  const place = (a: Account) => groups.find((g) => g.kind === a.cli)?.rows.filter((x) => x.id !== '').findIndex((x) => x.id === a.id) ?? -1
  const move = (a: Account, delta: number) => {
    const rest = groups.find((g) => g.kind === a.cli)?.rows.filter((x) => x.id !== '') ?? []
    const at = place(a)
    const to = at + delta
    if (at < 0 || to < 0 || to >= rest.length) return
    void write(() => updateAccount(host.client, { cli: a.cli, id: a.id, position: to + 1 }))
  }
  return (
    <section aria-label="Accounts" className="flex flex-col gap-4">
      <section className="rounded-lg border bg-card">
        <h2 className="border-b px-4 py-2.5 text-[13px] font-semibold">Accounts</h2>
        <p className="px-4 pt-2.5 text-xs text-muted-foreground">
          The subscriptions agents may run on, beside the user's own login (the <span className="font-medium">default</span> account). A new agent fills the default account first, then these in order. Logging one in happens by hand, in a terminal on the host; a key is kept on the host and never shown again.
        </p>
        {error && <p role="alert" className="px-4 pt-2 text-xs text-destructive">{error}</p>}
      </section>
      {loading && accounts.length === 0 && !error && <section className="rounded-lg border bg-card px-4 py-3"><SkeletonLines label="Reading the accounts" lines={3} /></section>}
      {!loading && groups.length === 0 && !error && (
        <p className="text-xs text-muted-foreground">The host has no CLI that accounts can be added to yet.</p>
      )}
      {groups.map((g) => (
        <section key={g.kind} aria-label={`${cliName(g.kind)} accounts`} className="rounded-lg border bg-card" data-testid={`accounts-${g.kind}`}>
          <header className="flex items-center gap-2 border-b px-4 py-2.5">
            <h3 className="text-[13px] font-semibold">{cliName(g.kind)}</h3>
            <span className="text-xs text-muted-foreground">{g.rows.length === 1 ? 'one account' : `${g.rows.length} accounts`}</span>
            <span className="flex-1" />
            {!readOnly && (
              <Button size="sm" variant="outline" disabled={busy} onClick={() => setAdding(g.kind)}>
                <Plus /> Add account
              </Button>
            )}
          </header>
          <ul className="divide-y">
            {g.rows.map((a) => (
              <AccountRow
                key={a.id || 'default'}
                account={a}
                place={place(a)}
                count={g.rows.filter((x) => x.id !== '').length}
                busy={busy}
                readOnly={readOnly}
                onRename={(name) => void write(() => updateAccount(host.client, { cli: a.cli, id: a.id, name }))}
                onPlan={(paid) => void write(() => updateAccount(host.client, { cli: a.cli, id: a.id, plan: planOf({ ...a, paid }) }))}
                onMove={(delta) => move(a, delta)}
                onKey={() => setKeying(a)}
                onLogin={() => setLoggingIn(a)}
                onRemove={() => setRemoving(a)}
              />
            ))}
          </ul>
        </section>
      ))}
      <AddAccountDialog
        host={host}
        kind={adding}
        accounts={accounts}
        onOpenChange={(o) => !o && setAdding('')}
        onAdded={(a) => {
          setAdding('')
          void reload()
          if (a.method === 'key') setKeying(a)
        }}
      />
      <KeyDialog host={host} account={keying} onOpenChange={(o) => !o && setKeying(undefined)} onSaved={() => void reload()} />
      <RemoveAccountDialog host={host} account={removing} agents={agents} onOpenChange={(o) => !o && setRemoving(undefined)} onRemoved={() => void reload()} />
      <LoginDialog host={host} account={loggingIn} onOpenChange={(o) => !o && setLoggingIn(undefined)} />
    </section>
  )
}

/** One row: the name (inline-editable for an added account), its chips, and what can be done with it. */
function AccountRow({ account: a, place, count, busy, readOnly, onRename, onPlan, onMove, onKey, onLogin, onRemove }: {
  account: Account
  /** Its 0-based place among the CLI's added accounts (-1 for the default). */
  place: number
  count: number
  busy: boolean
  readOnly: boolean
  onRename: (name: string) => void
  onPlan: (paid: boolean) => void
  onMove: (delta: number) => void
  onKey: () => void
  onLogin: () => void
  onRemove: () => void
}) {
  const dflt = a.id === ''
  const [editing, setEditing] = useState(false)
  const [name, setName] = useState(a.name)
  useEffect(() => setName(a.name), [a.name])
  const save = () => {
    const v = name.trim()
    if (v && v !== a.name) onRename(v)
    setEditing(false)
  }
  return (
    <li className="flex items-start gap-3 px-4 py-2.5" data-testid={`account-${a.cli}-${a.id || 'default'}`}>
      <div className="min-w-0 flex-1 text-xs">
        {editing ? (
          <form
            className="flex items-center gap-2"
            onSubmit={(e) => {
              e.preventDefault()
              save()
            }}
          >
            <Input autoFocus aria-label="Account name" className="h-7 max-w-56" value={name} onChange={(e) => setName(e.target.value)} />
            <Button size="sm" type="submit" disabled={busy || !name.trim()}>Save</Button>
            <Button size="sm" type="button" variant="ghost" onClick={() => { setName(a.name); setEditing(false) }}>Cancel</Button>
          </form>
        ) : (
          <p className="truncate text-[13px] font-medium" title={dflt ? 'The account the CLI itself is signed in as' : a.name}>{dflt ? 'Your own login' : a.name}</p>
        )}
        <Chips className="mt-1">
          {dflt && <Chip>default</Chip>}
          <Chip>{methodLabel(a.method)}{a.provider ? ` · ${a.provider}` : ''}</Chip>
          {!dflt && <Chip>{a.paid ? 'paid' : 'free'}</Chip>}
          {authLabel(a) && <Chip className={a.auth === AccountAuth.OUT ? 'text-state-needs' : undefined}>{authLabel(a)}</Chip>}
          {a.inUse > 0 && <Chip>{a.inUse} {a.inUse === 1 ? 'agent' : 'agents'} using it</Chip>}
        </Chips>
      </div>
      {!dflt && !readOnly && (
        <span className="flex shrink-0 items-center gap-0.5">
          <Tip label="Move up in the pick order">
            <Button size="icon" variant="ghost" className="size-7" aria-label={`Move ${a.name} up`} disabled={busy || place <= 0} onClick={() => onMove(-1)}><ArrowUp /></Button>
          </Tip>
          <Tip label="Move down in the pick order">
            <Button size="icon" variant="ghost" className="size-7" aria-label={`Move ${a.name} down`} disabled={busy || place < 0 || place >= count - 1} onClick={() => onMove(1)}><ArrowDown /></Button>
          </Tip>
          <Tip label="Rename">
            <Button size="icon" variant="ghost" className="size-7" aria-label={`Rename ${a.name}`} disabled={busy} onClick={() => setEditing(true)}><Pencil /></Button>
          </Tip>
          <Tip label={a.paid ? 'Mark it free' : 'Mark it paid'}>
            <Button size="sm" variant="ghost" disabled={busy} onClick={() => onPlan(!a.paid)}>{a.paid ? 'Free' : 'Paid'}</Button>
          </Tip>
          {a.method === 'home' ? (
            <Tip label={a.auth === AccountAuth.IN ? 'Sign in again' : 'Log in'}>
              <Button size="icon" variant="ghost" className="size-7" aria-label={`Log in ${a.name}`} disabled={busy} onClick={onLogin}><LogIn /></Button>
            </Tip>
          ) : (
            <Tip label={a.auth === AccountAuth.IN ? 'Replace the key' : 'Set the key'}>
              <Button size="icon" variant="ghost" className="size-7" aria-label={`Set the key of ${a.name}`} disabled={busy} onClick={onKey}><KeyRound /></Button>
            </Tip>
          )}
          <Tip label="Remove the account">
            <Button size="icon" variant="ghost" className="size-7" aria-label={`Remove ${a.name}`} disabled={busy} onClick={onRemove}><Trash2 /></Button>
          </Tip>
        </span>
      )}
      {!dflt && readOnly && <span className="shrink-0 text-xs text-muted-foreground">read only</span>}
    </li>
  )
}

/** The add dialog: the name, how the CLI binds an account (one way), and for agy the warning the setting's own words carry. */
function AddAccountDialog({ host, kind, accounts, onOpenChange, onAdded }: {
  host: HostRuntime
  kind: string
  accounts: Account[]
  onOpenChange: (open: boolean) => void
  onAdded: (a: Account) => void
}) {
  const [name, setName] = useState('')
  const [paid, setPaid] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const home = homeKinds.includes(kind)
  useEffect(() => {
    if (!kind) return
    const used = accounts.filter((a) => a.cli === kind && a.id !== '').length
    setName(`Account ${used + 2}`)
    setPaid(false)
    setError('')
  }, [kind, accounts])
  async function add() {
    if (busy || !name.trim()) return
    setBusy(true)
    setError('')
    try {
      const r = await addAccount(host.client, { cli: kind, name: name.trim(), paid, method: home ? 'home' : 'key', provider: kind === 'opencode' ? 'opencode-go' : '' })
      if (r.account) onAdded(r.account)
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Dialog open={!!kind} onOpenChange={onOpenChange}>
      <DialogContent title={`Add a ${cliName(kind)} account`} description={home ? 'It is signed in by hand, in a terminal on the host, after it is added.' : 'It is bound by an API key kept on the host, which you set next.'}>
        <form
          className="flex flex-col gap-3"
          onSubmit={(e) => {
            e.preventDefault()
            void add()
          }}
        >
          <label className="flex flex-col gap-1 text-xs">
            <span className="text-muted-foreground">Name</span>
            <Input autoFocus aria-label="Account name" value={name} onChange={(e) => setName(e.target.value)} />
          </label>
          <label className="flex items-center gap-2 text-xs">
            <input type="checkbox" checked={paid} onChange={(e) => setPaid(e.target.checked)} /> Mark it paid
          </label>
          <p className="text-xs text-muted-foreground">
            {home ? 'Bound by a login in its own home on the host.' : 'Bound by an API key' + (kind === 'opencode' ? ' (OpenCode Go)' : '') + ' kept on the host.'}
          </p>
          {kind === 'agy' && home && (
            <p className="rounded-md border px-3 py-2 text-xs text-muted-foreground">
              An agy account is signed in by hand, and agent-mesh never switches agy accounts automatically: Google treats automatic account switching as abuse and suspends accounts for it{' '}
              <button type="button" className="underline outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring" onClick={() => window.desktop?.openExternal('https://discuss.ai.google.dev/t/185460')}>discuss.ai.google.dev/t/185460</button>. A second account for another project's quota is fine.
            </p>
          )}
          {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
          <div className="flex justify-end gap-2">
            <Button type="button" variant="ghost" onClick={() => onOpenChange(false)}>Cancel</Button>
            <Button type="submit" disabled={busy || !name.trim()}>Add</Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  )
}

/** The key dialog: a password field, stored on the host and checked before it is saved; the key is never read back. */
function KeyDialog({ host, account, onOpenChange, onSaved }: {
  host: HostRuntime
  account?: Account
  onOpenChange: (open: boolean) => void
  onSaved: () => void
}) {
  const [key, setKey] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    setKey('')
    setError('')
  }, [account])
  async function save() {
    if (busy || !account || !key.trim()) return
    setBusy(true)
    setError('')
    try {
      await setAccountKey(host.client, account.cli, account.id, key.trim())
      onSaved()
      onOpenChange(false)
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Dialog open={!!account} onOpenChange={onOpenChange}>
      <DialogContent title={`Set the key of ${account?.name ?? 'the account'}`} description="Kept on the host and never shown again; the host checks it before saving.">
        <form
          className="flex flex-col gap-3"
          onSubmit={(e) => {
            e.preventDefault()
            void save()
          }}
        >
          <label className="flex flex-col gap-1 text-xs">
            <span className="text-muted-foreground">API key</span>
            <Input autoFocus aria-label="API key" type="password" autoComplete="off" value={key} onChange={(e) => setKey(e.target.value)} />
          </label>
          {account?.cli === 'opencode' && (
            <p className="text-xs text-muted-foreground">
              Make one at{' '}
              <button type="button" className="underline outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring" onClick={() => window.desktop?.openExternal('https://opencode.ai/auth')}>opencode.ai/auth</button>.
            </p>
          )}
          {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
          <div className="flex justify-end gap-2">
            <Button type="button" variant="ghost" onClick={() => onOpenChange(false)}>Cancel</Button>
            <Button type="submit" disabled={busy || !key.trim()}>Save key</Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  )
}

/** The remove dialog: an account still used by agents lists them and offers to move them to the default account first. */
function RemoveAccountDialog({ host, account, agents, onOpenChange, onRemoved }: {
  host: HostRuntime
  account?: Account
  agents: Record<string, import('@/gen/agentmesh/v1/types_pb').Agent>
  onOpenChange: (open: boolean) => void
  onRemoved: () => void
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => setError(''), [account])
  const bound = useMemo(
    () => (account ? Object.values(agents).filter((a) => a.state !== AgentState.RETIRED && a.kind === account.cli && a.account === account.id) : []),
    [account, agents],
  )
  async function remove(move: boolean) {
    if (busy || !account) return
    setBusy(true)
    setError('')
    try {
      if (move) for (const a of bound) await switchAgent(host.client, a.id, { account: 'default' })
      await removeAccount(host.client, account.cli, account.id)
      onRemoved()
      onOpenChange(false)
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Dialog open={!!account} onOpenChange={onOpenChange}>
      <DialogContent
        title={`Remove ${account?.name ?? 'the account'}?`}
        description={bound.length === 0
          ? 'Its login (or key) and its private folder on the host go with it. Nothing is running on it.'
          : `${bound.length === 1 ? 'An agent is' : `${bound.length} agents are`} bound to it: ${bound.map((a) => a.name).join(', ')}. They are kept and their conversations reopen on the default account when moved.`}
      >
        {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={() => onOpenChange(false)}>Cancel</Button>
          {bound.length > 0 ? (
            <Button disabled={busy} onClick={() => void remove(true)}>Move them to the default account and remove</Button>
          ) : (
            <Button variant="destructive" disabled={busy} onClick={() => void remove(false)}>Remove</Button>
          )}
        </div>
      </DialogContent>
    </Dialog>
  )
}

/** The login dialog: the daemon's login terminal, and the first https URL its screen showed as a link. */
function LoginDialog({ host, account, onOpenChange }: { host: HostRuntime; account?: Account; onOpenChange: (open: boolean) => void }) {
  const app = useApp()
  const [opening, setOpening] = useState(false)
  const [error, setError] = useState('')
  const [login, setLogin] = useState<{ id: string; url: string }>()
  useEffect(() => {
    setLogin(undefined)
    setError('')
    if (!account) return
    let alive = true
    setOpening(true)
    loginAccount(host.client, account.cli, account.id)
      .then((r) => {
        if (alive) setLogin({ id: r.terminalId, url: r.url })
      })
      .catch((e: unknown) => {
        if (alive) setError(say(e))
      })
      .finally(() => {
        if (alive) setOpening(false)
      })
    return () => {
      alive = false
    }
  }, [host, account])
  return (
    <Dialog open={!!account} onOpenChange={onOpenChange}>
      <DialogContent className="w-[min(48rem,calc(100vw-2rem))]" title={`Log in ${account?.name ?? 'the account'}`} description="The CLI's own sign-in, in a terminal on the host: the URL (or code) it shows is the one to follow.">
        {opening && <SkeletonLines label="Starting the login terminal" lines={3} />}
        {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
        {login && (
          <>
            {login.url && (
              <p className="text-xs">
                The sign-in page:{' '}
                <button type="button" className="break-all underline underline-offset-2 outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring" onClick={() => app.api.openExternal(login.url)}>{login.url}</button>
              </p>
            )}
            <div className="h-72 min-h-0">
              <TerminalView host={host} loginId={login.id} active />
            </div>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}
