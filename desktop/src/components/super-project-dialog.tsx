import { useState } from 'react'
import { listProjects, setSetting } from '@/actions'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/choice'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { useApp } from '@/context'
import { repoName } from '@/derive'
import type { HostRuntime } from '@/model'
import { refusal } from '@/models'
import { jsonOf } from '@/prefs'
import { usePolled } from '@/polled'
import { groupsOf } from '@/sidebar'
import type { JsonValue } from '@bufbuild/protobuf'
import { ProjectRowsSkeleton } from './add-project'

/**
 * Makes a super project: a name and the repos it holds (the one it was opened from, and at least one more). The sidebar shows
 * them as one tree, and an agent started at the group has each repo's rules and skills. It is the host's `projects.groups`
 * setting, which `mesh set projects.groups` edits the same way.
 */
export function SuperProjectDialog({ host, repo }: { host: HostRuntime; repo: string }) {
  const app = useApp()
  const [name, setName] = useState('')
  const [picked, setPicked] = useState<string[]>([repo])
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const list = usePolled(async () => (await listProjects(host.client)).projects, `projects/${host.info.id}`, 60_000)
  const close = () => app.closeSuperProject()
  const clean = name.trim()
  async function save() {
    if (busy) return
    if (!/^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(clean)) return setError('A name of letters, digits, dots, dashes and underscores')
    if (picked.length < 2) return setError('Pick at least one more repo')
    const groups = groupsOf(jsonOf(host.store.getState().settings['projects.groups']))
    if (groups[clean]) return setError(`There is a super project ${clean} already`)
    setBusy(true)
    setError('')
    try {
      await setSetting(host.client, 'projects.groups', { ...groups, [clean]: picked } as JsonValue)
      close()
    } catch (e) {
      setError(refusal(e))
      setBusy(false)
    }
  }
  const others = (list.value ?? []).filter((p) => p.path !== repo)
  return (
    <Dialog open onOpenChange={(o) => !o && close()}>
      <DialogContent title="New super project" description={`Several repos of ${host.info.name} as one tree in the sidebar, with an agent that works across them and has each repo's rules.`}>
        <form className="flex flex-col gap-3" onSubmit={(e) => { e.preventDefault(); void save() }}>
          <Field label="Name">
            <Input autoFocus value={name} onChange={(e) => { setName(e.target.value); setError('') }} placeholder="shop" />
          </Field>
          <p className="text-xs text-muted-foreground">With {repoName(repo)}:</p>
          {list.loading && !list.value && <ProjectRowsSkeleton label="Loading the host's projects" rows={3} />}
          {list.error && !list.value && <p role="alert" className="text-xs text-destructive">Couldn't list the host's projects: {list.error}</p>}
          <ul aria-label="Repos" className="flex max-h-56 flex-col overflow-y-auto">
            {others.map((p) => (
              <li key={p.path}>
                <label className="flex items-center gap-2 rounded-md px-2 py-1.5 hover:bg-accent">
                  <Checkbox checked={picked.includes(p.path)} onCheckedChange={(on) => { setPicked((cur) => (on ? [...cur, p.path] : cur.filter((x) => x !== p.path))); setError('') }} />
                  <span className="flex min-w-0 flex-col">
                    <span className="text-[13px] font-medium">{p.name}</span>
                    <span className="truncate font-mono text-xs text-muted-foreground">{p.path}</span>
                  </span>
                </label>
              </li>
            ))}
          </ul>
          {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
          <div className="flex justify-end gap-2">
            <Button type="button" variant="ghost" onClick={close}>Cancel</Button>
            <Button type="submit" disabled={busy || !clean || picked.length < 2}>Create</Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  )
}
