import { KeyRound, Pencil, Plus, Trash2 } from 'lucide-react'
import { useEffect, useState } from 'react'
import { deleteKnowledgeHost, deleteKnowledgeNote, deleteSecret, decideSecretUse, listGuidance, listKnowledge, listSecrets, revokeSecretGrant, setKnowledgeHost, setKnowledgeHostOwner, setKnowledgeNote, setSecret, setSecretPolicy } from '@/actions'
import { Button } from '@/components/ui/button'
import { Chip, Chips } from '@/components/ui/chip'
import { ConfirmDialog } from '@/components/ui/confirm'
import { GuidanceEditor } from '@/components/guidance-editor'
import { ServicesPanel } from '@/components/services-panel'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input, Textarea } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { SkeletonLines } from '@/components/ui/skeleton'
import { Segment, Segments } from '@/components/ui/toggle-group'
import { Tip } from '@/components/ui/tooltip'
import { useHostState } from '@/context'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import { KnowledgeOwner, type KnowledgeHost, type KnowledgeNote, type KnowledgeService, type KnowledgeStatusInfo } from '@/gen/agentmesh/v1/knowledge_pb'
import type { SecretGrant, SecretInfo, SecretUseRequest } from '@/gen/agentmesh/v1/secrets_pb'
import type { HostRuntime } from '@/model'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
const lines = (s: string) => s.split('\n').map((x) => x.trim()).filter(Boolean)
const when = (t?: { seconds: bigint }) => (t ? new Date(Number(t.seconds) * 1000).toLocaleString() : '')
/** A host's owner as the row shows it: `personal`, `work · TEIA`, or `owner unknown` when none is set. */
function ownerLabel(h: KnowledgeHost): string {
  if (h.owner === KnowledgeOwner.PERSONAL) return 'personal'
  if (h.owner === KnowledgeOwner.WORK) return h.org ? `work · ${h.org}` : 'work'
  return 'owner unknown'
}
/** A host's key or sudo password as its row says it: the secret's name, and that its confirmation is stale (an agent can't use it until it is confirmed again). */
function secretChip(what: string, name: string, byName: Map<string, SecretInfo>): string {
  const sec = byName.get(name)
  return `${what}: ${name}${sec && sec.sshHost && !sec.sshConfirmed ? ' (confirm again)' : ''}`
}
const splitKinds = (s: string) => s.split(/[\s,]+/).filter(Boolean)

/** A service as one line, `name | port or url | about`, and back. */
function serviceLine(s: KnowledgeService): string {
  const parts = [s.name, s.port ? String(s.port) : s.url, s.about]
  while (parts.length > 1 && parts[parts.length - 1] === '') parts.pop()
  return parts.join(' | ')
}
function parseService(line: string): { name: string; port: number; url: string; about: string } {
  const [name = '', where = '', ...about] = line.split('|').map((x) => x.trim())
  const port = /^\d+$/.test(where) ? Number(where) : 0
  return { name, port, url: port ? '' : where, about: about.join(' | ') }
}

type Edit = { kind: 'host'; host?: KnowledgeHost } | { kind: 'note'; note?: KnowledgeNote } | { kind: 'secret'; secret?: SecretInfo } | { kind: 'policy'; secret: SecretInfo }
type Gone = { kind: 'host' | 'note' | 'secret'; name: string }

/**
 * The user's knowledge store (the same as `mesh knowledge` and `mesh secret`): their hosts and notes, which agents are
 * told of, and the secrets agents may use but never read. A secret's value is typed into a password field and never
 * shown again: the host returns only what a secret is and what may use it. On a host that is not the store's home the
 * calls go through to the home, and the screen says so.
 */
export function KnowledgePanel({ host }: { host: HostRuntime }) {
  const readOnly = useHostState(host, (st) => st.daemon?.actor?.class === ActorClass.READ_ONLY_DEVICE)
  const [status, setStatus] = useState<KnowledgeStatusInfo>()
  const [hosts, setHosts] = useState<KnowledgeHost[]>([])
  const [notes, setNotes] = useState<KnowledgeNote[]>([])
  const [secrets, setSecrets] = useState<SecretInfo[]>([])
  const [requests, setRequests] = useState<SecretUseRequest[]>([])
  const [secretsError, setSecretsError] = useState('')
  const [topics, setTopics] = useState<string[]>([])
  const [loaded, setLoaded] = useState(false)
  const [error, setError] = useState('')
  const [again, setAgain] = useState(0)
  const [edit, setEdit] = useState<Edit>()
  const [gone, setGone] = useState<Gone>()
  const reload = () => setAgain((n) => n + 1)
  useEffect(() => {
    let alive = true
    void (async () => {
      try {
        const k = await listKnowledge(host.client)
        if (!alive) return
        setStatus(k.status)
        setHosts(k.hosts)
        setNotes(k.notes)
        setError('')
        // The topics are guidance, read on their own: their failure must not hide the hosts and notes.
        const g = await listGuidance(host.client).catch(() => undefined)
        if (!alive) return
        setTopics(g?.notes.filter((n) => n.scope.startsWith('topic:') && n.body.trim()).map((n) => n.scope) ?? [])
        // The secrets are the home's: a home that does not answer has none to list.
        // Its failure belongs to the Secrets group alone: the hosts and notes stay editable.
        setSecretsError('')
        try {
          const s = k.status?.reachable ? await listSecrets(host.client) : undefined
          if (!alive) return
          setSecrets(s?.secrets ?? [])
          setRequests(s?.requests ?? [])
        } catch (e) {
          if (!alive) return
          setSecrets([])
          setRequests([])
          setSecretsError(say(e))
        }
      } catch (e) {
        if (alive) setError(say(e))
      } finally {
        if (alive) setLoaded(true)
      }
    })()
    return () => {
      alive = false
    }
  }, [host, again])
  // An empty store is still one to fill: only a home that does not answer (its reason shows above) can't be edited.
  const usable = !!status?.reachable
  const byName = new Map(secrets.map((x) => [x.name, x]))
  return (
    <section aria-label="Knowledge" className="flex flex-col gap-4">
      <div className="rounded-lg border bg-card px-4 py-3 text-xs text-muted-foreground">
        <p className="text-[13px] font-semibold text-foreground">Knowledge and secrets</p>
        <p className="mt-1">
          What your agents are told of your servers, the services they may use for you, and the secrets they may use but never read.{' '}
          {status && !status.isHome && status.home && <>Stored on <strong>{status.home}</strong>; edits go there.</>}
        </p>
        {status?.reason && <p className="mt-1 text-state-needs">{status.reason}</p>}
        {error && <p role="alert" className="mt-1 text-destructive">{error}</p>}
      </div>
      <ServicesPanel host={host} readOnly={readOnly} />
      {!loaded && !error && <SkeletonLines label="Reading the knowledge" lines={4} />}
      {loaded && !error && (
        <>
          <section aria-label="Guidance for all projects" className="rounded-lg border bg-card px-4 py-3">
            <h2 className="text-[13px] font-semibold">Guidance: all projects</h2>
            <div className="mt-2">
              <GuidanceEditor host={host} scope="all" hint="How you work, told to every agent in every project, free models included. Never a host, address, private path, organisation or project fact: those go in a project's own guidance or a note." />
            </div>
          </section>
          {topics.map((t) => (
            <section key={t} aria-label={`Guidance for ${t.slice('topic:'.length)}`} className="rounded-lg border bg-card px-4 py-3">
              <h2 className="text-[13px] font-semibold">Guidance: {t.slice('topic:'.length)}</h2>
              <div className="mt-2">
                <GuidanceEditor host={host} scope={t} hint="Your rules for one kind of job. Agents are told the first line, and read the rest when that job comes up." />
              </div>
            </section>
          ))}
          <Group title="Hosts" count={hosts.length} add={!readOnly && usable ? () => setEdit({ kind: 'host' }) : undefined}>
            {hosts.length === 0 && <Empty>No host yet.</Empty>}
            {hosts.map((h) => (
              <li key={h.name} className="flex items-start gap-3 px-4 py-2.5" data-testid={`knowledge-host-${h.name}`}>
                <div className="min-w-0 flex-1 text-xs">
                  <p className="text-[13px] font-medium">{h.name}</p>
                  <p className="text-muted-foreground">{h.about}</p>
                  <Chips className="mt-1">
                    <Chip>{[h.user && `${h.user}@`, h.address, h.port ? `:${h.port}` : ''].join('')}</Chip>
                    {h.services.length > 0 && <Chip>{h.services.length} {h.services.length === 1 ? 'service' : 'services'}</Chip>}
                    <Chip>{ownerLabel(h)}</Chip>
                    {h.sshSecret && <Chip>{secretChip('ssh key', h.sshSecret, byName)}</Chip>}
                    {h.sudoSecret && <Chip>{secretChip('sudo', h.sudoSecret, byName)}</Chip>}
                    {h.updatedBy?.by && <Chip>{h.updatedBy.agent ? `written by ${h.updatedBy.by}` : `by ${h.updatedBy.by}`}</Chip>}
                  </Chips>
                </div>
                {!readOnly && <Row label={h.name} onEdit={() => setEdit({ kind: 'host', host: h })} onDelete={() => setGone({ kind: 'host', name: h.name })} />}
              </li>
            ))}
          </Group>
          <Group title="Notes" count={notes.length} add={!readOnly && usable ? () => setEdit({ kind: 'note' }) : undefined}>
            {notes.length === 0 && <Empty>No note yet.</Empty>}
            {notes.map((n) => (
              <li key={n.name} className="flex items-start gap-3 px-4 py-2.5" data-testid={`knowledge-note-${n.name}`}>
                <div className="min-w-0 flex-1 text-xs">
                  <p className="text-[13px] font-medium">{n.name}</p>
                  <p className="text-muted-foreground">{n.about}</p>
                  {n.updatedBy?.by && (
                    <Chips className="mt-1">
                      <Chip>{n.updatedBy.agent ? `written by ${n.updatedBy.by}` : `by ${n.updatedBy.by}`}</Chip>
                    </Chips>
                  )}
                </div>
                {!readOnly && <Row label={n.name} onEdit={() => setEdit({ kind: 'note', note: n })} onDelete={() => setGone({ kind: 'note', name: n.name })} />}
              </li>
            ))}
          </Group>
          <Group title="Secrets" count={secrets.length} add={!readOnly && usable && !secretsError ? () => setEdit({ kind: 'secret' }) : undefined}>
            {secretsError && <li role="alert" className="px-4 py-2.5 text-xs text-destructive">{secretsError}</li>}
            {secrets.length === 0 && !secretsError && <Empty>No secret yet.</Empty>}
            {secrets.map((s) => (
              <li key={s.name} className="flex items-start gap-3 px-4 py-2.5" data-testid={`knowledge-secret-${s.name}`}>
                <KeyRound className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden />
                <div className="min-w-0 flex-1 text-xs">
                  <p className="text-[13px] font-medium">{s.name}</p>
                  {s.about && <p className="text-muted-foreground">{s.about}</p>}
                  <Chips className="mt-1">
                    <Chip>{s.kind}</Chip>
                    {s.sshHost && <Chip>{`${s.kind === 'sudo' ? 'sudo on' : 'ssh to'} ${s.sshHost}${s.sshConfirmed ? '' : ': confirm again'}`}</Chip>}
                    {s.allow.length > 0 && <Chip>{s.allow.join(', ')}</Chip>}
                    {s.runOnNames.length > 0 && <Chip>also on {s.runOnNames.join(', ')}</Chip>}
                    {!(status?.isHome && !readOnly) && s.grants.length > 0 && <Chip>approved: {s.grants.map((g) => `${grantLabel(g)} on ${g.hostName || g.hostDaemonId}`).join('; ')}</Chip>}
                    {s.fingerprint && <Chip>{s.fingerprint}</Chip>}
                  </Chips>
                  {status?.isHome && !readOnly && s.grants.length > 0 && (
                    <ul className="mt-1 space-y-1">
                      {s.grants.map((g) => (
                        <li key={`${g.repo} ${g.branch} ${g.program} ${g.hostDaemonId} ${g.dir}`} className="flex items-center gap-2" data-testid={`knowledge-grant-${s.name}-${g.program}`}>
                          <span className="min-w-0 flex-1 truncate">Approved: {grantLabel(g)} on {g.hostName || g.hostDaemonId}{!g.repo && !g.dir ? ' in a scratch directory' : ''}{g.decidedBy ? `, by ${g.decidedBy}` : ''}</span>
                          <Button size="sm" variant="ghost" aria-label={`Revoke ${s.name} for ${g.program} on ${g.hostName || g.hostDaemonId}`} onClick={async () => { await revokeSecretGrant(host.client, g.repo ? { name: s.name, repo: g.repo, branch: g.branch, repoProgram: g.program, hostDaemonId: g.hostDaemonId } : { name: s.name, program: g.program, hostDaemonId: g.hostDaemonId, dir: g.dir }); reload() }}>Revoke</Button>
                        </li>
                      ))}
                    </ul>
                  )}
                  {s.lastUsedAt && <p className="mt-1 text-muted-foreground">Last used {when(s.lastUsedAt)}{s.lastUsedBy && ` by ${s.lastUsedBy}`}</p>}
                </div>
                {!readOnly && (
                  <>
                    {s.kind !== 'ssh_key' && (
                      <Tip label="Replace the value">
                        <Button size="icon" variant="ghost" className="size-7" aria-label={`Replace the value of ${s.name}`} onClick={() => setEdit({ kind: 'secret', secret: s })}>
                          <KeyRound />
                        </Button>
                      </Tip>
                    )}
                    {/* What may use a secret is set on the home host only (`SetSecretPolicy`): never offered where it would fail. */}
                    <Row label={s.name} onEdit={status?.isHome ? () => setEdit({ kind: 'policy', secret: s }) : undefined} onDelete={() => setGone({ kind: 'secret', name: s.name })} edit="Edit what may use it" />
                  </>
                )}
              </li>
            ))}
          </Group>
          {status?.isHome && requests.length > 0 && (
            <Group title="Waiting for your approval" count={requests.length}>
              {requests.map((q) => (
                <li key={q.id} className="flex items-start gap-3 px-4 py-2.5" data-testid={`knowledge-secret-request-${q.id}`}>
                  <div className="min-w-0 flex-1 text-xs">
                    <p className="text-[13px] font-medium">{q.name}: {q.program}</p>
                    <p className="text-muted-foreground">{q.by}{q.hostName ? ` on ${q.hostName}` : ''}{q.repo ? `, released code of ${q.repo} (${q.branch})` : q.dir ? ` in ${q.dir}` : ' in a scratch directory'}{q.injectAs ? ` as ${q.injectAs}` : ''} — {q.why}</p>
                  </div>
                  {!readOnly && (
                    <div className="flex gap-1">
                      <Button size="sm" variant="ghost" aria-label={`Approve ${q.name} for ${q.program}`} onClick={async () => { await decideSecretUse(host.client, { id: q.id }); reload() }}>Approve</Button>
                      <Button size="sm" variant="ghost" aria-label={`Decline ${q.name} for ${q.program}`} onClick={async () => { await decideSecretUse(host.client, { id: q.id, decline: true }); reload() }}>Decline</Button>
                    </div>
                  )}
                </li>
              ))}
            </Group>
          )}
        </>
      )}
      {edit?.kind === 'host' && <HostForm host={host} initial={edit.host} onClose={() => setEdit(undefined)} onSaved={reload} />}
      {edit?.kind === 'note' && <NoteForm host={host} initial={edit.note} onClose={() => setEdit(undefined)} onSaved={reload} />}
      {edit?.kind === 'secret' && <SecretForm host={host} initial={edit.secret} onClose={() => setEdit(undefined)} onSaved={reload} />}
      {edit?.kind === 'policy' && <PolicyForm host={host} secret={edit.secret} onClose={() => setEdit(undefined)} onSaved={reload} />}
      <ConfirmDialog
        open={!!gone}
        onOpenChange={(o) => !o && setGone(undefined)}
        title={`Delete ${gone?.name ?? 'the entry'}?`}
        description={gone?.kind === 'secret' ? 'Its value is destroyed: agents can no longer use it, and it cannot be read back.' : 'Agents are no longer told of it.'}
        action="Delete"
        run={async () => {
          if (!gone) return
          if (gone.kind === 'host') await deleteKnowledgeHost(host.client, gone.name)
          else if (gone.kind === 'note') await deleteKnowledgeNote(host.client, gone.name)
          else await deleteSecret(host.client, gone.name)
          reload()
        }}
      />
    </section>
  )
}

function Group({ title, count, add, children }: { title: string; count: number; add?: () => void; children: React.ReactNode }) {
  return (
    <section aria-label={title} className="rounded-lg border bg-card">
      <div className="flex items-center gap-2 border-b px-4 py-2.5">
        <h2 className="flex-1 text-[13px] font-semibold">
          {title} <span className="font-normal text-muted-foreground">({count})</span>
        </h2>
        {add && (
          <Button size="sm" variant="outline" onClick={add} aria-label={`Add to ${title}`}>
            <Plus /> Add
          </Button>
        )}
      </div>
      <ul className="divide-y">{children}</ul>
    </section>
  )
}

const Empty = ({ children }: { children: React.ReactNode }) => <li className="px-4 py-2.5 text-xs text-muted-foreground">{children}</li>

function Row({ label, onEdit, onDelete, edit = 'Edit' }: { label: string; onEdit?: () => void; onDelete: () => void; edit?: string }) {
  return (
    <>
      {onEdit && (
        <Tip label={edit}>
          <Button size="icon" variant="ghost" className="size-7" aria-label={`${edit} ${label}`} onClick={onEdit}>
            <Pencil />
          </Button>
        </Tip>
      )}
      <Tip label="Delete">
        <Button size="icon" variant="ghost" className="size-7" aria-label={`Delete ${label}`} onClick={onDelete}>
          <Trash2 />
        </Button>
      </Tip>
    </>
  )
}

/** A form in a dialog: Save runs `save`, and its failure shows in the dialog. */
function FormDialog({ title, description, onClose, save, valid, children }: { title: string; description?: string; onClose: () => void; save: () => Promise<unknown>; valid: boolean; children: React.ReactNode }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function go() {
    if (busy || !valid) return
    setBusy(true)
    setError('')
    try {
      await save()
      onClose()
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={title} description={description}>
        <form
          className="flex flex-col gap-3"
          onSubmit={(e) => {
            e.preventDefault()
            void go()
          }}
        >
          {children}
          {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
          <div className="flex justify-end gap-2">
            <Button variant="ghost" onClick={onClose}>Cancel</Button>
            <Button type="submit" disabled={busy || !valid}>Save</Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  )
}

type FormProps<T> = { host: HostRuntime; initial?: T; onClose: () => void; onSaved: () => void }

function HostForm({ host, initial, onClose, onSaved }: FormProps<KnowledgeHost>) {
  const [name, setName] = useState(initial?.name ?? '')
  const [address, setAddress] = useState(initial?.address ?? '')
  const [port, setPort] = useState(initial?.port ? String(initial.port) : '')
  const [user, setUser] = useState(initial?.user ?? '')
  const [about, setAbout] = useState(initial?.about ?? '')
  const [services, setServices] = useState((initial?.services ?? []).map(serviceLine).join('\n'))
  const [notes, setNotes] = useState(initial?.notes ?? '')
  const [kinds, setKinds] = useState((initial?.kinds ?? []).join(', '))
  const [owner, setOwner] = useState<'unknown' | 'personal' | 'work'>(initial?.owner === KnowledgeOwner.PERSONAL ? 'personal' : initial?.owner === KnowledgeOwner.WORK ? 'work' : 'unknown')
  const [org, setOrg] = useState(initial?.org ?? '')
  const ownerValue = owner === 'personal' ? KnowledgeOwner.PERSONAL : owner === 'work' ? KnowledgeOwner.WORK : KnowledgeOwner.UNSPECIFIED
  return (
    <FormDialog
      title={initial ? `Edit ${initial.name}` : 'Add a host'}
      description="A server your agents may need to reach. No password or key goes here: those are secrets."
      onClose={onClose}
      valid={/^[a-z0-9-]+$/.test(name) && address.trim() !== '' && (port === '' || /^\d+$/.test(port)) && (owner !== 'work' || (org.trim() !== '' && org.length <= 64 && !org.includes('`')))}
      save={async () => {
        await setKnowledgeHost(host.client, {
          name,
          address: address.trim(),
          port: Number(port || 0),
          user: user.trim(),
          about: about.trim(),
          services: lines(services).map(parseService),
          notes,
          kinds: splitKinds(kinds),
          // The entry is replaced whole: the projects agents recorded on it go back as they were.
          projects: initial?.projects ?? [],
        })
        // The owner is kept apart from the entry: an edit keeps it, so it is set by its own call, and only when it changed.
        if (ownerValue !== (initial?.owner ?? KnowledgeOwner.UNSPECIFIED) || (owner === 'work' && org.trim() !== (initial?.org ?? ''))) {
          await setKnowledgeHostOwner(host.client, name, ownerValue, owner === 'work' ? org.trim() : '')
        }
        onSaved()
      }}
    >
      <Field label="Name" hint="Lowercase letters, digits and dashes.">
        <Input value={name} onChange={(e) => setName(e.target.value)} disabled={!!initial} />
      </Field>
      <Field label="Owner" hint="Agents use a work host only for that organisation's own projects. Unknown: they ask first.">
        <Segments value={owner} onValueChange={setOwner} label="Owner">
          <Segment value="unknown">Unknown</Segment>
          <Segment value="personal">Personal</Segment>
          <Segment value="work">Work</Segment>
        </Segments>
      </Field>
      {owner === 'work' && (
        <Field label="Organisation">
          <Input value={org} onChange={(e) => setOrg(e.target.value)} placeholder="Who owns it" />
        </Field>
      )}
      <Field label="Address">
        <Input value={address} onChange={(e) => setAddress(e.target.value)} placeholder="A DNS name or an IP address" />
      </Field>
      <div className="flex gap-2">
        <Field label="User">
          <Input value={user} onChange={(e) => setUser(e.target.value)} />
        </Field>
        <Field label="Port" hint="Empty is 22.">
          <Input value={port} onChange={(e) => setPort(e.target.value)} inputMode="numeric" />
        </Field>
      </div>
      <Field label="About" hint="One line: what the host is for.">
        <Input value={about} onChange={(e) => setAbout(e.target.value)} />
      </Field>
      <Field label="Services" hint="One per line: name | port or URL | about.">
        <Textarea value={services} onChange={(e) => setServices(e.target.value)} />
      </Field>
      <Field label="Notes" hint="Markdown.">
        <Textarea value={notes} onChange={(e) => setNotes(e.target.value)} />
      </Field>
      <Field label="Told to" hint="CLIs, comma separated. Empty is claude, agy and opencode.">
        <Input value={kinds} onChange={(e) => setKinds(e.target.value)} />
      </Field>
    </FormDialog>
  )
}

function NoteForm({ host, initial, onClose, onSaved }: FormProps<KnowledgeNote>) {
  const [name, setName] = useState(initial?.name ?? '')
  const [about, setAbout] = useState(initial?.about ?? '')
  const [body, setBody] = useState(initial?.body ?? '')
  const [kinds, setKinds] = useState((initial?.kinds ?? []).join(', '))
  return (
    <FormDialog
      title={initial ? `Edit ${initial.name}` : 'Add a note'}
      description="Guidance that is not a host: how you want something done. No secret goes here."
      onClose={onClose}
      valid={/^[a-z0-9-]+$/.test(name) && body.trim() !== ''}
      save={async () => {
        await setKnowledgeNote(host.client, { name, about: about.trim(), body, kinds: splitKinds(kinds) })
        onSaved()
      }}
    >
      <Field label="Name" hint="Lowercase letters, digits and dashes.">
        <Input value={name} onChange={(e) => setName(e.target.value)} disabled={!!initial} />
      </Field>
      <Field label="About" hint="One line.">
        <Input value={about} onChange={(e) => setAbout(e.target.value)} />
      </Field>
      <Field label="Note" hint="Markdown.">
        <Textarea className="min-h-40" value={body} onChange={(e) => setBody(e.target.value)} />
      </Field>
      <Field label="Told to" hint="CLIs, comma separated. Empty is claude, agy and opencode.">
        <Input value={kinds} onChange={(e) => setKinds(e.target.value)} />
      </Field>
    </FormDialog>
  )
}

/** A new secret, or a new value for one that exists: the value goes to the host and is never shown again. */
function SecretForm({ host, initial, onClose, onSaved }: FormProps<SecretInfo>) {
  const [name, setName] = useState(initial?.name ?? '')
  const [kind, setKind] = useState(initial?.kind || 'env')
  const [about, setAbout] = useState(initial?.about ?? '')
  const [value, setValue] = useState('')
  return (
    <FormDialog
      title={initial ? `Replace the value of ${initial.name}` : 'Add a secret'}
      description="The value is kept encrypted on the host that holds your knowledge and is never shown again. Agents use it through the host; they never read it."
      onClose={onClose}
      valid={/^[a-z0-9-]+$/.test(name) && value.length >= (kind === 'sudo' ? 1 : 8)}
      save={async () => {
        await setSecret(host.client, name, kind, about.trim(), value)
        setValue('')
        onSaved()
      }}
    >
      <Field label="Name" hint="Lowercase letters, digits and dashes.">
        <Input value={name} onChange={(e) => setName(e.target.value)} disabled={!!initial} />
      </Field>
      <Field label="Kind" hint="env: a value in an environment variable. file: a file the command is given the path of. sudo: a host's sudo password, for `mesh ssh --sudo` on that host.">
        <select className="h-8 w-full rounded-md border border-input bg-surface px-2 text-[13px]" value={kind} onChange={(e) => setKind(e.target.value)} disabled={!!initial}>
          <option value="env">env</option>
          <option value="file">file</option>
          <option value="sudo">sudo</option>
        </select>
      </Field>
      <Field label="About">
        <Input value={about} onChange={(e) => setAbout(e.target.value)} />
      </Field>
      <Field label="Value" hint={kind === 'sudo' ? 'One line. A short password is hidden wherever it appears in a command\'s output, so it can garble that output.' : 'At least 8 characters. A passphrase-protected ssh key is imported with `mesh secret set`.'}>
        {kind === 'file' ? (
          <Textarea className="font-mono" autoComplete="off" spellCheck={false} value={value} onChange={(e) => setValue(e.target.value)} />
        ) : (
          <Input type="password" autoComplete="off" value={value} onChange={(e) => setValue(e.target.value)} />
        )}
      </Field>
    </FormDialog>
  )
}

/**
 * What may use a secret. The host replaces the whole policy at once, so every field is sent, and an ssh key keeps
 * the host it is confirmed for only if it is left as it is.
 */
/** A grant as the user reads it: a released-code grant names its repo, branch and script, a path grant its directory. */
function grantLabel(g: SecretGrant): string {
  if (g.repo) return `${g.program} of ${g.repo} (released on ${g.branch})`
  return `${g.program}${g.dir ? ` in ${g.dir}` : ''}`
}

function PolicyForm({ host, secret, onClose, onSaved }: { host: HostRuntime; secret: SecretInfo; onClose: () => void; onSaved: () => void }) {
  const [about, setAbout] = useState(secret.about)
  const [allow, setAllow] = useState(secret.allow.join('\n'))
  const [env, setEnv] = useState(secret.env.join('\n'))
  const [injectAs, setInjectAs] = useState(secret.injectAs)
  const [runOn, setRunOn] = useState(secret.runOn.join('\n'))
  const [reconfirm, setReconfirm] = useState(false)
  const [kinds, setKinds] = useState(secret.kinds.join(', '))
  const [leadsApprove, setLeadsApprove] = useState(secret.leadsApprove)
  // An ssh key and a sudo password are confirmed for a host instead of programs.
  const ssh = secret.kind === 'ssh_key' || secret.kind === 'sudo'
  return (
    <FormDialog
      title={`What may use ${secret.name}`}
      description="Only the programs listed here, on the host that holds the secret, may be run with it."
      onClose={onClose}
      valid
      save={async () => {
        await setSecretPolicy(host.client, { name: secret.name, about: about.trim(), allow: lines(allow), env: lines(env), injectAs: injectAs.trim(), runOn: lines(runOn), sshHost: reconfirm ? secret.sshHost : '', kinds: splitKinds(kinds), leadsApprove: !ssh && leadsApprove })
        onSaved()
      }}
    >
      <Field label="About">
        <Input value={about} onChange={(e) => setAbout(e.target.value)} />
      </Field>
      {ssh ? (
        <div className="flex flex-col gap-1 text-xs text-muted-foreground">
          <p>{secret.sshHost ? `Confirmed for ${secret.sshHost}${secret.boundTo ? ` (${secret.boundTo})` : ''}.` : 'Not confirmed for a host yet: use `mesh secret policy --ssh-host` on the home host.'}</p>
          {secret.sshHost && !secret.sshConfirmed && (
            <label className="flex items-center gap-2">
              <input type="checkbox" checked={reconfirm} onChange={(e) => setReconfirm(e.target.checked)} />
              {secret.kind === 'sudo' ? "The host's entry or the password changed: confirm the password for the host as it is now" : "The host's entry changed: confirm the key for it as it is now"}
            </label>
          )}
        </div>
      ) : (
        <>
          <Field label="Programs that may run with it" hint="One absolute path per line, on the host that holds the secret.">
            <Textarea className="font-mono" value={allow} onChange={(e) => setAllow(e.target.value)} />
          </Field>
          <Field label="Environment variable of the value" hint="The variable that holds the value, or the path of a file with it.">
            <Input value={injectAs} onChange={(e) => setInjectAs(e.target.value)} />
          </Field>
          <Field label="Other environment" hint="One NAME=value per line; not secret.">
            <Textarea className="font-mono" value={env} onChange={(e) => setEnv(e.target.value)} />
          </Field>
          <Field label="Hosts it may also run on" hint="One owned host link per line (device id or name, as `mesh host list` shows); empty means the home host only. The program runs in the current directory there.">
            <Textarea className="font-mono" value={runOn} onChange={(e) => setRunOn(e.target.value)} />
          </Field>
          <label className="flex items-start gap-2 text-xs">
            <input type="checkbox" className="mt-0.5" checked={leadsApprove} onChange={(e) => setLeadsApprove(e.target.checked)} />
            <span>
              Leads may approve released code
              <span className="block text-muted-foreground">A run's lead may approve, as you do, a repo's script run from a clean checkout at a commit on the repo's default branch. You are told of each approval and can revoke it here.</span>
            </span>
          </label>
        </>
      )}
      <Field label="Used by" hint="CLIs, comma separated. Empty is claude, agy and opencode.">
        <Input value={kinds} onChange={(e) => setKinds(e.target.value)} />
      </Field>
    </FormDialog>
  )
}
