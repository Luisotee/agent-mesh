import { ChevronDown, ExternalLink, Folder, Folders, ListTodo, Mail, Plug, Plus, type LucideIcon } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { connectConnector, decideConnectorRequest, disallowConnector, disconnectConnector, finishConnector, listConnectorRequests, listConnectors, listProjects, renameConnectorAccount, setConnectorAccess, setSetting } from '@/actions'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { useApp } from '@/context'
import { repoName } from '@/derive'
import type { Connector, ConnectorAccess, ConnectorAccount, ConnectorPermission, ConnectorRequest, ListConnectorsResponse } from '@/gen/agentmesh/v1/connectors_pb'
import type { HostRuntime } from '@/model'
import { refusal } from '@/models'
import { ask } from '../ask'
import { SwitchRow } from '../parts/form'
import { useLists } from '../use'
import { openForm, type FormField, type Values } from './form'
import { Btn, Column, Exactly, Group, MenuButton, More, Nothing, Page, Problem, Row, RowsSkeleton, Section, Tag, useAct, usePageHost, useRead, useReadOnly, useUnreached } from './kit'
import { dateLocale, t, tr } from '@/lang'

const HOW_TO = 'https://github.com/Luisotee/agent-mesh/blob/main/docs/configuration.md#connected-services'
/** The rule of every project that has none of its own. */
const OTHERS = '*'
const MAIL = 'gmail'
const ICONS: Record<string, LucideIcon> = { google: Mail, todoist: ListTodo }

const nameOf = (provider: string) => provider.charAt(0).toUpperCase() + provider.slice(1)
const titles = (c: Connector[]) => c.map((x) => x.title).join(', ')
const projectName = (x: ConnectorAccess) => (x.projectId === OTHERS ? t('Every other project') : x.here ? repoName(x.path) : t('{project} on {host}', { project: repoName(x.path), host: x.host }))
/** An account by its id, which no rename changes. */
const ref = (a: ConnectorAccount) => `id:${a.id}`

interface Connect { provider: string; again?: ConnectorAccount; another?: boolean }

/** The user's accounts elsewhere that agents may use: which project uses which, and the calls that wait for the user. The sign-in stays on the knowledge home. */
export function ServicesPage() {
  const app = useApp()
  const host = usePageHost()
  const unreached = useUnreached(host)
  const locked = useReadOnly(host)
  const list = useRead(host, 'services', () => listConnectors(host.client), '', 15_000)
  // What waits is on this computer, and shows even when the store's home does not answer; a new one goes at the end, so none moves under the pointer.
  const waiting = useRead(host, 'service-calls', () => (locked ? Promise.resolve([]) : listConnectorRequests(host.client).then((r) => r.requests.sort((a, b) => Number((a.createdAt?.seconds ?? 0n) - (b.createdAt?.seconds ?? 0n)) || a.id.localeCompare(b.id)))), locked, 15_000)
  const [login, setLogin] = useState<{ id: string; url: string; waits: boolean; provider: string }>() // lang:ok: type
  const { busy, act } = useAct()
  const after = (note = '') => {
    if (note) app.notify(note)
    list.again()
    waiting.again()
  }

  function connect({ provider, again, another }: Connect) {
    const google = provider === 'google'
    // A Google client works for the account that made it, and signing out drops it.
    const needs = google && (another || (again && !again.connected))
    const start = async (v?: Values) => {
      const clientId = v?.text('client') ?? '', clientSecret = v?.text('secret') ?? ''
      if (another && !v?.text('name')) throw new Error(t('Give the account a name.'))
      if (!clientId !== !clientSecret || (needs && !clientId)) throw new Error(t('Enter the client ID and its secret.'))
      const r = await connectConnector(host.client, { provider, clientId, clientSecret, name: again?.name ?? v?.text('name') ?? '' })
      setLogin({ id: r.id, url: r.url, waits: r.waits, provider })
      app.api.openExternal(r.url)
    }
    const fields: FormField[] = [
      ...(another ? [{ key: 'name', label: t('Name'), kind: 'line', placeholder: t('work'), hint: t('What you and your agents call it.') } satisfies FormField] : []),
      ...(google ? [
        { kind: 'note', text: needs ? t('Google asks for a client of your own; it is free.') : t('Google asks for a client of your own; it is free. Leave both empty to use the last one.'), link: { label: t('How to make one'), url: HOW_TO } },
        { key: 'client', label: t('Client ID'), kind: 'line', placeholder: '….apps.googleusercontent.com' }, // lang:ok: a domain
        { key: 'secret', label: t('Client secret'), kind: 'secret' },
      ] satisfies FormField[] : []),
    ]
    // Nothing to ask: the sign-in opens at once.
    if (fields.length === 0) act(() => start())
    else openForm({ title: again ? t('Sign in to “{name}” again', { name: again.name }) : t('Connect {name}', { name: nameOf(provider) }), verb: t('Continue'), fields, run: start })
  }

  const value = list.value
  const providers = [...new Set(value?.connectors.map((c) => c.provider))]
  const signed = providers.filter((p) => value?.accounts.some((a) => a.provider === p))
  return (
    <Page id="services" hosts actions={!locked && signed.length > 0 && <MenuButton label={t("Add account")} entries={signed.map((p) => ({ label: nameOf(p), onSelect: () => connect({ provider: p, another: true }) }))} className="inline-flex h-[34px] cursor-pointer items-center gap-[7px] rounded-[10px] bg-soft px-[13px] text-[14.5px] font-medium hover:bg-hover coarse:h-11"><Plus aria-hidden className="size-4" />{t('Add account')}</MenuButton>}>
      {unreached ?? (
        <Column>
          {!!waiting.value?.length && <Section name={t('Waiting for you')} count={waiting.value.length}><Group>{waiting.value.map((q) => <Waiting key={q.id} host={host} q={q} title={value?.connectors.find((c) => c.service === q.service)?.title ?? q.service} onDone={after} />)}</Group></Section>}
          {list.error && <Problem why={list.error} onRetry={list.again} />}
          {!value && list.loading && <RowsSkeleton rows={2} label={t("Reading the services")} />}
          {value && (
            <div className="flex flex-col gap-3">
              {providers.map((p) => {
                const accounts = value.accounts.filter((a) => a.provider === p)
                return accounts.length > 0
                  ? accounts.map((a) => <Account key={a.id} host={host} account={a} list={value} locked={locked} onConnect={() => connect({ provider: p, again: a })} onDone={after} />)
                  : <Provider key={p} host={host} provider={p} services={value.connectors.filter((c) => c.provider === p)} locked={locked || busy} onConnect={() => connect({ provider: p })} onDone={after} />
              })}
            </div>
          )}
          {!!value?.allowed.length && <Section name={t('Allowed without asking')} count={value.allowed.length}><Group>{value.allowed.map((p) => <Allowed key={p.id} host={host} p={p} title={value.connectors.find((c) => c.service === p.service)?.title ?? p.service} locked={locked} onDone={after} />)}</Group></Section>}
          {!!value?.accounts.length && <SwitchRow label={t("Use these instead of Claude’s own connectors")} note={t('Claude’s own don’t wait for your approval. Agents change at their next start.')} on={value.replaceClaude} disabled={locked || busy} onChange={(on) => act(() => setSetting(host.client, 'connectors.replace_claude', on).then(list.again))} />}
        </Column>
      )}
      <Dialog open={!!login} onOpenChange={(o) => !o && (setLogin(undefined), after())}>
        {login && <Finish host={host} login={login} onDone={(note) => (setLogin(undefined), after(note))} />}
      </Dialog>
    </Page>
  )
}

/** A call that waits: all of what it would do, as the host froze it. */
function Waiting({ host, q, title, onDone }: { host: HostRuntime; q: ConnectorRequest; title: string; onDone: (note: string) => void }) {
  const { busy, act } = useAct()
  const decide = (p: { decline?: boolean; forAgent?: boolean; forProject?: boolean; forEveryProject?: boolean }) => act(() => decideConnectorRequest(host.client, { id: q.id, ...p }).then((r) => onDone(r.note)))
  const tool = q.tool.replace(/[_-]/g, ' ')
  // A card that asks to let agents record what the user allows in chat; it is no call.
  const what = q.record ? t('Let {agent} remember this?', { agent: q.agentName }) : q.account ? t('{service} as {account}: {tool}', { service: title, account: q.account, tool }) : `${title}: ${tool}`
  const always = [
    { label: t('This agent, until it ends'), onSelect: () => decide({ forAgent: true }) },
    ...(q.project ? [{ label: t('The project {name}', { name: q.project }), onSelect: () => decide({ forProject: true }) }] : []),
    { label: t('Every project'), onSelect: () => decide({ forEveryProject: true }) },
  ]
  return (
    <li className="flex flex-col gap-2.5 px-4 py-3.5 text-[15px]">
      <div className="flex gap-3.5">
        <Plug aria-hidden className="mt-0.5 size-5 shrink-0 text-state-needs" />
        <div className="flex min-w-0 flex-1 flex-col gap-[3px] break-words">
          <p className="font-semibold">{what}</p>
          <p className="text-muted-foreground">{q.agentName}: {q.why}</p>
          {q.reason && <p className="text-sm text-muted-foreground">{t('Waits: {why}', { why: tr(q.reason) })}</p>}
        </div>
      </div>
      <div role="group" tabIndex={0} aria-label={t("What it would do")} className="max-h-72 overflow-y-auto rounded-[10px]"><Exactly>{q.preview}</Exactly></div>
      <div className="flex flex-wrap justify-end gap-1.5">
        <Btn disabled={busy} aria-label={t('Decline {what}', { what })} onClick={() => decide({ decline: true })}>{t('Decline')}</Btn>
        {!q.record && <MenuButton label={q.oneFile ? t('Always allow edits') : t('Always allow {tool} on anything', { tool })} disabled={busy} entries={always} className="inline-flex h-[34px] cursor-pointer items-center gap-[7px] rounded-[10px] bg-soft px-[13px] text-[14.5px] font-medium hover:bg-hover disabled:cursor-default disabled:opacity-45 coarse:h-11">{q.oneFile ? t('Always allow edits') : t('Always allow {tool} on anything', { tool })}<ChevronDown aria-hidden className="size-4 text-muted-foreground" /></MenuButton>}
        <Btn main disabled={busy} aria-label={t('Approve {what}', { what })} onClick={() => decide({})}>{q.record ? t('Turn on and allow') : t('Approve once')}</Btn>
      </div>
    </li>
  )
}

/** What a permission covers, in words. */
function covers(p: ConnectorPermission, service: string) {
  const at = p.key.indexOf(':')
  const kind = p.key.slice(0, at)
  const id = p.key.slice(at + 1)
  const name = p.title || id
  if (kind === 'drive') return t('Edit the file “{name}”', { name })
  if (kind === 'calendar') return t('Change events in the calendar {name}', { name })
  if (kind === 'todoist') return t('Change the Todoist project “{name}”', { name })
  if (kind === 'tool') return t('{service}: {tool}, on anything', { service, tool: id.slice(id.indexOf('/') + 1).replace(/[_-]/g, ' ') })
  return t('Everything in {service}, sending and deleting included', { service })
}

/** One thing agents do without asking: whose it is, the user's words it came from, and taking it back. */
function Allowed({ host, p, title, locked, onDone }: { host: HostRuntime; p: ConnectorPermission; title: string; locked: boolean; onDone: (note: string) => void }) {
  const who = p.agentId ? t('Agent {name}, until it ends', { name: p.agentName }) : p.projectId === OTHERS ? t('Every project') : repoName(p.path)
  const what = covers(p, title)
  const remove = () => ask({ title: t('Take this permission back?'), text: `${who}: ${what}`, action: t('Remove'), danger: true, run: () => disallowConnector(host.client, p.id).then((r) => onDone(r.note)) })
  return (
    <Row
      icon={p.agentId ? Plug : p.projectId === OTHERS ? Folders : Folder} name={what}
      lines={[[who, p.account, p.createdAt && new Date(Number(p.createdAt.seconds) * 1000).toLocaleDateString()].filter(Boolean).join(' · '), p.said && `“${p.said}”`]}
      actions={!locked && <More of={what} entries={[{ label: t('Remove'), destructive: true, onSelect: remove }]} />}
    />
  )
}

/** A provider with no account yet; a host older than accounts has one sign-in for each. */
function Provider({ host, provider, services, locked, onConnect, onDone }: { host: HostRuntime; provider: string; services: Connector[]; locked: boolean; onConnect: () => void; onDone: (note: string) => void }) {
  const on = services.some((c) => c.connected)
  const broken = services.find((c) => c.broken)?.broken
  const leave = () => ask({ title: t('Disconnect {name}?', { name: nameOf(provider) }), text: t('Agents can no longer use its services, on any of your hosts.'), action: t('Disconnect'), danger: true, run: () => disconnectConnector(host.client, provider).then((r) => onDone(r.note)) })
  return (
    <Group>
      <Row icon={ICONS[provider] ?? Plug} name={nameOf(provider)} lines={[titles(services)]} wrong={broken && t('Not working: {why}', { why: broken })}
        actions={!locked && <>{(!on || broken) && <Btn aria-label={t('Connect {name}', { name: nameOf(provider) })} onClick={onConnect}>{t('Connect')}</Btn>}{on && <Btn aria-label={t('Disconnect {name}', { name: nameOf(provider) })} onClick={leave}>{t('Disconnect')}</Btn>}</>} />
    </Group>
  )
}

function Account({ host, account: a, list, locked, onConnect, onDone }: { host: HostRuntime; account: ConnectorAccount; list: ListConnectorsResponse; locked: boolean; onConnect: () => void; onDone: (note?: string) => void }) {
  const groups = useLists().find((h) => h.host === host)?.lists.projects.filter((p) => p.group) ?? []
  const { busy, act } = useAct()
  const rules = list.access.filter((x) => x.accountId === a.id)
  const services = list.connectors.filter((c) => a.services.includes(c.service))
  const missing = list.connectors.filter((c) => c.provider === a.provider && !a.services.includes(c.service))
  const rename = () => ask({ title: t('Rename “{name}”', { name: a.name }), action: t('Rename'), line: { label: t('Name'), value: a.name }, run: (name) => renameConnectorAccount(host.client, ref(a), name).then(() => onDone()) })
  const leave = () => ask({
    ...(a.connected
      ? { title: t('Sign out of “{name}”?', { name: a.name }), text: t('Agents can no longer use it, on any of your hosts. Projects that use it get an error, never another account.'), action: t('Sign out') }
      : { title: t('Forget “{name}”?', { name: a.name }), text: t('Which projects may use it is forgotten too. One named on no other account then uses those of every other project.'), action: t('Forget') }),
    danger: true, run: () => disconnectConnector(host.client, ref(a), !a.connected).then((r) => onDone(r.note)),
  })
  const remove = (x: ConnectorAccess) => ask({
    title: t('Remove access for {project}?', { project: projectName(x) }),
    text: x.projectId === OTHERS
      ? t('Projects with no rule of their own will no longer use “{account}”.', { account: a.name })
      : t('Removes its rule for “{account}”. A project named on no account then uses those of every other project.', { account: a.name }),
    action: t('Remove'), danger: true,
    run: () => setConnectorAccess(host.client, { account: ref(a), projectIds: [x.projectId], remove: true }).then((r) => onDone(r.note)),
  })
  /** What one project's agents may do as this account: a new rule, or a change of one. */
  const access = (rule?: ConnectorAccess) => act(async () => {
    const projects = rule ? [] : (await listProjects(host.client)).projects
    const all = services.map((s) => s.service)
    const project = (v: Values) => rule?.projectId ?? v.raw('project')
    const chosen = (v: Values) => (all.length > 1 ? v.many('services') : all)
    const maySend = (v: Values) => chosen(v).includes(MAIL) && !v.on('read') && !['', OTHERS].includes(project(v))
    const has = (path: string) => rules.some((x) => x.here && x.path === path)
    const hasGroup = (name: string) => rules.some((x) => x.here && x.path.replaceAll('\\', '/').endsWith(`/groups/${name}`))
    openForm({
      title: rule ? t('{project} on “{name}”', { project: projectName(rule), name: a.name }) : t('Let a project use “{name}”', { name: a.name }), verb: t('Save'),
      fields: [
        ...(rule ? [] : [{
          key: 'project', label: t('Project'), kind: 'pick',
          options: [
            ['', t('Choose a project')],
            ...(rules.some((x) => x.projectId === OTHERS) ? [] : [[OTHERS, t('Every other project')] as const]),
            // By its own folder where that is known: a repo can have the same name.
            ...groups.filter((g) => !hasGroup(g.name)).map((g) => [g.folder || g.name, t('{name} (super project)', { name: g.name })] as const),
            ...projects.filter((p) => !has(p.path)).map((p) => [p.path, p.name] as const),
          ],
        } satisfies FormField]),
        ...(all.length > 1 ? [{ key: 'services', label: t('Services'), kind: 'many', options: services.map((s) => [s.service, s.title] as const), value: rule?.services.length ? rule.services : all } satisfies FormField] : []),
        { key: 'read', label: t('Only read'), kind: 'switch', value: rule?.readOnly },
        { key: 'send', label: t('Send mail without asking you'), kind: 'switch', value: rule?.sendMail, when: maySend, hint: t('These agents read mail from strangers: one could trick them into sending something.') },
      ],
      run: async (v) => {
        const at = project(v), of = chosen(v)
        if (!at) throw new Error(t('Choose a project.'))
        if (of.length === 0) throw new Error(t('Choose a service.'))
        const r = await setConnectorAccess(host.client, {
          account: ref(a), projectIds: rule ? [at] : [], project: rule || at === OTHERS ? [] : [at], otherProjects: !rule && at === OTHERS,
          // None named: all of them, a later one too.
          service: of.length === all.length ? [] : of, readOnly: v.on('read'), sendMail: v.on('send') && maySend(v),
        })
        onDone(r.note)
      },
    })
  })
  return (
    <Group>
      <Row
        icon={ICONS[a.provider] ?? Plug} name={`${nameOf(a.provider)}: ${a.name}`}
        lines={[a.address, a.connected && missing.length > 0 && t('Not allowed at the sign-in: {services}', { services: titles(missing) })]}
        wrong={a.broken ? t('Not working: {why}', { why: a.broken }) : a.connected ? undefined : t('Signed out')}
        actions={!locked && <>
          {(a.broken || !a.connected) && <Btn onClick={onConnect}>{t('Sign in again')}</Btn>}
          <Btn icon={Plus} disabled={busy} aria-label={t('Let a project use {name}', { name: a.name })} onClick={() => access()}>{t('Add project')}</Btn>
          <More of={a.name} entries={[{ label: t('Rename'), onSelect: rename }, { label: t('Sign in again'), onSelect: onConnect }, 'separator', { label: a.connected ? t('Sign out') : t('Forget'), destructive: true, onSelect: leave }]} />
        </>}
      />
      {rules.length === 0 && <Nothing>{t('No project uses it yet')}</Nothing>}
      {rules.map((x) => (
        <Row
          key={x.projectId} icon={x.projectId === OTHERS ? Folders : Folder} name={projectName(x)}
          lines={[x.services.length > 0 ? titles(list.connectors.filter((c) => x.services.includes(c.service))) : t('All services')]}
          chips={<>{x.readOnly && <Tag>{t('Only reads')}</Tag>}{x.sendMail && <Tag tone="need">{t('Sends mail without asking')}</Tag>}</>}
          actions={!locked && <More of={projectName(x)} entries={[{ label: t('Edit access'), onSelect: () => access(x) }, { label: t('Remove'), destructive: true, onSelect: () => remove(x) }]} />}
        />
      ))}
    </Group>
  )
}

/** The sign-in under way in another tab. The host finishes by itself when that browser runs on it; else the page it ended on is pasted here. */
function Finish({ host, login, onDone }: { host: HostRuntime; login: { id: string; url: string; waits: boolean; provider: string }; onDone: (note?: string) => void }) {
  const app = useApp()
  const [back, setBack] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const done = useRef(onDone)
  done.current = onDone
  useEffect(() => {
    let live = true
    const is = () => listConnectors(host.client).then((c) => c.connectors.some((x) => x.provider === login.provider && x.connected && !x.broken), () => false)
    // A second sign-in to a provider looks the same from here: only a first one shows by itself on an older host.
    const before = login.waits ? Promise.resolve(false) : is()
    const look = async () => {
      if (login.waits) {
        const r = await finishConnector(host.client, login.id, '')
        if (live && !r.pending) done.current(r.note)
      } else if (!(await before) && (await is()) && live) done.current()
    }
    const timer = setInterval(() => void look().catch((e: unknown) => live && setError(refusal(e))), login.waits ? 2_000 : 3_000)
    return () => {
      live = false
      clearInterval(timer)
    }
  }, [host, login])
  return (
    <DialogContent title={t('Sign in to {name}', { name: nameOf(login.provider) })} description={t('In the page that opened, within ten minutes.')}>
      <form className="flex flex-col gap-4" onSubmit={(e) => {
        e.preventDefault()
        setBusy(true)
        setError('')
        finishConnector(host.client, login.id, back.trim()).then((r) => onDone(r.note), (err: unknown) => (setError(refusal(err)), setBusy(false)))
      }}>
        <Btn icon={ExternalLink} className="self-start" onClick={() => app.api.openExternal(login.url)}>{t('Open the page')}</Btn>
        <Field label={t("It ended on a page that does not load?")} hint={t('Paste that page’s whole address.')}><Input value={back} onChange={(e) => setBack(e.target.value)} placeholder="http://127.0.0.1:…" /* lang:ok: an address */ autoCapitalize="none" spellCheck={false} /></Field>
        {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        <div className="flex justify-end"><Btn main type="submit" disabled={busy || !back.trim()}>{t('Finish')}</Btn></div>
      </form>
    </DialogContent>
  )
}
