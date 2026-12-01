import { Trash2 } from 'lucide-react'
import { useEffect, useState } from 'react'
import { installPlugin, listPlugins, removePlugin } from '@/actions'
import { Button } from '@/components/ui/button'
import { Chip, Chips } from '@/components/ui/chip'
import { ConfirmDialog } from '@/components/ui/confirm'
import { Input } from '@/components/ui/input'
import { SkeletonLines } from '@/components/ui/skeleton'
import { Tip } from '@/components/ui/tooltip'
import { useHostState } from '@/context'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import type { Plugin } from '@/gen/agentmesh/v1/plugin_pb'
import type { HostRuntime } from '@/model'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))

/**
 * The host's plugins (the same as `mesh plugin`): what each adds, where an installed one came from and which commit it
 * is pinned to, an install from a folder or a git URL, and a remove for the installed ones (a built-in one stays).
 */
export function PluginsPanel({ host }: { host: HostRuntime }) {
  const readOnly = useHostState(host, (st) => st.daemon?.actor?.class === ActorClass.READ_ONLY_DEVICE)
  const [plugins, setPlugins] = useState<Plugin[]>()
  const [error, setError] = useState('')
  const [again, setAgain] = useState(0)
  const [source, setSource] = useState('')
  const [ref, setRef] = useState('')
  const [busy, setBusy] = useState(false)
  const [removing, setRemoving] = useState<Plugin>()
  useEffect(() => {
    let alive = true
    void (async () => {
      try {
        const res = await listPlugins(host.client)
        if (!alive) return
        setPlugins(res.plugins)
        setError('')
      } catch (e) {
        if (alive) setError(say(e))
      }
    })()
    return () => {
      alive = false
    }
  }, [host, again])
  async function install() {
    if (busy || !source.trim()) return
    setBusy(true)
    setError('')
    try {
      await installPlugin(host.client, source.trim(), ref.trim())
      setSource('')
      setRef('')
      setAgain((n) => n + 1)
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <section aria-label="Plugins" className="rounded-lg border bg-card">
      <h2 className="border-b px-4 py-2.5 text-[13px] font-semibold">
        Plugins {plugins && <span className="font-normal text-muted-foreground">({plugins.length})</span>}
      </h2>
      <p className="px-4 pt-2.5 text-xs text-muted-foreground">Skills and profiles the host loads into every agent it launches. {!readOnly && ' Install from a folder on the host or from a git URL.'}</p>
      {!readOnly && <form
        className="flex flex-wrap items-center gap-2 px-4 py-2.5"
        onSubmit={(e) => {
          e.preventDefault()
          void install()
        }}
      >
        <Input aria-label="Plugin source" className="min-w-64 flex-1" placeholder="A git URL or a folder path" value={source} onChange={(e) => setSource(e.target.value)} />
        <Input aria-label="Plugin ref" className="w-40" placeholder="Branch, tag or commit" value={ref} onChange={(e) => setRef(e.target.value)} />
        <Button type="submit" disabled={busy || !source.trim()}>Install</Button>
      </form>}
      {error && <p role="alert" className="px-4 pb-2.5 text-xs text-destructive">{error}</p>}
      {!plugins ? (
        !error && <div className="px-4 pb-3"><SkeletonLines label="Reading the plugins" lines={3} /></div>
      ) : (
        <ul className="divide-y border-t">
          {plugins.map((p) => (
            <li key={p.name} className="flex items-start gap-3 px-4 py-2.5" data-testid={`plugin-${p.name}`}>
              <div className="min-w-0 flex-1 text-xs">
                <p className="text-[13px] font-medium">{p.name}</p>
                {p.description && <p className="text-muted-foreground">{p.description}</p>}
                <Chips className="mt-1">
                  {p.builtin && <Chip>Built in</Chip>}
                  {p.skills.length > 0 && <Chip>{p.skills.length} {p.skills.length === 1 ? 'skill' : 'skills'}</Chip>}
                  {p.profiles.length > 0 && <Chip>{p.profiles.length} {p.profiles.length === 1 ? 'profile' : 'profiles'}</Chip>}
                  {p.source && <Chip>{p.source}</Chip>}
                  {p.commit && <Chip>{p.commit.slice(0, 7)}</Chip>}
                </Chips>
                {p.error && <p className="mt-1 text-destructive">Not loaded: {p.error}</p>}
                {p.warnings.map((w) => <p key={w} className="mt-1 text-state-needs">{w}</p>)}
              </div>
              {!p.builtin && !readOnly && (
                <Tip label="Remove the plugin">
                  <Button size="icon" variant="ghost" className="size-7" aria-label={`Remove ${p.name}`} onClick={() => setRemoving(p)}>
                    <Trash2 />
                  </Button>
                </Tip>
              )}
            </li>
          ))}
        </ul>
      )}
      <ConfirmDialog
        open={!!removing}
        onOpenChange={(o) => !o && setRemoving(undefined)}
        title={`Remove ${removing?.name ?? 'the plugin'}?`}
        description="Agents launched from now on won't have its skills and profiles."
        action="Remove"
        run={async () => {
          if (removing) await removePlugin(host.client, removing.name)
          setAgain((n) => n + 1)
        }}
      />
    </section>
  )
}
