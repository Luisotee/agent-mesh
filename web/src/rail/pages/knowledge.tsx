import { BookOpen, Clock, FileText, Folder, Globe, Pencil, Plus, Server } from 'lucide-react'
import { useState } from 'react'
import { deleteKnowledgeHost, deleteKnowledgeNote, knowledgeLog, listKnowledge, revertKnowledge, setKnowledgeHost, setKnowledgeHostOwner, setKnowledgeNote } from '@/actions'
import { Markdown } from '@/components/markdown'
import { ActionMenu } from '@/components/ui/menu'
import { useHostState } from '@/context'
import { KnowledgeOwner, type KnowledgeAuthor, type KnowledgeHost, type KnowledgeNote, type KnowledgeService, type KnowledgeStatusInfo } from '@/gen/agentmesh/v1/knowledge_pb'
import type { HostRuntime } from '@/model'
import { ask } from '../ask'
import { go, href, up } from '../router'
import { openForm, type Values } from './form'
import { HistoryDialog } from './history'
import { ago, Beside, Blank, Btn, Column, DetailHead, Entries, Entry, Fact, Group, More, Page, Problem, Row, RowsSkeleton, Section, usePageHost, useRead, useReadOnly, useUnreached } from './kit'
import { t, tr } from '@/lang'

/** The store's own rule for a name. */
export function storeName(name: string): string {
  if (/^[a-z0-9][a-z0-9-]{0,39}$/.test(name)) return name
  throw new Error(t('Name: up to 40 lowercase letters, digits and dashes, not starting with a dash.'))
}
const serviceLine = (s: KnowledgeService) => {
  const parts = [s.name, s.port ? String(s.port) : s.url, s.about]
  while (parts.length > 1 && !parts[parts.length - 1]) parts.pop()
  return parts.join(' | ')
}
const serviceOf = (line: string) => {
  const [name = '', at = '', ...about] = line.split('|').map((x) => x.trim())
  const port = /^\d+$/.test(at) ? Number(at) : 0
  return { name, port, url: port ? '' : at, about: about.join(' | ') }
}
const ownerName = (h: KnowledgeHost) => (h.owner === KnowledgeOwner.PERSONAL ? t('Personal') : h.owner === KnowledgeOwner.WORK ? (h.org ? t('Work: {org}', { org: h.org }) : t('Work')) : t('Not set'))
const author = (a?: KnowledgeAuthor) => (a?.by ? (a.agent ? t('{by} (agent)', { by: a.by }) : a.by) : '')
const when = (host: HostRuntime, t?: { seconds: bigint }) => ago(host, Number(t?.seconds ?? 0n) * 1000)

/** Where the store is kept, when it is another computer, or why it can't be reached. */
export const HomeLine = ({ status }: { status?: KnowledgeStatusInfo }) =>
  status && !status.reachable ? <p className="rounded-[14px] bg-needbg px-4 py-3 text-[15px]">{status.reason ? tr(status.reason) : t('Can’t reach {home}, which keeps it.', { home: status.home })}</p>
    : status && !status.isHome && status.home ? <p className="text-sm text-muted-foreground">{t('Kept on {home}', { home: status.home })}</p> : null

function editServer(host: HostRuntime, old: KnowledgeHost | undefined, done: (name: string) => void) {
  openForm({
    title: old ? t('Edit “{name}”', { name: old.name }) : t('Add a server'), verb: t('Save'),
    fields: [
      { key: 'name', label: t('Name'), kind: 'line', value: old?.name, placeholder: 'web-1', locked: !!old }, // lang:ok: an example name
      { key: 'address', label: t('Address'), kind: 'line', value: old?.address, placeholder: t('DNS name or IP address') },
      { key: 'user', label: t('User'), kind: 'line', value: old?.user },
      { key: 'port', label: t('SSH port'), kind: 'line', value: old?.port ? String(old.port) : '', placeholder: '22', number: true },
      { key: 'about', label: t('About'), kind: 'line', value: old?.about, placeholder: t('What it is for') },
      { key: 'owner', label: t('Owner'), kind: 'segments', options: [['', t('Not set')], ['personal', t('Personal')], ['work', t('Work')]], value: old?.owner === KnowledgeOwner.PERSONAL ? 'personal' : old?.owner === KnowledgeOwner.WORK ? 'work' : '' },
      { key: 'org', label: t('Organisation'), kind: 'line', value: old?.org, when: (v) => v.raw('owner') === 'work' },
      { key: 'services', label: t('Services'), kind: 'text', rows: 2, value: old?.services.map(serviceLine).join('\n'), placeholder: t('name | port or URL | about'), mono: true },
      { key: 'notes', label: t('Notes'), kind: 'text', rows: 3, value: old?.notes, placeholder: 'Markdown' }, // lang:ok: a format name
      { key: 'kinds', label: t('Told to'), kind: 'line', value: old?.kinds.join(', '), placeholder: 'claude, agy, opencode' }, // lang:ok: CLI names
    ],
    run: async (v) => {
      const name = old?.name ?? storeName(v.text('name'))
      const address = v.text('address'), port = v.text('port')
      if (!address) throw new Error(t('Enter the address.'))
      if (port && (!/^\d+$/.test(port) || Number(port) > 65535)) throw new Error(t('SSH port: a number up to 65535.'))
      const owner = v.raw('owner') === 'personal' ? KnowledgeOwner.PERSONAL : v.raw('owner') === 'work' ? KnowledgeOwner.WORK : KnowledgeOwner.UNSPECIFIED
      const org = owner === KnowledgeOwner.WORK ? v.text('org') : ''
      if (owner === KnowledgeOwner.WORK && (!org || org.length > 64 || org.includes('`'))) throw new Error(t('Enter the organisation, in 64 characters at most.'))
      // The entry is replaced whole: what agents recorded on it goes back as it was.
      await setKnowledgeHost(host.client, { name, address, port: Number(port || 0), user: v.text('user'), about: v.text('about'), services: v.lines('services').map(serviceOf), notes: v.raw('notes'), kinds: v.words('kinds'), projects: old?.projects ?? [] })
      // The owner is not part of the entry and has a call of its own.
      if (owner !== (old?.owner ?? KnowledgeOwner.UNSPECIFIED) || org !== (old?.org ?? '')) await setKnowledgeHostOwner(host.client, name, owner, org)
      done(name)
    },
  })
}

function editNote(host: HostRuntime, old: KnowledgeNote | undefined, done: (name: string) => void) {
  openForm({
    title: old ? t('Edit “{name}”', { name: old.name }) : t('Add a note'), verb: t('Save'),
    fields: [
      { key: 'name', label: t('Name'), kind: 'line', value: old?.name, placeholder: 'backups', locked: !!old }, // lang:ok: an example name
      { key: 'about', label: 'About', kind: 'line', value: old?.about, placeholder: t('What it tells, in one line') },
      { key: 'body', label: t('Note'), kind: 'text', rows: 10, value: old?.body, placeholder: 'Markdown', mono: true }, // lang:ok: a format name
      { key: 'kinds', label: t('Told to'), kind: 'line', value: old?.kinds.join(', '), placeholder: 'claude, agy, opencode' }, // lang:ok: CLI names
    ],
    run: async (v: Values) => {
      const name = old?.name ?? storeName(v.text('name'))
      if (!v.text('body')) throw new Error(t('Write the note.'))
      await setKnowledgeNote(host.client, { name, about: v.text('about'), body: v.raw('body'), kinds: v.words('kinds') })
      done(name)
    },
  })
}

type Picked = { entry: 'host' | 'note'; name: string }

export function KnowledgePage({ sub }: { sub?: string }) {
  const host = usePageHost()
  const unreached = useUnreached(host)
  const readOnly = useReadOnly(host)
  const epoch = useHostState(host, (s) => s.storeEpoch)
  const store = useRead(host, 'knowledge', () => listKnowledge(host.client), epoch)
  const [history, setHistory] = useState<Picked>()
  const value = store.value
  const locked = readOnly || !value?.status?.reachable
  const [kind, ...rest] = (sub ?? '').split(':')
  const name = rest.join(':')
  const picked = kind === 'server' ? value?.hosts.find((h) => h.name === name) : kind === 'note' ? value?.notes.find((n) => n.name === name) : undefined
  // The first entry, when none is picked or what was open is gone.
  const server = picked ? (kind === 'server' ? (picked as KnowledgeHost) : undefined) : value?.hosts[0]
  const note = picked ? (kind === 'note' ? (picked as KnowledgeNote) : undefined) : server ? undefined : value?.notes[0]
  const shown = server ?? note
  const to = (k: 'server' | 'note') => (n: string) => (go({ at: 'page', page: 'knowledge', sub: `${k}:${n}` }), store.again())
  const addEntries = [{ label: t('Server'), onSelect: () => editServer(host, undefined, to('server')) }, { label: t('Note'), onSelect: () => editNote(host, undefined, to('note')) }]
  const add = (main: boolean) => !locked && <ActionMenu align="end" entries={addEntries} trigger={<Btn main={main} icon={Plus}>{t('Add')}</Btn>} />
  return (
    <Page id="knowledge" hosts actions={shown && <span className={picked ? 'max-md:hidden' : undefined}>{add(false)}</span>} within={picked && shown ? { name: shown.name, up: () => up({ at: 'page', page: 'knowledge' }) } : undefined}>
      {unreached ?? (
        !value ? <Column>{store.error ? <Problem why={store.error} onRetry={store.again} /> : <RowsSkeleton label={t('Reading the knowledge')} />}</Column>
        : !shown ? (
          <>
            <div className="flex flex-col gap-2 px-7 empty:hidden max-md:px-4">{store.error && <Problem why={store.error} onRetry={store.again} />}<HomeLine status={value.status} /></div>
            <Blank icon={BookOpen} action={add(true)}>{t('What your agents should know of your servers, and your notes')}</Blank>
          </>
        ) : (
          <>
            <div className="flex flex-col gap-2 px-7 pb-2 empty:hidden max-md:px-4">{store.error && <Problem why={store.error} onRetry={store.again} />}<HomeLine status={value.status} /></div>
            <Beside
              open={!!picked}
              list={<>
                {value.hosts.length > 0 && <Entries name={t('Servers')}>{value.hosts.map((h) => <Entry key={h.name} icon={Server} name={h.name} on={shown === h} href={href({ at: 'page', page: 'knowledge', sub: `server:${h.name}` })} />)}</Entries>}
                {value.notes.length > 0 && <Entries name={t('Notes')}>{value.notes.map((n) => <Entry key={n.name} icon={FileText} name={n.name} on={shown === n} href={href({ at: 'page', page: 'knowledge', sub: `note:${n.name}` })} />)}</Entries>}
              </>}
            >
              <Column>
                <div className="flex flex-col gap-1">
                  <DetailHead name={shown.name} titled={!!picked}>
                    <Btn icon={Clock} aria-label={t("History")} onClick={() => setHistory({ entry: server ? 'host' : 'note', name: shown.name })} />
                    {!locked && <>
                      <Btn icon={Pencil} onClick={() => (server ? editServer(host, server, to('server')) : editNote(host, note, to('note')))}>{t('Edit')}</Btn>
                      <More of={shown.name} entries={[{ label: t('Delete'), destructive: true, onSelect: () => ask({ title: t('Delete “{name}”?', { name: shown.name }), text: t('Agents are no longer told of it.'), action: t('Delete'), danger: true, run: () => (server ? deleteKnowledgeHost(host.client, shown.name) : deleteKnowledgeNote(host.client, shown.name)).then(() => (up({ at: 'page', page: 'knowledge' }), store.again())) }) }]} />
                    </>}
                  </DetailHead>
                  {shown.about && <p className="break-words">{shown.about}</p>}
                  <p className="text-[13.5px] text-muted-foreground">{[shown.kinds.length > 0 && t('Told to {names}', { names: shown.kinds.join(', ') }), [author(shown.updatedBy), when(host, shown.updatedAt)].filter(Boolean).join(', ')].filter(Boolean).join('. ')}</p>
                </div>
                {server ? <ServerDetail h={server} /> : note && <Markdown className="text-[15px]">{note.body}</Markdown>}
              </Column>
            </Beside>
          </>
        )
      )}
      {history && (
        <HistoryDialog
          name={history.name} onClose={() => setHistory(undefined)} onRestored={store.again}
          read={() => knowledgeLog(host.client, history.entry, history.name).then((r) => r.versions.map((v) => ({ id: String(v.version), by: author(v.author), at: when(host, v.at), deleted: v.deleted, diff: v.diff, restore: locked ? undefined : () => revertKnowledge(host.client, history.entry, history.name, v.version) })))}
        />
      )}
    </Page>
  )
}

function ServerDetail({ h }: { h: KnowledgeHost }) {
  return (
    <>
      <Group>
        <Fact name={t('Address')} value={h.address} />
        {(h.user || h.port > 0) && <Fact name="SSH" /* lang:ok: a protocol name */ value={`${h.user ? `${h.user}@` : ''}${h.address}${h.port > 0 ? `:${h.port}` : ''}`} />}
        <Fact name={t('Owner')} value={ownerName(h)} copy={false} />
        {h.sshSecret && <Fact name={t('SSH key')} value={h.sshSecret} />}
        {h.sudoSecret && <Fact name={t('Sudo password')} value={h.sudoSecret} />}
      </Group>
      {h.services.length > 0 && <Section name={t('Services')} count={h.services.length}><Group>{h.services.map((s) => <Row key={s.name} icon={Globe} name={s.name} lines={[s.port > 0 ? t('Port {port}', { port: s.port }) : s.url, s.about]} />)}</Group></Section>}
      {h.projects.length > 0 && <Section name={t('Projects')} count={h.projects.length}><Group>{h.projects.map((p) => <Row key={p.repo} icon={Folder} name={p.repo} lines={[p.deploy]} />)}</Group></Section>}
      {h.notes.trim() && <Section name={t('Notes')}><Markdown className="text-[15px]">{h.notes}</Markdown></Section>}
    </>
  )
}
