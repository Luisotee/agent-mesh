import { Check, KeyRound, Plus } from 'lucide-react'
import { decideSecretUse, deleteSecret, listKnowledge, listSecrets, revokeSecretGrant, setSecret, setSecretPolicy } from '@/actions'
import { useHostState } from '@/context'
import type { SecretGrant, SecretInfo, SecretUseRequest } from '@/gen/agentmesh/v1/secrets_pb'
import type { HostRuntime } from '@/model'
import { ask } from '../ask'
import { openForm, type FormField, type Values } from './form'
import { HomeLine, storeName } from './knowledge'
import { ago, Blank, Btn, Column, Exactly, exact, Group, More, Page, Problem, Row, RowsSkeleton, Section, Tag, useAct, usePageHost, useRead, useReadOnly, useUnreached } from './kit'
import { en, t, tr } from '@/lang'

const KINDS: Record<string, string> = { ssh_key: en('SSH key'), sudo: en('Sudo password'), file: en('File'), env: en('Variable') }
const grantName = (g: SecretGrant) => {
  const host = g.hostName || g.hostDaemonId
  if (g.repo) return t('{program} of {repo} ({branch}), on {host}', { program: g.program, host, repo: g.repo, branch: g.branch })
  if (g.dir) return t('{program} in {dir}, on {host}', { program: g.program, host, dir: g.dir })
  return t('{program} in a scratch folder, on {host}', { program: g.program, host })
}

/** A new secret, or a new value for one there is: it goes to the host and is never shown again. */
function editValue(host: HostRuntime, old: SecretInfo | undefined, done: () => void) {
  const fields: FormField[] = old
    ? [old.kind === 'file' ? { key: 'value', label: t('Value'), kind: 'text', rows: 6, mono: true } : { key: 'value', label: t('Value'), kind: 'secret' }]
    : [
        { key: 'kind', label: t('Kind'), kind: 'segments', options: [['env', t('Variable')], ['file', t('File')], ['sudo', t('Sudo password')]] },
        { key: 'name', label: t('Name'), kind: 'line', placeholder: 'deploy-token' }, // lang:ok: an example name
        { key: 'about', label: t('About'), kind: 'line', placeholder: t('What it is for') },
        { key: 'value', label: t('Value'), kind: 'secret', when: (v) => v.raw('kind') !== 'file' },
        { key: 'file', label: t('Value'), kind: 'text', rows: 6, mono: true, when: (v) => v.raw('kind') === 'file' },
      ]
  openForm({
    title: old ? t('New value for “{name}”', { name: old.name }) : t('Add a secret'), about: t('Stored encrypted and never shown again.'), verb: t('Save'), fields,
    run: async (v: Values) => {
      const kind = old?.kind ?? v.raw('kind')
      const value = v.raw(!old && kind === 'file' ? 'file' : 'value')
      if (!value) throw new Error(t('Enter the value.'))
      if (kind !== 'sudo' && value.length < 8) throw new Error(t('The value needs at least 8 characters.'))
      await setSecret(host.client, old?.name ?? storeName(v.text('name')), kind, old?.about ?? v.text('about'), value)
      done()
    },
  })
}

/** What may use a secret. The host replaces the whole policy at once, so every field is sent. */
function editAccess(host: HostRuntime, s: SecretInfo, done: () => void) {
  // An ssh key and a sudo password are confirmed for a server instead of programs.
  const ofHost = s.kind === 'ssh_key' || s.kind === 'sudo'
  openForm({
    title: t('Access to “{name}”', { name: s.name }), verb: t('Save'),
    fields: [
      { key: 'about', label: t('About'), kind: 'line', value: s.about },
      ...(ofHost
        ? [
            { kind: 'note', text: s.sshHost ? t('For {host} {bound}', { host: s.sshHost, bound: s.boundTo }) : t('Not confirmed for a server yet: mesh secret policy --ssh-host, on the home host.') } satisfies FormField,
            ...(s.sshHost && !s.sshConfirmed ? [{ key: 'confirm', label: t('Confirm it again for {host} as it is now', { host: s.sshHost }), kind: 'switch' } satisfies FormField] : []),
          ]
        : [
            { key: 'allow', label: t('Programs'), kind: 'text', rows: 2, value: s.allow.join('\n'), placeholder: '/usr/bin/curl', hint: t('One absolute path per line, on the home host.'), mono: true }, // lang:ok: a path
            { key: 'inject', label: t('Variable'), kind: 'line', value: s.injectAs, placeholder: 'API_TOKEN' }, // lang:ok: an example name
            { key: 'env', label: t('Other variables'), kind: 'text', rows: 1, value: s.env.join('\n'), placeholder: t('NAME=value'), mono: true },
            { key: 'runOn', label: t('Also runs on'), kind: 'text', rows: 1, value: s.runOn.join('\n'), placeholder: t('One of your hosts per line'), hint: t('Empty: the home host only.') },
            { key: 'leads', label: t('Leads may approve released code'), kind: 'switch', value: s.leadsApprove, hint: t('A repo’s script at a commit of its default branch. You are told of each approval.') },
          ] satisfies FormField[]),
      { key: 'kinds', label: t('Used by'), kind: 'line', value: s.kinds.join(', '), placeholder: 'claude, agy, opencode' }, // lang:ok: CLI names
    ],
    run: async (v) => {
      await setSecretPolicy(host.client, { name: s.name, about: v.text('about'), allow: v.lines('allow'), env: v.lines('env'), injectAs: v.text('inject'), runOn: v.lines('runOn'), sshHost: v.on('confirm') ? s.sshHost : '', kinds: v.words('kinds'), leadsApprove: v.on('leads') })
      done()
    },
  })
}

export function SecretsPage() {
  const host = usePageHost()
  const unreached = useUnreached(host)
  const locked = useReadOnly(host)
  // A use that waits is among the host's waiting items.
  const epoch = useHostState(host, (s) => `${s.storeEpoch}:${s.waiting.length}`)
  const store = useRead(host, 'secrets', async () => {
    const status = (await listKnowledge(host.client)).status
    // The secrets are the home's: one that does not answer has none to list.
    const list = status?.reachable ? await listSecrets(host.client) : undefined
    const requests = [...(list?.requests ?? [])].sort((a, b) => Number((a.at?.seconds ?? 0n) - (b.at?.seconds ?? 0n)) || a.id.localeCompare(b.id))
    return { status, secrets: list?.secrets ?? [], requests }
  }, epoch)
  const value = store.value
  const canAdd = !locked && !!value?.status?.reachable
  const add = canAdd && <Btn main icon={Plus} onClick={() => editValue(host, undefined, store.again)}>{t('Add secret')}</Btn>
  const empty = !!value?.status?.reachable && value.secrets.length === 0 && value.requests.length === 0 && !store.error
  return (
    <Page id="secrets" hosts actions={!empty && add}>
      {unreached ?? (
        !value ? <Column>{store.error ? <Problem why={store.error} onRetry={store.again} /> : <RowsSkeleton label={t('Reading the secrets')} />}</Column>
        : empty ? <Blank icon={KeyRound} action={add}>{t('Keys and passwords your agents may use, and never read')}</Blank>
        : (
          <Column>
            {store.error && <Problem why={store.error} onRetry={store.again} />}
            <HomeLine status={value.status} />
            {value.status?.isHome && value.requests.length > 0 && <Section name={t('Waiting for you')} count={value.requests.length}><Group>{value.requests.map((q) => <Request key={q.id} host={host} q={q} locked={locked} onDone={store.again} />)}</Group></Section>}
            {value.secrets.length > 0 && <Group>{value.secrets.map((s) => <Secret key={s.name} host={host} s={s} home={!!value.status?.isHome} locked={locked} onDone={store.again} />)}</Group>}
          </Column>
        )
      )}
    </Page>
  )
}

/** A use that waits: the program, the variable and the place are what is approved, so none of them is ever cut. */
function Request({ host, q, locked, onDone }: { host: HostRuntime; q: SecretUseRequest; locked: boolean; onDone: () => void }) {
  const { busy, act } = useAct()
  const place = q.repo ? t('of {repo} ({branch})', { repo: q.repo, branch: q.branch }) : q.dir ? t('in {dir}', { dir: q.dir }) : t('in a scratch folder')
  // A line each: a value with a line break in it can't pass for the next one.
  const what = [q.program, q.injectAs && t('as {name}', { name: q.injectAs }), place, q.hostName ? t('on {host}', { host: q.hostName }) : t('on this host')].filter(Boolean).map((w) => (w as string).replaceAll('\n', '\\n')).join('\n')
  const decide = (decline: boolean) => act(() => decideSecretUse(host.client, { id: q.id, decline }).then(onDone))
  return (
    <li className="flex flex-col gap-2.5 px-4 py-3.5 text-[15px]">
      <div className="flex gap-3.5">
        <KeyRound aria-hidden className="mt-0.5 size-5 shrink-0 text-state-needs" />
        <div className="flex min-w-0 flex-1 flex-col gap-[3px] break-words">
          <p className="font-semibold">{q.name}</p>
          <p className="text-muted-foreground">{exact(`${q.by}: ${q.why}`)}</p>
        </div>
      </div>
      <Exactly>{what}</Exactly>
      {!locked && (
        <div className="flex justify-end gap-1.5">
          <Btn disabled={busy} aria-label={t('Decline {name} for {program}', { name: q.name, program: q.program })} onClick={() => decide(true)}>{t('Decline')}</Btn>
          <Btn main disabled={busy} aria-label={t('Approve {name} for {program}', { name: q.name, program: q.program })} onClick={() => decide(false)}>{t('Approve')}</Btn>
        </div>
      )}
    </li>
  )
}

function Secret({ host, s, home, locked, onDone }: { host: HostRuntime; s: SecretInfo; home: boolean; locked: boolean; onDone: () => void }) {
  const when = s.lastUsedAt ? ago(host, Number(s.lastUsedAt.seconds) * 1000) : ''
  const used = !s.lastUsedAt ? '' : s.lastUsedBy ? t('Used {ago} by {by}', { ago: when, by: s.lastUsedBy }) : t('Used {ago}', { ago: when })
  const revoke = (g: SecretGrant) => ask({
    title: t('Revoke access to “{name}”?', { name: s.name }),
    text: t('Approved for {grant}. It will have to ask again before using it.', { grant: grantName(g) }),
    action: t('Revoke'), danger: true,
    run: () => revokeSecretGrant(host.client, g.repo ? { name: s.name, repo: g.repo, branch: g.branch, repoProgram: g.program, hostDaemonId: g.hostDaemonId } : { name: s.name, program: g.program, hostDaemonId: g.hostDaemonId, dir: g.dir }).then(onDone),
  })
  const remove = () => ask({ title: t('Delete “{name}”?', { name: s.name }), text: t('Agents can no longer use it, and its value can’t be read back.'), action: t('Delete'), danger: true, run: () => deleteSecret(host.client, s.name).then(onDone) })
  return (
    <>
      <Row
        icon={KeyRound} name={s.name} lines={[s.about, s.allow.join(', '), used]}
        chips={<>
          <Tag>{KINDS[s.kind] ? tr(KINDS[s.kind]!) : s.kind}</Tag>
          {!s.sshHost && s.allow.length === 0 && s.grants.length === 0 && <Tag tone="need">{t('No access yet')}</Tag>}
          {s.sshHost && <Tag>{s.sshHost}</Tag>}
          {s.sshHost && !s.sshConfirmed && <Tag tone="need">{t('Confirm again')}</Tag>}
          {s.runOnNames.length > 0 && <Tag>{t('Also on {names}', { names: s.runOnNames.join(', ') })}</Tag>}
        </>}
        actions={!locked && <More of={s.name} entries={[
          // What may use a secret is set on its home alone.
          ...(home ? [{ label: t('Edit access'), onSelect: () => editAccess(host, s, onDone) }] : []),
          ...(s.kind !== 'ssh_key' ? [{ label: t('Replace value'), onSelect: () => editValue(host, s, onDone) }] : []),
          'separator', { label: t('Delete'), destructive: true, onSelect: remove },
        ]} />}
      />
      {s.grants.map((g) => (
        <Row
          key={`${g.repo} ${g.branch} ${g.program} ${g.hostDaemonId} ${g.dir}`} icon={Check} name={t('May use it')} lines={[exact(grantName(g)), g.decidedBy && t('Approved by {name}', { name: g.decidedBy })]} className="pl-4"
          actions={!locked && home && <Btn aria-label={t('Revoke {name} for {program} on {host}', { name: s.name, program: g.program, host: g.hostName || g.hostDaemonId })} onClick={() => revoke(g)}>{t('Revoke')}</Btn>}
        />
      ))}
    </>
  )
}
