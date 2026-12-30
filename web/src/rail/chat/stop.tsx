import { timestampMs } from '@bufbuild/protobuf/wkt'
import { Info } from 'lucide-react'
import { useState } from 'react'
import { promptAgent } from '@/actions'
import { cliName } from '@/cli'
import { ActionMenu } from '@/components/ui/menu'
import { VendorIcon } from '@/components/vendor-icon'
import { useApp, useHostState } from '@/context'
import { CliLogin, type AgentStop } from '@/gen/agentmesh/v1/mesh_pb'
import { AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { t, tr } from '@/lang'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { modelLabel, refusal, shownModel } from '@/models'
import { kindsOff, openSetup, productName, setupOf } from '@/setup'
import { ask } from '../ask'
import { Action } from '../parts/bits'
import { ModelMenu, useSwitch } from '../parts/chips'
import { go } from '../router'
import { shortTime } from '../words'

/** When it can answer again, in a sentence; empty when nothing says. */
function when(s: AgentStop | undefined): string {
  const time = s?.until ? shortTime(timestampMs(s.until)) : ''
  if (s?.goesOn) return !time ? t('It goes on by itself in a moment.') : s.untilGuess ? t('It goes on by itself, probably around {time}.', { time }) : t('It goes on by itself at {time}.', { time })
  if (!time) return ''
  return s?.untilGuess ? t('The limit probably ends around {time}.', { time }) : t('The limit ends at {time}.', { time })
}

/** Why the agent can't answer, where its answer would be, and what gets it going: at a usage limit, or after a failed turn. */
export function StopCard({ host, agent, readOnly }: { host: HostRuntime; agent: Agent; readOnly: boolean }) {
  const app = useApp()
  const s = useHostState(host, (st) => st.stops[agent.id])
  const daemon = useHostState(host, (st) => st.daemon)
  const off = useHostState(host, (st) => JSON.stringify(kindsOff(st.settings)))
  const move = useSwitch(host, agent)
  const [busy, setBusy] = useState(false)
  const limited = agent.state === AgentState.LIMITED
  if ((!limited && agent.state !== AgentState.ERROR) || agent.pendingReopen) return null
  const act = (run: () => Promise<unknown>) => {
    setBusy(true)
    void run().catch((e: unknown) => app.notify(refusal(e), 'error')).finally(() => setBusy(false))
  }
  // A host that doesn't say who must act: the card is all the user has to go by.
  const needs = s?.needsUser ?? true
  const goOn = () => promptAgent(host.client, agent.id, t('Continue where you stopped.'), false, true)
  const model = shownModel(agent)
  const local = limited && agent.model.startsWith('local/') // its own engine can't run it: no limit, and not the CLI's words
  const title = local ? t("{model} can't run now", { model: modelLabel(model) }) : limited ? t('{model} is at its limit', { model: model ? modelLabel(model) : cliName(agent.kind) }) : s?.signIn ? t('{cli} needs you to sign in again', { cli: cliName(agent.kind) }) : t('The last turn failed')
  const next = limited && s?.nextModel ? { kind: s.nextKind, model: s.nextModel, account: s.nextAccount || undefined, name: modelLabel(s.nextModel) } : undefined
  const none = limited && needs && !!s && (!next || !!s.nextAt)
  const missing = none ? (setupOf(daemon, JSON.parse(off) as string[])?.clis ?? []).filter((c) => !c.installed || c.login === CliLogin.OUT) : []
  const take = async (to: NonNullable<typeof next>) => {
    await move({ kind: to.kind === agent.kind ? undefined : to.kind, model: to.model, account: to.account })
    if (agent.plain) await goOn() // the host starts no turn in the user's own conversation
  }
  const takeNext = () => {
    if (!next) return
    if (next.kind === agent.kind) act(() => take(next))
    else ask({ title: t('Move to {cli}?', { cli: cliName(next.kind) }), text: tr(s!.nextNote), action: t('Move'), run: () => take(next) })
  }
  // The host moves it at its next pass: one quiet line, not a card for every model it goes through.
  if (limited && !local && s?.switching && next)
    return <p role="status" className="flex items-center gap-2 px-2 py-1 text-[13.5px] text-muted-foreground md:ml-[45px]"><Info aria-hidden className="size-4 shrink-0" />{t('{model} is at its limit. Another one takes over in a moment.', { model: model ? modelLabel(model) : cliName(agent.kind) })}</p>
  const detail = s?.detail || agent.stateDetail
  return (
    <article aria-label={title} className={cn('flex flex-col gap-3 rounded-[20px] p-4 md:ml-[45px] md:rounded-2xl', needs ? 'border-[1.5px] border-state-needs/60 bg-needbg' : 'bg-soft')}>
      <div role="status" className="flex flex-col gap-1.5">
        <h3 className={cn('text-[16px] font-bold', needs && 'text-needtx')}>{title}</h3>
        {detail && <p className="text-[14px] break-words text-muted-foreground">{local ? detail : t('{cli} says: {text}', { cli: cliName(agent.kind), text: detail })}</p>}
        {limited && !local && when(s) && <p className="text-[14.5px]">{when(s)}</p>}
        {local && s?.goesOn && <p className="text-[14.5px]">{t('It goes on by itself once it can.')}</p>}
        {none && <p className="text-[14.5px]">{next && s?.nextAt && !local ? t('No other model here has quota left. {model} is back first, at {time}.', { model: next.name, time: shortTime(timestampMs(s.nextAt)) }) : t('No other model here can take over now.')}</p>}
        {!limited && s && !needs && <p className="text-[14.5px]">{t('Its lead knows and deals with it.')}</p>}
      </div>
      {!readOnly && (
        <div className="flex flex-wrap gap-2">
          {next && !s?.nextAt && <Action fill={needs ? 'need' : 'soft'} disabled={busy} onClick={takeNext}>{next.kind === agent.kind ? t('Go on with {model}', { model: next.name }) : t('Go on with {model} on {cli}', { model: next.name, cli: cliName(next.kind) })}</Action>}
          {missing.length > 0 && (
            <ActionMenu
              side="top"
              entries={missing.map((c) => ({ label: productName(c.kind), hint: c.installed ? t('Sign in') : t('Install'), icon: <VendorIcon decorative kind={c.kind} className="size-4" />, onSelect: () => openSetup(app.api, host, c.kind, c.installed ? 'login' : 'install') }))}
              trigger={<Action fill="need">{t('Add a coding agent')}</Action>}
            />
          )}
          {limited && <ModelMenu host={host} agent={agent} trigger={<Action fill={next || missing.length > 0 || !needs ? 'soft' : 'need'}>{t('Pick another model')}</Action>} />}
          {!limited && s?.signIn && <Action fill="need" onClick={() => (agent.account ? go({ at: 'page', page: 'accounts' }) : openSetup(app.api, host, agent.kind, 'login'))}>{t('Sign in')}</Action>}
          {!limited && <Action fill={needs && !s?.signIn ? 'need' : 'soft'} disabled={busy} onClick={() => act(goOn)}>{t('Try again')}</Action>}
        </div>
      )}
    </article>
  )
}
