import { ChevronDown } from 'lucide-react'
import { useMemo, useState } from 'react'
import { switchAgent } from '@/actions'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { ActionMenu } from '@/components/ui/menu'
import { useApp, useHostState } from '@/context'
import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { familiesOf, modelChoices, modelLabel, pendingText, refusal, runsOn } from '@/models'
import { cn } from '@/lib/utils'
import { modelVendor } from '@/vendor'
import { ModelBadge } from './model-badge'
import { shownEffort, shownModel } from '../models'
import { modelMenuEntries, useModelsRead } from './model-menu'
import { VendorIcon } from './vendor-icon'

/** What a reopen under way will run on, short enough to sit in the chip ("→ Opus 5.5 · high"): the model and effort it will have, the old one's kept where the switch names none. */
function pendingLabel(agent: Agent): string {
  const r = agent.pendingReopen
  if (!r || (!r.model && !r.effort)) return pendingText(agent).replace(/ \(.*\)…$|…$/, '')
  const model = r.model || shownModel(agent)
  return `→ ${[model ? modelLabel(model) : `${agent.kind} default`, r.effort || shownEffort(agent)].filter(Boolean).join(' · ')}`
}

/**
 * The model and effort of the agent, by the composer, as claude.ai and Gemini put it: a chip with the provider's mark
 * that opens a cascading menu (`modelMenuEntries`: the provider, then its models; the effort). A pick is one `SwitchAgent`: the host reopens the same conversation (mid-turn it waits for
 * the agent to be idle, and the chip says what it will switch to). The host's refusal (already on it, at the quota
 * reserve) shows as a toast.
 */
export function ModelPicker({ host, agent, disabled }: { host: HostRuntime; agent: Agent; disabled?: boolean }) {
  const app = useApp()
  const settings = useHostState(host, (s) => s.settings)
  // The host's list is read the first time the chip is used, not for every composer drawn; the menu shows a skeleton
  // until it is here.
  const { listed, loading, load } = useModelsRead(host, agent.kind)
  // "Other model…": a model id the host's list doesn't have (or a host that listed none).
  const [other, setOther] = useState<string>()
  const models = useMemo(() => modelChoices(settings, agent.kind, familiesOf(listed, agent.kind)), [settings, agent.kind, listed])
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
    <ActionMenu
      side="top"
      entries={modelMenuEntries({
        kinds: [agent.kind],
        kind: agent.kind,
        model: agent.model,
        effort: agent.effort,
        modelsOf: () => models,
        loading,
        onModel: (_, model) => void pick({ model }),
        // The effort already chosen is not sent again.
        onEffort: (effort) => agent.effort !== effort && void pick({ effort }),
        onOther: () => setOther(''),
      })}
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
          className={cn('flex h-8 min-w-0 max-w-64 items-center gap-1 rounded-md px-1.5 text-xs whitespace-nowrap coarse:h-10 text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring data-popup-open:text-foreground disabled:pointer-events-none disabled:opacity-50', pending && 'text-state-needs')}
        >
          <span data-testid="model-chip" className="min-w-0">
            {pending ? (
              <span className="flex items-center gap-1">
                <VendorIcon kind={agent.kind} vendor={modelVendor(agent.kind, agent.pendingReopen?.model || agent.model)} />
                <span className="truncate text-state-needs">{pendingLabel(agent)}</span>
              </span>
            ) : (
              <ModelBadge kind={agent.kind} model={shownModel(agent)} effort={shownEffort(agent)} atis={agent.atis} />
            )}
          </span>
          <ChevronDown aria-hidden className="size-3 shrink-0" />
        </button>
      }
    />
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
