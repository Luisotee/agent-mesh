import { ChevronDown, FlaskConical } from 'lucide-react'
import { useMemo, useState } from 'react'
import { switchAgent } from '@/actions'
import { accountName } from '@/accounts'
import { cliName, cliChoices, cliUnavailable } from '@/cli'
import { LOCAL_KINDS, hostLocalEngines, localChoice, localKindFor } from '@/local-engines'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { ActionMenu } from '@/components/ui/menu'
import { useApp, useHostState } from '@/context'
import { AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { isLead } from '@/derive'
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
 *
 * A run's lead may also move to another CLI: its menu lists every CLI here (one that cannot start is greyed with the
 * reason) and a pick on another one asks once before handing the run to a new lead there, which rebuilds from the run's
 * notes. When a switch names a successor (`executor`), the tab the user was on follows it and the retired agent's tab
 * closes.
 */
export function ModelPicker({ host, agent, disabled }: { host: HostRuntime; agent: Agent; disabled?: boolean }) {
  const app = useApp()
  const settings = useHostState(host, (s) => s.settings)
  const daemon = useHostState(host, (s) => s.daemon)
  const accounts = useHostState(host, (s) => s.accounts)
  // The host's list is read the first time the chip is used, not for every composer drawn; the menu shows a skeleton
  // until it is here.
  const { listed, loading, load } = useModelsRead(host, agent.kind)
  // "Other model…": a model id the host's list doesn't have (or a host that listed none).
  const [other, setOther] = useState<string>()
  // A pick on another CLI, waiting for the one confirmation ("the lead restarts on …").
  const [confirm, setConfirm] = useState<{ kind: string; model: string }>()
  // A lead may move to another CLI; a plain agent (a root of a run of its own, the user's own conversation) or a retired
  // predecessor may not.
  const root = isLead(agent) && agent.state !== AgentState.RETIRED
  const choices = useMemo(() => cliChoices(settings, daemon), [settings, daemon])
  const unavailable = useMemo(() => Object.fromEntries(choices.flatMap((c) => { const why = cliUnavailable(c); return why ? [[c.kind, why] as const] : [] })), [choices])
  // A lead's own CLI first, then every other the host knows (a missing one greyed, never hidden).
  const kinds = useMemo(() => (root ? [agent.kind, ...choices.map((c) => c.kind).filter((k) => k !== agent.kind)] : [agent.kind]), [root, agent.kind, choices])
  // A local model runs on OpenCode, Claude or Codex: an agent on one of them picks it in place, a lead on another CLI
  // hands the run over to one that can; any other agent is not offered it.
  const local = useMemo(() => localChoice(hostLocalEngines(daemon)), [daemon])
  const localKind = localKindFor(agent.kind, kinds, root ? unavailable : undefined)
  const canLocal = (LOCAL_KINDS as readonly string[]).includes(agent.kind) || root
  const modelsOf = (kind: string) => modelChoices(settings, kind, familiesOf(listed, kind))
  // The open tab follows a successor: the user does not sit on an agent that was just retired. Any other tab is left
  // where it is.
  const follow = (to?: Agent) => {
    if (!to?.id) return
    const s = app.store.getState()
    if (s.hostId !== host.info.id || s.agentId !== agent.id) return
    app.selectAgent(host.info.id, to.id)
    app.closeTab({ hostId: host.info.id, agentId: agent.id }, true)
  }
  const pick = async (to: { kind?: string; model?: string; effort?: string; account?: string }) => {
    try {
      follow((await switchAgent(host.client, agent.id, to)).executor)
    } catch (e) {
      app.notify(refusal(e), 'error')
    }
  }
  // A model of the agent's own CLI reopens it in place; one of another CLI (a lead's) hands the run over after the
  // confirmation.
  const choose = (kind: string, model: string) => {
    if (kind !== agent.kind) {
      setConfirm({ kind, model })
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
        kinds,
        kind: agent.kind,
        model: agent.model,
        effort: agent.effort,
        unavailable: root ? unavailable : undefined,
        accounts,
        account: agent.account,
        modelsOf,
        loading,
        onModel: choose,
        // The effort already chosen is not sent again.
        onEffort: (effort) => agent.effort !== effort && void pick({ effort }),
        onAccount: (account) => agent.account !== account && void pick({ account }),
        onOther: () => setOther(''),
        local: local && canLocal ? { ...local, kind: localKind } : undefined,
      })}
      onOpenChange={(open) => {
        if (open) load()
      }}
      trigger={
        <button
          type="button"
          disabled={disabled}
          aria-label={`Model: ${runsOn(agent) || agent.kind}${agent.atis ? `, Running in a Claude A/B experiment (atis ${agent.atis})` : ''}`}
          title={pending || (root ? 'Change the model or effort, or move the lead to another CLI' : 'Change the model or effort: the same conversation goes on')}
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
        <DialogContent title={`Move the lead to ${cliName(confirm.kind)}`} description={`The lead restarts on ${cliName(confirm.kind)} and rebuilds from the run's notes: workers, mail and notes carry over. Its conversation and any half-typed message stay behind.`}>
          <div className="flex justify-end gap-2">
            <Button type="button" variant="ghost" onClick={() => setConfirm(undefined)}>Cancel</Button>
            <Button
              type="button"
              onClick={() => {
                const to = confirm
                setConfirm(undefined)
                void pick({ kind: to.kind, model: to.model })
              }}
            >
              Switch
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    )}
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
