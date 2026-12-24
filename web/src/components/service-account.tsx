import { useState } from 'react'
import { disconnectConnector, listProjects, renameConnectorAccount, setConnectorAccess } from '@/actions'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/choice'
import { ConfirmDialog } from '@/components/ui/confirm'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input, Select } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { repoName } from '@/derive'
import type { Connector, ConnectorAccess, ConnectorAccount } from '@/gen/agentmesh/v1/connectors_pb'
import type { HostRuntime } from '@/model'
import { refusal } from '@/models'
import { usePolled } from '@/polled'
import { jsonOf } from '@/prefs'
import { groupsOf } from '@/sidebar'

/** The rules of every project that has none of its own (`ConnectorAccess.project_id`). */
export const OTHERS = '*'
/** An account given by its id, which no rename changes. */
const ref = (a: ConnectorAccount) => `id:${a.id}`

export const projectLabel = (x: ConnectorAccess) => (x.projectId === OTHERS ? 'Every other project' : repoName(x.path) + (x.here ? '' : ` on ${x.host}`))

/** What a rule lets a project do, in a few words. */
export function accessWords(x: ConnectorAccess, services: Connector[]) {
  const what = x.services.length > 0 ? x.services.map((s) => services.find((c) => c.service === s)?.title ?? s).join(', ') : 'everything'
  return [what, x.readOnly && 'only reads', x.sendMail && 'sends mail without asking'].filter(Boolean).join(', ')
}

/** One account: its name, the projects whose agents may use it and what they may do, and signing it in again or out. */
export function AccountDialog({ host, account, access, services, onChange, onConnect, onClose }: {
  host: HostRuntime
  account: ConnectorAccount
  access: ConnectorAccess[]
  services: Connector[]
  onChange: (note?: string) => void
  onConnect: () => void
  onClose: () => void
}) {
  const [name, setName] = useState(account.name)
  const [editing, setEditing] = useState<ConnectorAccess | 'new'>()
  const [leaving, setLeaving] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [note, setNote] = useState('')
  const mine = services.filter((c) => account.services.includes(c.service))
  async function run(f: () => Promise<string>) {
    setBusy(true)
    setError('')
    try {
      setNote(await f())
      onChange()
    } catch (e) {
      setError(refusal(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <>
      <Dialog open onOpenChange={(o) => !o && onClose()}>
        <DialogContent title={account.address || account.name} description="Agents name the account they act as by its short name.">
          <form className="flex items-end gap-2 text-xs" onSubmit={(e) => { e.preventDefault(); void run(async () => { await renameConnectorAccount(host.client, ref(account), name.trim()); return '' }) }}>
            <div className="flex-1"><Field label="Name"><Input value={name} onChange={(e) => setName(e.target.value)} placeholder="work" /></Field></div>
            <Button type="submit" variant="outline" disabled={busy || !name.trim() || name.trim() === account.name}>Rename</Button>
          </form>
          <section aria-label="Projects that may use it" className="text-xs">
            <h3 className="text-[13px] font-semibold">Projects that may use it</h3>
            <p className="mt-0.5 text-muted-foreground">A project named here or on another account uses only the accounts it is named on.</p>
            {access.length === 0 && <p className="mt-2">None yet: no agent can use this account.</p>}
            <ul className="mt-1 divide-y">
              {access.map((x) => (
                <li key={x.projectId} className="flex items-start gap-2 py-1.5">
                  <div className="min-w-0 flex-1">
                    <p className="font-medium" title={x.path || undefined}>{projectLabel(x)}</p>
                    <p className="text-muted-foreground">{accessWords(x, services)}</p>
                  </div>
                  <Button size="sm" variant="ghost" aria-label={`Change ${projectLabel(x)}`} onClick={() => setEditing(x)}>Change</Button>
                </li>
              ))}
            </ul>
            <Button size="sm" variant="outline" className="mt-2" onClick={() => setEditing('new')}>Add a project</Button>
          </section>
          {note && <p role="status" className="text-xs whitespace-pre-wrap">{note}</p>}
          {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
          <div className="flex justify-between gap-2 border-t pt-3">
            <Button variant="ghost" onClick={() => setLeaving(true)}>{account.connected ? 'Sign out' : 'Forget it'}</Button>
            <Button variant="outline" onClick={onConnect}>Sign in again</Button>
          </div>
        </DialogContent>
      </Dialog>
      {editing && (
        <AccessDialog
          host={host}
          account={account}
          services={mine}
          rule={editing === 'new' ? undefined : editing}
          access={access}
          onClose={() => setEditing(undefined)}
          onDone={(n) => { setEditing(undefined); setNote(n); onChange() }}
        />
      )}
      <ConfirmDialog
        open={leaving}
        onOpenChange={setLeaving}
        title={account.connected ? `Sign ${account.name} out?` : `Forget ${account.name}?`}
        description={account.connected
          ? 'Agents can no longer use it, on any of your hosts. Projects that use it get an error, never another account in its place.'
          : 'This also drops which projects may use it. A project named on no other account then uses those of every other project.'}
        action={account.connected ? 'Sign out' : 'Forget'}
        run={async () => {
          const r = await disconnectConnector(host.client, ref(account), !account.connected)
          onChange(r.note)
          onClose()
        }}
      />
    </>
  )
}

/** What one project's agents may do as an account. */
function AccessDialog({ host, account, services, rule, access, onClose, onDone }: {
  host: HostRuntime
  account: ConnectorAccount
  services: Connector[]
  rule?: ConnectorAccess
  /** The account's rules: a project that has one is changed, not added again. */
  access: ConnectorAccess[]
  onClose: () => void
  onDone: (note: string) => void
}) {
  const [project, setProject] = useState(rule?.projectId ?? '')
  const [only, setOnly] = useState<string[]>(rule?.services.length ? rule.services : services.map((s) => s.service))
  const [readOnly, setReadOnly] = useState(rule?.readOnly ?? false)
  const [sendMail, setSendMail] = useState(rule?.sendMail ?? false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const list = usePolled(async () => (await listProjects(host.client)).projects, `projects/${host.info.id}`, 60_000)
  const taken = (path: string) => access.some((x) => x.here && x.path === path)
  const groups = Object.keys(groupsOf(jsonOf(host.store.getState().settings['projects.groups']))).filter((g) => !access.some((x) => x.here && x.path.replaceAll('\\', '/').endsWith(`/groups/${g}`)))
  const maySend = project !== '' && project !== OTHERS && !readOnly && only.includes('gmail')
  async function save(remove: boolean) {
    setBusy(true)
    setError('')
    try {
      const r = await setConnectorAccess(host.client, {
        account: ref(account),
        projectIds: rule ? [rule.projectId] : [],
        project: rule || project === OTHERS ? [] : [project],
        otherProjects: !rule && project === OTHERS,
        service: only.length === services.length ? [] : only,
        readOnly,
        sendMail: sendMail && maySend,
        remove,
      })
      onDone(r.note)
    } catch (e) {
      setError(refusal(e))
      setBusy(false)
    }
  }
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={rule ? projectLabel(rule) : 'Add a project'} description={`What its agents may do as ${account.name}.`}>
        <form className="flex flex-col gap-3 text-xs" onSubmit={(e) => { e.preventDefault(); void save(false) }}>
          {!rule && (
            <Field label="Project" hint="A super project covers the agent that leads it. Add its repos too for their workers.">
              <Select value={project} onChange={(e) => setProject(e.target.value)}>
                <option value="">{list.loading && !list.value ? 'Loading…' : 'Choose one'}</option>
                {!access.some((x) => x.projectId === OTHERS) && <option value={OTHERS}>Every other project</option>}
                {groups.length > 0 && <optgroup label="Super projects">{groups.map((g) => <option key={g} value={g}>{g}</option>)}</optgroup>}
                <optgroup label="Repos">{(list.value ?? []).filter((p) => !taken(p.path)).map((p) => <option key={p.path} value={p.path}>{p.name}</option>)}</optgroup>
              </Select>
            </Field>
          )}
          {list.error && !list.value && <p role="alert" className="text-destructive">Couldn't list the host's projects: {list.error}</p>}
          {services.length > 1 && (
            <fieldset className="flex flex-wrap gap-x-4 gap-y-1.5">
              <legend className="mb-1 font-medium text-muted-foreground">Services</legend>
              {services.map((s) => (
                <Check key={s.service} label={s.title} on={only.includes(s.service)} set={(on) => setOnly((cur) => (on ? [...cur, s.service] : cur.filter((x) => x !== s.service)))} />
              ))}
            </fieldset>
          )}
          <Check label="Only read" on={readOnly} set={setReadOnly} />
          {maySend && <Check label="Send new mail and replies without asking me" on={sendMail} set={setSendMail} />}
          {maySend && sendMail && (
            <p role="note" className="rounded border border-destructive/50 p-2">
              These agents read mail that strangers write, and may send mail as {account.name} with no yes of yours. A mail could trick one into sending something. Forwarding, deleting and sharing still wait for you.
            </p>
          )}
          {error && <p role="alert" className="text-destructive">{error}</p>}
          <div className="flex justify-end gap-2">
            {rule && <Button variant="ghost" className="mr-auto" disabled={busy} onClick={() => void save(true)}>Remove</Button>}
            <Button variant="ghost" onClick={onClose}>Cancel</Button>
            <Button type="submit" disabled={busy || !project || only.length === 0}>Save</Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function Check({ label, on, set }: { label: string; on: boolean; set: (on: boolean) => void }) {
  return (
    <label className="flex items-center gap-2">
      <Checkbox checked={on} onCheckedChange={set} />
      {label}
    </label>
  )
}
