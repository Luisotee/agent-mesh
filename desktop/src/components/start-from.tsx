import { GitPullRequest } from 'lucide-react'
import { useState } from 'react'
import { listProjects } from '@/actions'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { ActionMenu, type MenuEntry } from '@/components/ui/menu'
import type { Project } from '@/gen/agentmesh/v1/mesh_pb'
import type { HostRuntime } from '@/model'

/** A menu row holds this much of a pull request's title. */
const TITLE = 60

/**
 * "Start from": any ref typed, or one picked from the repo's open pull requests (a fork's too, whose head the host fetches as
 * `refs/pull/<n>/head`) and branches, which the host reads when the menu opens.
 */
export function StartFrom({ host, repo, value, set, ...field }: { host: HostRuntime; repo: string; value: string; set(v: string): void; id?: string; 'aria-describedby'?: string }) {
  const [project, setProject] = useState<Project>()
  const [error, setError] = useState('')
  const [reading, setReading] = useState(false)
  async function read() {
    setReading(true)
    setError('')
    try {
      setProject((await listProjects(host.client, repo)).projects[0])
    } catch (e) {
      setError(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
    } finally {
      setReading(false)
    }
  }
  const pick = (label: string, ref: string, hint?: string): MenuEntry => ({ label, hint, checked: value === ref, onSelect: () => set(ref) })
  const entries: MenuEntry[] = []
  if (project) {
    if (project.pullRequests.length > 0) entries.push({ heading: 'Pull requests' })
    for (const pr of project.pullRequests) {
      const title = pr.title.length > TITLE ? `${pr.title.slice(0, TITLE)}…` : pr.title
      const label = `#${pr.number} ${title}`
      entries.push(pr.headRef ? pick(label, pr.headRef, pr.crossRepository ? 'fork' : undefined) : { label, hint: 'its head could not be fetched', disabled: true, onSelect: () => {} })
    }
    if (project.branches.length > 0) entries.push({ heading: 'Branches' }, ...project.branches.map((b) => pick(b, b)))
  }
  if (reading) entries.push({ loading: 'Reading the pull requests' })
  else if (error) entries.push({ label: error, disabled: true, onSelect: () => {} })
  else if (entries.length === 0) entries.push({ label: 'No pull requests or branches', disabled: true, onSelect: () => {} })
  return (
    <div className="flex gap-2">
      <Input {...field} className="flex-1" value={value} onChange={(e) => set(e.target.value)} placeholder="origin/feature-x" spellCheck={false} />
      <ActionMenu
        align="end"
        entries={entries}
        onOpenChange={(open) => open && !reading && void read()}
        trigger={
          <Button type="button" size="icon" variant="secondary" className="size-8" aria-label="Pick a pull request or branch">
            <GitPullRequest />
          </Button>
        }
      />
    </div>
  )
}
