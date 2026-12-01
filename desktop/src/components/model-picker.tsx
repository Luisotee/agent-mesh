import { Check, ChevronDown } from 'lucide-react'
import { useMemo, useRef, useState } from 'react'
import { checkModels, switchAgent } from '@/actions'
import { Button } from '@/components/ui/button'
import { Chip } from '@/components/ui/chip'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { Popover } from '@/components/ui/popover'
import { SkeletonLines } from '@/components/ui/skeleton'
import { Segment, Segments } from '@/components/ui/toggle-group'
import { useApp, useHostState } from '@/context'
import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { EFFORTS, currentModel, familiesOf, modelChoices, modelLabel, pendingText, providersOf, refusal, runsOn } from '@/models'
import { cn } from '@/lib/utils'
import { VENDOR_NAME, modelVendor, vendorOfModel, type Vendor } from '@/vendor'
import { ModelBadge } from './model-badge'
import { VendorIcon } from './vendor-icon'

/** What a reopen under way will run on, short enough to sit in the chip ("→ opus"). */
const pendingLabel = (agent: Agent) => pendingText(agent).replace(/^Switching to /, '→ ').replace(/ \(.*\)…$|…$/, '')

/**
 * The choice of a model, top to bottom: the provider (a row of marks, only when the models come from more than one),
 * that provider's models, and the effort. Controlled and free of any host call, so a place that starts an agent can use
 * it as well as the chip of a live one: `onPick` is told what the person chose, one thing at a time.
 */
export function ModelChoice({ kind, model, effort, models, loading, onPick, onOther }: { kind: string; model: string; effort: string; models: string[]; loading?: boolean; onPick: (to: { model?: string; effort?: string }) => void; onOther?: () => void }) {
  const providers = useMemo(() => providersOf(kind, model, models), [kind, model, models])
  const [chosen, setChosen] = useState<Vendor>(() => modelVendor(kind, model))
  const provider = providers.includes(chosen) ? chosen : providers[0]!
  const shown = models.filter((m) => vendorOfModel(m) === provider || (vendorOfModel(m) === 'other' && provider === modelVendor(kind, '')))
  const current = currentModel(model, models)
  return (
    <div className="flex flex-col gap-2">
      {providers.length > 1 && (
        <Segments<Vendor> label="Provider" value={provider} onValueChange={setChosen}>
          {providers.map((v) => (
            <Segment<Vendor> key={v} value={v} aria-label={VENDOR_NAME[v]}>
              <VendorIcon vendor={v} className="size-3.5" />
              <span className="truncate">{VENDOR_NAME[v].replace(/^(Anthropic|Google|Alibaba) /, '')}</span>
            </Segment>
          ))}
        </Segments>
      )}
      <div role="radiogroup" aria-label="Model" className="flex max-h-56 flex-col overflow-y-auto">
        {loading && shown.length === 0 && <SkeletonLines lines={3} label="Reading the models" />}
        {shown.map((m) => {
          const on = m === current
          return (
            <button key={m} type="button" role="radio" aria-checked={on} title={m} onClick={() => onPick({ model: m })} className={cn('flex items-center gap-2 rounded-sm px-2 py-1.5 text-left outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring', on && 'font-medium')}>
              <span className="min-w-0 flex-1 truncate">{modelLabel(m)}</span>
              {on && <Check aria-hidden className="size-3.5 shrink-0" />}
            </button>
          )
        })}
        {onOther && (
          <button type="button" onClick={onOther} className="rounded-sm px-2 py-1.5 text-left text-muted-foreground outline-none hover:bg-accent hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring">
            Other model…
          </button>
        )}
      </div>
      <div className="flex flex-col gap-1">
        <span className="px-0.5 text-xs font-medium text-muted-foreground">Effort</span>
        <Segments<string> label="Effort" value={effort || undefined} onValueChange={(x) => onPick({ effort: x })}>
          {EFFORTS.map((x) => <Segment<string> key={x} value={x}>{x}</Segment>)}
        </Segments>
      </div>
    </div>
  )
}

/**
 * The model and effort of the agent, by the composer, as claude.ai and Gemini put it: a chip with the provider's mark
 * that opens `ModelChoice`. A pick is one `SwitchAgent`: the host reopens the same conversation (mid-turn it waits for
 * the agent to be idle, and the chip says what it will switch to). The host's refusal (already on it, at the quota
 * reserve) shows as a toast.
 */
export function ModelPicker({ host, agent, disabled }: { host: HostRuntime; agent: Agent; disabled?: boolean }) {
  const app = useApp()
  const settings = useHostState(host, (s) => s.settings)
  // The host's list is read the first time the chip is used, not for every composer drawn; the popover shows a skeleton
  // until it is here.
  const [families, setFamilies] = useState<string[]>([])
  const [loading, setLoading] = useState(false)
  const asked = useRef('')
  // "Other model…": a model id the host's list doesn't have (or a host that listed none).
  const [other, setOther] = useState<string>()
  const models = useMemo(() => modelChoices(settings, agent.kind, families), [settings, agent.kind, families])
  const load = () => {
    if (asked.current === `${host.info.id}/${agent.kind}`) return
    const key = `${host.info.id}/${agent.kind}`
    asked.current = key
    setLoading(true)
    checkModels(host.client).then(
      (r) => {
        // A later key's read owns the list now: its answer replaces this one's.
        if (asked.current !== key) return
        setFamilies(familiesOf(r.kinds, agent.kind))
        setLoading(false)
      },
      () => {
        if (asked.current !== key) return
        // Asked again at the next hover, open or click: the host may only have been busy.
        asked.current = ''
        setLoading(false)
      },
    )
  }
  const pick = async (to: { model?: string; effort?: string }) => {
    try {
      await switchAgent(host.client, agent.id, to)
    } catch (e) {
      app.notify(refusal(e), 'error')
    }
  }
  const pending = pendingText(agent)
  return (
    <>
    <Popover
      onOpenChange={(open) => {
        if (open) load()
      }}
      trigger={
        <button
          type="button"
          disabled={disabled}
          aria-label={`Model: ${runsOn(agent) || agent.kind}`}
          title={pending || 'Change the model or effort: the same conversation goes on'}
          onClick={load}
          onPointerEnter={load}
          className={cn('flex h-8 min-w-0 max-w-64 items-center gap-1 rounded-md px-1.5 text-xs text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring data-popup-open:text-foreground disabled:pointer-events-none disabled:opacity-50', pending && 'text-state-needs')}
        >
          <span data-testid="model-chip" className="min-w-0">
            {pending ? (
              <span className="flex items-center gap-1">
                <VendorIcon kind={agent.kind} vendor={modelVendor(agent.kind, agent.model)} />
                <Chip className="text-state-needs">{pendingLabel(agent)}</Chip>
              </span>
            ) : (
              <ModelBadge kind={agent.kind} model={agent.model} effort={agent.effort} />
            )}
          </span>
          <ChevronDown aria-hidden className="size-3 shrink-0" />
        </button>
      }
    >
      <ModelChoice kind={agent.kind} model={agent.model} effort={agent.effort} models={models} loading={loading} onPick={(to) => void pick(to)} onOther={() => setOther('')} />
    </Popover>
    {other !== undefined && (
      <Dialog open onOpenChange={(o) => !o && setOther(undefined)}>
        <DialogContent title="Other model" description={`A model id of ${agent.kind} that the host's list doesn't show. The same conversation goes on, as with any pick.`}>
          <form
            className="flex flex-col gap-3"
            onSubmit={(e) => {
              e.preventDefault()
              // The dialog is a portal inside the composer's form in the React tree: its submit must not send the draft.
              e.stopPropagation()
              const model = other.trim()
              if (!model) return
              setOther(undefined)
              void pick({ model })
            }}
          >
            <Field label="Model">
              <Input autoFocus value={other} onChange={(e) => setOther(e.target.value)} placeholder="claude-opus-5-5" spellCheck={false} />
            </Field>
            <div className="flex justify-end gap-2">
              <Button type="button" variant="ghost" onClick={() => setOther(undefined)}>Cancel</Button>
              <Button type="submit" disabled={!other.trim()}>Switch</Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>
    )}
    </>
  )
}
