import { Plus } from 'lucide-react'
import { MarkdownField } from '@/components/ui/markdown-field'
import { useMemo, useState, type ReactElement } from 'react'
import { spawnAgent, startRun } from '@/actions'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogTrigger } from '@/components/ui/dialog'
import { Field } from '@/components/ui/label'
import { Input, Select } from '@/components/ui/input'
import { useHostState } from '@/context'
import { knownRepos } from '@/derive'
import { AgentRole, type Profile } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { vendorOfKind } from '@/vendor'
import { RunAutonomyFields, useRunAutonomy } from './run-autonomy'
import { VendorIcon } from './vendor-icon'

function message(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

/** StartRun: a run is a title; its agents come after. */
export function NewRunDialog({ host, label = 'New run', variant = 'secondary' }: { host: HostRuntime; label?: string; variant?: 'secondary' | 'outline' }) {
  const [open, setOpen] = useState(false)
  const [title, setTitle] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const autonomy = useRunAutonomy()
  async function submit(e: React.FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await startRun(host.client, title.trim(), autonomy.value())
      setOpen(false)
      setTitle('')
      autonomy.setLevel('inherit')
      autonomy.setAsk('')
    } catch (err) {
      setError(message(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger render={<Button size="sm" variant={variant} />}>
        <Plus /> {label}
      </DialogTrigger>
      <DialogContent title="New run" description="A run groups a lead agent and its workers across repos.">
        <form onSubmit={submit} className="flex flex-col gap-3">
          <Field label="Title">
            <Input autoFocus value={title} onChange={(e) => setTitle(e.target.value)} placeholder="What the run is for" />
          </Field>
          <RunAutonomyFields host={host} state={autonomy} />
          {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
          <Button type="submit" disabled={busy}>Start run</Button>
        </form>
      </DialogContent>
    </Dialog>
  )
}

const FALLBACK_TIERS = ['light', 'mid', 'strong', 'top']

/** The tiers a host defines for a CLI (`tiers.<cli>.<tier>.*` settings), or the usual four before they are loaded. */
export function tiersOf(settings: Record<string, unknown>, kind: string): string[] {
  const found = new Set<string>()
  for (const key of Object.keys(settings)) {
    const m = /^tiers\.([^.]+)\.([^.]+)\./.exec(key)
    if (m && m[1] === kind) found.add(m[2]!)
  }
  return found.size > 0 ? [...found] : FALLBACK_TIERS
}

/** What a spawn or switch sends for a profile: a plugin's is `<plugin>:<name>`, a user's its name. */
export function profileRefOf(p: Profile): string {
  return p.source.startsWith('plugin:') ? `${p.source.slice('plugin:'.length)}:${p.name}` : p.name
}

/** The host's own and plugins' profiles for a CLI: a built-in is in the tier list, and a shadowed or ambiguous
 * name would send a different profile than the one picked. */
export function profilesOf(profiles: Profile[], kind: string): Profile[] {
  return profiles.filter((p) => p.kind === kind && p.source !== 'tier' && !p.error && !p.shadowedBy)
}
