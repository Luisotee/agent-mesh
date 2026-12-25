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
import { t } from '@/lang'

const TerminalView = lazy(() => import('@/components/terminal-view').then((t) => ({ default: t.TerminalView })))

/** What logs a CLI in by hand, for the account it is signed in to itself. */
const LOGIN: Record<string, string> = { claude: 'claude auth login', agy: 'agy login', opencode: 'opencode auth login', copilot: 'copilot login', codex: 'codex login', cursor: 'cursor-agent login', grok: 'grok login' }
const nameOf = (a: Account) => (a.id ? a.name : 'Your own login')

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
  const setKey = (a: Account) => openForm({
    title: `Key of “${a.name}”`, about: 'Kept on the computer and never shown again.', verb: 'Save',
    fields: [{ key: 'key', label: 'API key', kind: 'secret' }, ...(a.cli === 'opencode' ? [{ kind: 'note' as const, text: 'Make one at', link: { label: 'opencode.ai/auth', url: 'https://opencode.ai/auth' } }] : [])],
    run: (v) => (v.text('key') ? written(() => setAccountKey(host.client, a.cli, a.id, v.text('key'))) : Promise.reject(new Error('Enter the key.'))),
  })
  const add = (cli: string) => openForm({
    title: `Add a ${cliName(cli)} account`, verb: 'Add',
    fields: [
      { key: 'name', label: 'Name', kind: 'line', value: nextAccountName(accounts, cli) },
      { key: 'paid', label: 'Paid plan', kind: 'switch' },
      ...(cli === 'agy' ? [{ kind: 'note' as const, text: 'agent-mesh never switches Antigravity accounts by itself: Google suspends accounts that do.', link: { label: 'Google’s forum', url: 'https://discuss.ai.google.dev/t/185460' } }] : []),
    ],
    run: async (v) => {
      if (!v.text('name')) throw new Error('Enter a name.')
      const r = await addAccount(host.client, { cli, name: v.text('name'), paid: v.on('paid'), method: cli === 'opencode' ? 'key' : 'home', provider: cli === 'opencode' ? 'opencode-go' : '' })
      await host.reloadAccounts()
      // The next step is the same for everyone: its key, or its login.
      if (r.account) setTimeout(() => (r.account!.method === 'key' ? setKey(r.account!) : signIn(r.account!)))
    },
  })
  const rename = (a: Account) => ask({ title: `Rename “${a.name}”`, action: 'Rename', line: { label: 'Name', value: a.name }, run: (name) => written(() => updateAccount(host.client, { cli: a.cli, id: a.id, name })) })
  const remove = (a: Account) => {
    const bound = Object.values(host.store.getState().agents).filter((x) => x.state !== AgentState.RETIRED && x.kind === a.cli && x.account === a.id)
    ask({
      title: `Remove “${a.name}”?`, action: bound.length > 0 ? 'Move and remove' : 'Remove', danger: true,
      text: `Its login or key is deleted from the computer.${bound.length > 0 ? ` ${bound.map((x) => x.name).join(', ')} ${bound.length === 1 ? 'goes' : 'go'} on with your own login.` : ''}`,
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
              <Section key={cli} name={cliName(cli)} action={!readOnly && <Btn icon={Plus} aria-label={`Add a ${cliName(cli)} account`} disabled={busy} onClick={() => add(cli)}>{t('Add')}</Btn>}>
                <Group>
                  {mine.map((a) => {
                    const place = added.indexOf(a)
                    const full = quota.find((q) => q.vendor === modelVendor(cli) && q.account === a.id)
                    return <AccountRow key={a.id} account={a} used={full && Math.round(quotaWorst(full.lines).used)} place={place} count={added.length} busy={busy} readOnly={readOnly}
                      // Positions count from 1 among the added ones.
                      onMove={(to) => act(() => written(() => updateAccount(host.client, { cli, id: a.id, position: to + 1 })))}
                      onSign={() => (a.id === '' ? setHow(cli) : a.method === 'key' ? setKey(a) : signIn(a))}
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
        <DialogContent title={`Log in to ${cliName(how)}`} description={`Run this in a terminal on ${host.info.name}:`}>
          <div className="flex items-center gap-2"><Exactly>{LOGIN[how] ?? `${how} login`}</Exactly><CopyButton text={LOGIN[how] ?? `${how} login`} of="command" /></div>
        </DialogContent>
      </Dialog>
    </Page>
  )
}

function AccountRow({ account: a, used, place, count, busy, readOnly, onMove, onSign, onRename, onPlan, onRemove }: { account: Account; used?: number; place: number; count: number; busy: boolean; readOnly: boolean; onMove: (to: number) => void; onSign: () => void; onRename: () => void; onPlan: () => void; onRemove: () => void }) {
  const own = a.id === ''
  const name = nameOf(a)
  const [verb, icon] = own ? ['How to log in', Terminal] as const : a.method === 'key' ? ['Set key', KeyRound] as const : ['Log in', LogIn] as const
  return (
    <Row
      mark={<VendorIcon decorative kind={a.cli} vendor={modelVendor(a.cli)} className="size-[18px]" />}
      name={name}
      chips={<>
        {a.auth === AccountAuth.IN ? <Tag tone="done">{t('signed in')}</Tag> : a.auth === AccountAuth.OUT ? <Tag tone="need">{t('not signed in')}</Tag> : null}
        {!own && <Tag>{a.paid ? 'paid' : 'free'}</Tag>}
        {a.inUse > 0 && <Tag>{a.inUse} {a.inUse === 1 ? 'agent' : 'agents'}</Tag>}
      </>}
      lines={[used !== undefined && `${used}% used`]}
      actions={!readOnly && <>
        {!own && count > 1 && <><IconButton icon={ArrowUp} label={`Move ${name} up`} disabled={busy || place === 0} onClick={() => onMove(place - 1)} /><IconButton icon={ArrowDown} label={`Move ${name} down`} disabled={busy || place === count - 1} onClick={() => onMove(place + 1)} /></>}
        <Btn icon={icon} aria-label={`${verb}: ${cliName(a.cli)} ${name}`} disabled={busy} onClick={onSign}>{verb}</Btn>
        {!own && <More of={name} entries={[{ label: 'Rename', onSelect: onRename }, { label: a.paid ? 'Mark as free' : 'Mark as paid', onSelect: onPlan }, { label: 'Remove', destructive: true, onSelect: onRemove }]} />}
      </>}
    />
  )
}
