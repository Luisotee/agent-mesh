import { useState } from 'react'
import { setSetting } from '@/actions'
import { Button } from '@/components/ui/button'
import { Chip, Chips } from '@/components/ui/chip'
import { useHostState } from '@/context'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import { LocalEngineState, type LocalEngine } from '@/gen/agentmesh/v1/mesh_pb'
import type { HostRuntime } from '@/model'
import { engineStateLabel, hostLocalEngines } from '@/local-engines'
import { jsonOf } from '@/prefs'
import { cn } from '@/lib/utils'
import type { JsonValue } from '@bufbuild/protobuf'
import { VendorIcon } from './vendor-icon'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))

const asList = (v: unknown): string[] => (Array.isArray(v) ? v.filter((a): a is string => typeof a === 'string') : [])

/** A context window in words ("262k"). */
const contextWords = (n: bigint): string => (n >= 1000n ? `${n / 1000n}k` : String(n))

/**
 * The host's local engines (`local.engines`): each one's state, models and slots, an On switch (`local.off`: off stops
 * it now and keeps any pick from starting it, for a game that needs the GPU), and Add for a server found on the
 * machine that is not routed yet. Start and stop commands are set from the host (`mesh set`), not here.
 */
export function LocalEnginesPanel({ host }: { host: HostRuntime }) {
  const daemon = useHostState(host, (s) => s.daemon)
  const settings = useHostState(host, (s) => s.settings)
  const readOnly = daemon?.actor?.class === ActorClass.READ_ONLY_DEVICE
  const engines = hostLocalEngines(daemon) ?? []
  const added = engines.filter((e) => e.state !== LocalEngineState.FOUND)
  const found = engines.filter((e) => e.state === LocalEngineState.FOUND)
  const off = asList(jsonOf(settings['local.off']))
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  // One write at a time: each one reads the list it changes from this render.
  const run = async (name: string, f: () => Promise<unknown>) => {
    if (busy) return
    setBusy(name)
    setError('')
    try {
      await f()
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy('')
    }
  }
  const setOn = (name: string, on: boolean) =>
    run(name, () => setSetting(host.client, 'local.off', on ? off.filter((n) => n !== name) : [...off.filter((n) => n !== name), name]))
  const add = (e: LocalEngine) =>
    run(e.name, () => {
      const cur = jsonOf(settings['local.engines'])
      const all = cur && typeof cur === 'object' && !Array.isArray(cur) ? (cur as Record<string, JsonValue>) : {}
      return setSetting(host.client, 'local.engines', { ...all, [e.name]: { url: e.url } })
    })
  return (
    <section aria-label="Local engines" className="rounded-lg border bg-card">
      <h2 className="border-b px-4 py-2.5 text-[13px] font-semibold">
        Local engines <span className="font-normal text-muted-foreground">({added.length})</span>
      </h2>
      <p className="px-4 pt-2.5 text-xs text-muted-foreground">
        Model servers on this host. Their models run on OpenCode, Claude Code and Codex, and are started when a pick needs them. Turn one off to free the GPU: it stops now and nothing starts it until it is on again.
      </p>
      {error && <p role="alert" className="px-4 pt-2.5 text-xs text-destructive">{error}</p>}
      {added.length === 0 && found.length === 0 && <p className="px-4 py-2.5 text-xs text-muted-foreground">No engine is set up or found on this host.</p>}
      <ul className="mt-2.5 divide-y border-t">
        {added.map((e) => {
          const on = !off.includes(e.name)
          return (
            <li key={e.name} className="flex items-start gap-3 px-4 py-2.5" data-testid={`engine-${e.name}`}>
              <VendorIcon vendor="local" className="mt-0.5" decorative />
              <div className="min-w-0 flex-1 text-xs">
                <p className="text-[13px] font-medium">
                  {e.name} <span className={cn('font-normal', e.state === LocalEngineState.DOWN ? 'text-destructive' : 'text-muted-foreground')}>· {engineStateLabel(e)}</span>
                </p>
                <p className="truncate text-muted-foreground">{e.url}</p>
                {e.reason && e.state !== LocalEngineState.UP && <p className="text-muted-foreground">{e.reason}</p>}
                {e.keptFor && <p className="text-muted-foreground">Kept for {e.keptFor}: other runs use local engines after that run (<code>local.order</code>).</p>}
                <Chips className="mt-1">
                  {e.models.map((m) => (
                    <Chip key={m.id}>
                      {m.id}
                      {m.context > 0n && ` · ${contextWords(m.context)}`}
                      {m.images && ' · images'}
                    </Chip>
                  ))}
                  {e.slots > 0 && <Chip>{e.busy} of {e.slots} agents</Chip>}
                </Chips>
              </div>
              <label className="flex shrink-0 items-center gap-2 text-xs coarse:py-2">
                <input type="checkbox" aria-label={`${e.name} on`} checked={on} disabled={readOnly || !!busy} onChange={(ev) => void setOn(e.name, ev.target.checked)} /> On
              </label>
            </li>
          )
        })}
        {found.map((e) => (
          <li key={e.name} className="flex items-start gap-3 px-4 py-2.5" data-testid={`engine-found-${e.name}`}>
            <VendorIcon vendor="local" className="mt-0.5 opacity-50" decorative />
            <div className="min-w-0 flex-1 text-xs">
              <p className="text-[13px] font-medium">
                {e.name} <span className="font-normal text-muted-foreground">· {engineStateLabel(e)}</span>
              </p>
              <p className="truncate text-muted-foreground">{e.url}{e.models.length > 0 && ` · ${e.models.map((m) => m.id).join(', ')}`}</p>
            </div>
            {!readOnly && (
              <Button size="sm" variant="outline" disabled={!!busy} onClick={() => void add(e)}>
                Add
              </Button>
            )}
          </li>
        ))}
      </ul>
    </section>
  )
}
