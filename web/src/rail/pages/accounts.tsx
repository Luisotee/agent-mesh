import { ArrowDown, ArrowUp, Check, CircleUser, ExternalLink, KeyRound, LogIn, Plus, Terminal } from 'lucide-react'
import { lazy, Suspense, useState } from 'react'
import { addAccount, getUsage, loginAccount, removeAccount, setAccountKey, switchAgent, updateAccount } from '@/actions'
import { nextAccountName, planOf } from '@/accounts'
import { cliName } from '@/cli'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Skeleton } from '@/components/ui/skeleton'
import { VendorIcon } from '@/components/vendor-icon'
import { useApp, useHostState } from '@/context'
import { AccountAuth, AgentState, type Account } from '@/gen/agentmesh/v1/types_pb'
import { modelVendor } from '@/vendor'
import { quotaWorst, quotaSections } from '@/usage'
import { ask } from '../ask'
import { IconButton } from '../parts/bits'
import { openForm } from './form'
import { Blank, Btn, Column, Exactly, CopyButton, Group, More, Page, Problem, Row, RowsSkeleton, Section, Tag, tell, usePageHost, useAct, useRead, useReadOnly, useUnreached } from './kit'
import { t, tn } from '@/lang'
import { openSetup } from '@/setup'

const TerminalView = lazy(() => import('@/components/terminal-view').then((t) => ({ default: t.TerminalView })))

/** What logs a CLI in by hand, for the account it is signed in to itself. */
const LOGIN: Record<string, string> = { claude: 'claude auth login', agy: 'agy login', opencode: 'opencode auth login', copilot: 'copilot login', codex: 'codex login', cursor: 'cursor-agent login', grok: 'grok login' } // lang:ok: commands
const nameOf = (a: Account) => (a.id ? a.name : t('Your own login'))

interface Login { title: string; url: string; terminal: string }

export function AccountsPage() {
  const app = useApp()
  const host = usePageHost()
  const unreached = useUnreached(host)
  const readOnly = useReadOnly(host)
  const accounts = useHostState(host, (s) => s.accounts)
  const read = useRead(host, 'accounts', () => host.reloadAccounts())
  const usage = useRead(host, 'usage', () => getUsage(host.client))
  const [login, setLogin] = useState<Login>()
  const [how, setHow] = useState('')
  const { busy, act } = useAct()
  const written = (call: () => Promise<unknown>) => call().then(() => host.reloadAccounts())
  const kinds = [...new Set(accounts.map((a) => a.cli))]

  const signIn = (a: Account) => act(async () => {
    const r = await loginAccount(host.client, a.cli, a.id)
    setLogin({ title: `${cliName(a.cli)}: ${nameOf(a)}`, url: r.url, terminal: r.terminalId })
  })
  // The user's own login: the host runs it where it can, else the command to run by hand is shown.
  const runsSignIn = (cli: string) => {
    const daemon = host.store.getState().daemon
    return !!daemon?.capabilities.includes('setup_terminal') && !!daemon.cliInfo.find((c) => c.kind === cli)?.loginCommand
  }
  const ownSignIn = (cli: string) => {
    if (runsSignIn(cli)) openSetup(app.api, host, cli, 'login')
    else setHow(cli)
  }
  const setKey = (a: Account) => openForm({
    title: t('Key of “{name}”', { name: a.name }), about: t('Kept on the computer and never shown again.'), verb: t('Save'),
    fields: [{ key: 'key', label: t('API key'), kind: 'secret' }, ...(a.cli === 'opencode' ? [{ kind: 'note' as const, text: t('Make one at'), link: { label: 'opencode.ai/auth', url: 'https://opencode.ai/auth' } }] : [])], // lang:ok: a web address
    run: (v) => (v.text('key') ? written(() => setAccountKey(host.client, a.cli, a.id, v.text('key'))) : Promise.reject(new Error(t('Enter the key.')))),
  })
  const add = (cli: string) => openForm({
    title: t('Add a {cli} account', { cli: cliName(cli) }), verb: t('Add'),
    fields: [
      { key: 'name', label: t('Name'), kind: 'line', value: nextAccountName(accounts, cli) },
      { key: 'paid', label: t('Paid plan'), kind: 'switch' },
      ...(cli === 'agy' ? [{ kind: 'note' as const, text: t('agent-mesh never switches Antigravity accounts by itself: Google suspends accounts that do.'), link: { label: t('Google’s forum'), url: 'https://discuss.ai.google.dev/t/185460' } }] : []),
    ],
    run: async (v) => {
      if (!v.text('name')) throw new Error(t('Enter a name.'))
      const r = await addAccount(host.client, { cli, name: v.text('name'), paid: v.on('paid'), method: cli === 'opencode' ? 'key' : 'home', provider: cli === 'opencode' ? 'opencode-go' : '' })
      await host.reloadAccounts()
      // The next step is the same for everyone: its key, or its login.
      if (r.account) setTimeout(() => (r.account!.method === 'key' ? setKey(r.account!) : signIn(r.account!)))
    },
  })
  const rename = (a: Account) => ask({ title: t('Rename “{name}”', { name: a.name }), action: t('Rename'), line: { label: t('Name'), value: a.name }, run: (name) => written(() => updateAccount(host.client, { cli: a.cli, id: a.id, name })) })
  const remove = (a: Account) => {
    const bound = Object.values(host.store.getState().agents).filter((x) => x.state !== AgentState.RETIRED && x.kind === a.cli && x.account === a.id)
    ask({
      title: t('Remove “{name}”?', { name: a.name }), action: bound.length > 0 ? t('Move and remove') : t('Remove'), danger: true,
      text: bound.length > 0
        ? tn('Its login or key is deleted from the computer. {names} goes on with your own login.', 'Its login or key is deleted from the computer. {names} go on with your own login.', bound.length, { names: bound.map((x) => x.name).join(', ') })
        : t('Its login or key is deleted from the computer.'),
      run: async () => {
        for (const x of bound) await switchAgent(host.client, x.id, { account: 'default' })
        await written(() => removeAccount(host.client, a.cli, a.id))
      },
    })
  }

  if (login)
    return (
      <Page id="accounts" name={login.title} within={{ name: login.title, up: () => setLogin(undefined) }} actions={<>
        {/^https:\/\//.test(login.url) && <Btn icon={ExternalLink} onClick={() => app.api.openExternal(login.url)}>{t('Open link')}</Btn>}
        <Btn main icon={Check} onClick={() => { setLogin(undefined); void tell(app, () => host.reloadAccounts()) }}>{t('Done')}</Btn>
      </>}>
        <div className="flex min-h-0 flex-1 flex-col bg-term p-2"><Suspense fallback={<Skeleton className="m-2 h-40 rounded-xl" />}><TerminalView host={host} loginId={login.terminal} active /></Suspense></div>
      </Page>
    )
  const quota = usage.value ? quotaSections(usage.value).sections : []
  return (
    <Page id="accounts" hosts>
      {unreached ?? (accounts.length === 0 && !read.loading && !read.error ? <Blank icon={CircleUser}>{t('No CLI here takes accounts')}</Blank> : (
        <Column>
          {read.error && <Problem why={read.error} onRetry={read.again} />}
          {accounts.length === 0 && read.loading && <RowsSkeleton rows={4} label={t("Reading the accounts")} />}
          {kinds.map((cli) => {
            const mine = accounts.filter((a) => a.cli === cli)
            const added = mine.filter((a) => a.id)
            return (
              <Section key={cli} name={cliName(cli)} action={!readOnly && <Btn icon={Plus} aria-label={t('Add a {cli} account', { cli: cliName(cli) })} disabled={busy} onClick={() => add(cli)}>{t('Add')}</Btn>}>
                <Group>
                  {mine.map((a) => {
                    const place = added.indexOf(a)
                    const full = quota.find((q) => q.vendor === modelVendor(cli) && q.account === a.id)
                    return <AccountRow key={a.id} account={a} used={full && Math.round(quotaWorst(full.lines).used)} place={place} count={added.length} busy={busy} readOnly={readOnly} runs={runsSignIn(cli)}
                      // Positions count from 1 among the added ones.
                      onMove={(to) => act(() => written(() => updateAccount(host.client, { cli, id: a.id, position: to + 1 })))}
                      onSign={() => (a.id === '' ? ownSignIn(cli) : a.method === 'key' ? setKey(a) : signIn(a))}
                      onRename={() => rename(a)}
                      onPlan={() => act(() => written(() => updateAccount(host.client, { cli, id: a.id, plan: planOf({ ...a, paid: !a.paid }) })))}
                      onRemove={() => remove(a)}
                    />
                  })}
                </Group>
              </Section>
            )
          })}
        </Column>
      ))}
      <Dialog open={!!how} onOpenChange={(o) => !o && setHow('')}>
        <DialogContent title={t('Sign in to {name}', { name: cliName(how) })} description={t('Run this in a terminal on {name}:', { name: host.info.name })}>
          {/* lang:ok: a command */}
          <div className="flex items-center gap-2"><Exactly>{LOGIN[how] ?? `${how} login`}</Exactly><CopyButton text={LOGIN[how] ?? `${how} login`} of={t('command')} /></div>
        </DialogContent>
      </Dialog>
    </Page>
  )
}

function AccountRow({ account: a, used, place, count, busy, readOnly, runs, onMove, onSign, onRename, onPlan, onRemove }: { account: Account; used?: number; place: number; count: number; busy: boolean; readOnly: boolean; /** The host runs this CLI's own sign-in itself. */ runs: boolean; onMove: (to: number) => void; onSign: () => void; onRename: () => void; onPlan: () => void; onRemove: () => void }) {
  const own = a.id === ''
  const name = nameOf(a)
  const [verb, icon] = own && !runs ? [t('How to sign in'), Terminal] as const : a.method === 'key' ? [t('Set key'), KeyRound] as const : [t('Sign in'), LogIn] as const
  return (
    <Row
      mark={<VendorIcon decorative kind={a.cli} vendor={modelVendor(a.cli)} className="size-[18px]" />}
      name={name}
      chips={<>
        {a.auth === AccountAuth.IN ? <Tag tone="done">{t('signed in')}</Tag> : a.auth === AccountAuth.OUT ? <Tag tone="need">{t('not signed in')}</Tag> : null}
        {!own && <Tag>{a.paid ? t('paid') : t('free')}</Tag>}
        {a.inUse > 0 && <Tag>{tn('{n} agent', '{n} agents', a.inUse)}</Tag>}
      </>}
      lines={[used !== undefined && t('{used}% used', { used })]}
      actions={!readOnly && <>
        {!own && count > 1 && <><IconButton icon={ArrowUp} label={t('Move {name} up', { name })} disabled={busy || place === 0} onClick={() => onMove(place - 1)} /><IconButton icon={ArrowDown} label={t('Move {name} down', { name })} disabled={busy || place === count - 1} onClick={() => onMove(place + 1)} /></>}
        <Btn icon={icon} aria-label={`${verb}: ${cliName(a.cli)} ${name}` /* lang:ok: translated parts, a name */} disabled={busy} onClick={onSign}>{verb}</Btn>
        {!own && <More of={name} entries={[{ label: t('Rename'), onSelect: onRename }, { label: a.paid ? t('Mark as free') : t('Mark as paid'), onSelect: onPlan }, { label: t('Remove'), destructive: true, onSelect: onRemove }]} />}
      </>}
    />
  )
}
