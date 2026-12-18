import { ChevronDown, FlaskConical } from 'lucide-react'
import { useState } from 'react'
import { switchAgent } from '@/actions'
import { accountName } from '@/accounts'
import { cliName } from '@/cli'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { ActionMenu } from '@/components/ui/menu'
import { useApp, useHostState } from '@/context'
import type { CliModels } from '@/gen/agentmesh/v1/mesh_pb'
import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { modelLabel, pendingText, refusal, runsOn } from '@/models'
import { cn } from '@/lib/utils'
import { modelVendor } from '@/vendor'
import { ModelBadge } from './model-badge'
import { shownEffort, shownModel } from '../models'
import { modelMenuEntries, useModelChoices } from './model-menu'
import { VendorIcon } from './vendor-icon'

/** What a reopen under way will run on, short enough to sit in the chip ("→ Opus 5.5 · high"): the model and effort it will have, the old one's kept where the switch names none. */
function pendingLabel(agent: Agent): string {
  const r = agent.pendingReopen
  if (!r || (!r.model && !r.effort)) return pendingText(agent).replace(/ \(.*\)…$|…$/, '')
  const model = r.model || shownModel(agent)
  return `→ ${[model ? modelLabel(model) : `${agent.kind} default`, r.effort || shownEffort(agent)].filter(Boolean).join(' · ')}`
}

/**
 * The model, effort and CLI of the agent, by the composer, as claude.ai and Gemini put it: a chip with the provider's mark
 * that opens the model changer (`modelMenuEntries`, fed by the host's `ListModelChoices`). A pick on its own CLI is one
 * `SwitchAgent`: the host reopens the same conversation (mid-turn it waits for the agent to be idle, and the chip says what
 * it will switch to). A pick on another CLI asks once, in the host's words, before the work moves: a worker's to a
 * successor there, a lead's to a new lead of the run. A mid-turn worker moves only by "Move now" (its turn stops). A CLI
 * the agent can't move to is greyed with the host's reason. The host's refusal shows as a toast.
 */
export function ModelPicker({ host, agent, disabled }: { host: HostRuntime; agent: Agent; disabled?: boolean }) {
  const app = useApp()
  const accounts = useHostState(host, (s) => s.accounts)
  // The host's choices are read the first time the chip is used, not for every composer drawn; the menu shows a
  // skeleton until they are here.
  const { clis, loading, load } = useModelChoices(host, { agent: agent.id }, agent.state)
  // "Other model…": a model id the host's list doesn't have.
  const [other, setOther] = useState<string>()
  // A pick on another CLI, waiting for the one confirmation.
  const [confirm, setConfirm] = useState<{ cli: CliModels; model: string }>()
  // The open tab follows a successor: the user does not sit on an agent that was just retired. Any other tab is left
  // where it is.
  const follow = (to?: Agent) => {
    if (!to?.id) return
    const s = app.store.getState()
    if (s.hostId !== host.info.id || s.agentId !== agent.id) return
    app.selectAgent(host.info.id, to.id)
    app.closeTab({ hostId: host.info.id, agentId: agent.id }, true)
  }
  const pick = async (to: { kind?: string; model?: string; effort?: string; account?: string; now?: boolean }) => {
    try {
      follow((await switchAgent(host.client, agent.id, to)).executor)
    } catch (e) {
      app.notify(refusal(e), 'error')
    }
  }
  // A model of the agent's own CLI reopens it in place; one of another CLI moves the work after the confirmation.
  const choose = (kind: string, model: string) => {
    const cli = clis.find((c) => c.kind === kind)
    if (kind !== agent.kind && cli) {
      setConfirm({ cli, model })
      return
    }
    void pick({ model })
  }
  const pending = pendingText(agent)
  return (
    <>
    <ActionMenu
      side="top"
      entries={modelMenuEntries({
        clis,
        loading,
        kind: agent.kind,
        model: shownModel(agent),
        effort: agent.effort,
        accounts,
        account: agent.account,
        onModel: choose,
        // The effort already chosen is not sent again.
        onEffort: (effort) => agent.effort !== effort && void pick({ effort }),
        onAccount: (account) => agent.account !== account && void pick({ account }),
        onOther: () => setOther(''),
      })}
      onOpenChange={(open) => {
        if (open) load()
      }}
      trigger={
        <button
          type="button"
          disabled={disabled}
          aria-label={`Model: ${runsOn(agent) || agent.kind}${agent.atis ? `, Running in a Claude A/B experiment (atis ${agent.atis})` : ''}`}
          title={pending || 'Change the model, effort or CLI'}
          onClick={load}
          onPointerEnter={load}
          className={cn('flex h-8 min-w-0 max-w-64 items-center gap-1 rounded-md px-1.5 text-xs whitespace-nowrap coarse:h-10 text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring data-popup-open:text-foreground disabled:pointer-events-none disabled:opacity-50', pending && 'text-state-needs')}
        >
          <span data-testid="model-chip" className="min-w-0">
            {pending ? (
              <span className="flex items-center gap-1">
                <VendorIcon kind={agent.kind} vendor={modelVendor(agent.kind, agent.pendingReopen?.model || agent.model)} />
                <span className="truncate text-state-needs">{pendingLabel(agent)}</span>
                {agent.atis && (
                  <span className="pointer-events-auto relative shrink-0" title={`Running in a Claude A/B experiment (atis ${agent.atis})`} role="img" aria-label={`Running in a Claude A/B experiment (atis ${agent.atis})`}>
                    <FlaskConical aria-hidden className="size-3.5 text-state-needs" />
                  </span>
                )}
              </span>
            ) : (
              <ModelBadge kind={agent.kind} model={shownModel(agent)} effort={shownEffort(agent)} atis={agent.atis} account={accountName(accounts, agent.kind, agent.account)} />
            )}
          </span>
          <ChevronDown aria-hidden className="size-3 shrink-0" />
        </button>
      }
    />
    {confirm && (
      <Dialog open onOpenChange={(o) => !o && setConfirm(undefined)}>
        <DialogContent title={`Move ${agent.name} to ${cliName(confirm.cli.kind)}`} description={confirm.cli.moveNote}>
          <div className="flex justify-end gap-2">
            <Button type="button" variant="ghost" onClick={() => setConfirm(undefined)}>Cancel</Button>
            <Button
              type="button"
              onClick={() => {
                const to = confirm
                setConfirm(undefined)
                // A worker moves on a named model: the default of the other CLI when none was picked.
                void pick({ kind: to.cli.kind, model: to.model || to.cli.default?.model || '', effort: !to.model ? to.cli.default?.effort : undefined, now: to.cli.busy || undefined })
              }}
            >
              {confirm.cli.busy ? 'Move now' : 'Move'}
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    )}
    {other !== undefined && (
      <Dialog open onOpenChange={(o) => !o && setOther(undefined)}>
        <DialogContent title="Other model" description={`A model id of ${cliName(agent.kind)} that the host's list doesn't show. The same conversation goes on, as with any pick.`}>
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
