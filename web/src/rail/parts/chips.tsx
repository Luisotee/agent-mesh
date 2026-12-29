import { Brain, ChevronDown, Flame, Gauge, Gem, Hourglass, Leaf, Scale, type LucideIcon } from 'lucide-react'
import { useEffect, useRef, useState, type ComponentProps, type ReactNode } from 'react'
import { setMode, setPace, switchAgent } from '@/actions'
import { cliName } from '@/cli'
import { ActionMenu } from '@/components/ui/menu'
import { effortsOf, keptEffort, modelMenuEntries, useModelChoices } from '@/components/model-menu'
import { VendorIcon } from '@/components/vendor-icon'
import { useApp, useHostState } from '@/context'
import type { CliModels } from '@/gen/agentmesh/v1/mesh_pb'
import { AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { effortLabel, modelLabel, pendingText, refusal, shownEffort, shownModel } from '@/models'
import { modelVendor } from '@/vendor'
import { en, t, tr } from '@/lang'
import { ask } from '../ask'
import { useAskOperator } from '../operator'
import { go } from '../router'

/**
 * A row of chips says what is chosen in words while they fit; in a narrower row (a side panel open, a phone, a long
 * language) the mode and pace keep their marks alone, then the effort too, so nothing is cut off.
 */
export function useFit() {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const row = ref.current
    if (!row) return
    const fit = () => {
      delete row.dataset.tight
      for (const tight of ['1', '2']) {
        if (row.scrollWidth <= row.clientWidth) return
        row.dataset.tight = tight
      }
    }
    const resized = new ResizeObserver(fit)
    resized.observe(row)
    const changed = new MutationObserver(fit)
    changed.observe(row, { childList: true, subtree: true, characterData: true })
    return () => (resized.disconnect(), changed.disconnect())
  }, [])
  return ref
}

/** One of the choices under a message box: its mark, what is chosen, and a menu of the others. */
export function Chip({ icon, children, label, bare = false, gives, className, ...rest }: { icon?: ReactNode; label: string; /** Only its mark, where there is no room. */ bare?: boolean; /** When its word leaves a row too narrow for all of them (`useFit`): first, or second. */ gives?: 1 | 2 } & Omit<ComponentProps<'button'>, 'aria-label'>) {
  return (
    <button type="button" aria-label={label} title={label} {...rest} className={cn('flex h-8 max-w-56 shrink-0 cursor-pointer items-center gap-1.5 rounded-[9px] px-2 text-[13.5px] font-medium whitespace-nowrap transition-colors hover:bg-soft disabled:pointer-events-none disabled:opacity-60 data-popup-open:bg-soft max-md:px-1.5 coarse:h-11 [&_svg]:shrink-0', className)}>
      {icon}
      {!bare && <span className={cn('truncate', gives === 1 && 'group-data-tight/chips:sr-only', gives === 2 && 'group-data-[tight=2]/chips:sr-only')}>{children}</span>}
      <ChevronDown aria-hidden className={cn('size-[13px] text-muted-foreground max-md:hidden', bare && 'hidden')} />
    </button>
  )
}

export const MODES: [string, string, LucideIcon][] = [['economy', en('Economy'), Leaf], ['balanced', en('Balanced'), Scale], ['quality', en('Quality'), Gem]]
export const PACES: [string, string, LucideIcon][] = [['patient', en('Patient'), Hourglass], ['normal', en('Normal'), Gauge], ['urgent', en('Urgent'), Flame]]

/** An older host's name for normal. */
export const normalizePace = (v: string) => (v === 'frugal' ? 'normal' : v)

/** The mode (which models its agents get) or the pace (how it spends the limits) of a lead. */
export function RuleChip({ of, value, onPick, disabled, bare, urgent }: { of: 'mode' | 'pace'; value: string; onPick: (v: string) => void; disabled?: boolean; bare?: boolean; urgent?: boolean }) {
  const list = of === 'mode' ? MODES : PACES
  const at = of === 'pace' ? normalizePace(value) : value
  const [, word, Icon] = list.find(([v]) => v === at) ?? list[1]!
  const name = tr(word)
  const label = of === 'mode'
    ? at === 'economy' && urgent ? t('Mode: Economy (Urgent uses Balanced models and 1 fast review)') : t('Mode: {name}', { name })
    : at === 'urgent' ? t('Pace: Urgent — fastest reliable models, 1 fast review, no waiting') : t('Pace: {name}', { name })
  return (
    <ActionMenu
      side="top"
      entries={[{ heading: of === 'mode' ? t('Mode') : t('Pace') }, ...list.map(([v, word, I]) => ({ label: tr(word), icon: <I aria-hidden className="size-4" />, checked: v === at, onSelect: () => onPick(v) }))]}
      trigger={<Chip label={label} bare={bare} gives={1} disabled={disabled} className={cn(of === 'mode' && at === 'economy' && urgent && 'text-muted-foreground')} icon={<Icon aria-hidden className="size-4 text-muted-foreground" />}>{name}</Chip>}
    />
  )
}

/** The mode and pace in force for a lead that is there: its own, its project's or the host's. */
export function RunRules({ host, runId, disabled }: { host: HostRuntime; runId: string; disabled?: boolean }) {
  const app = useApp()
  const run = useHostState(host, (s) => s.runs[runId])
  const [now, setNow] = useState({ mode: '', pace: '' })
  const own = `${run?.mode ?? ''} ${run?.pace ?? ''}`
  useEffect(() => {
    let live = true
    // With neither named it changes nothing and says what applies.
    setMode(host.client, { runId }).then((r) => live && setNow({ mode: r.mode, pace: r.pace }), () => {})
    return () => void (live = false)
  }, [host, runId, own])
  if (!now.mode) return null
  const pick = (of: 'mode' | 'pace') => (v: string) =>
    (of === 'mode' ? setMode : setPace)(host.client, { runId }, v).then((r) => setNow({ mode: r.mode, pace: r.pace }), (e: unknown) => app.notify(refusal(e), 'error'))
  const urgent = normalizePace(now.pace) === 'urgent'
  return (
    <>
      <RuleChip of="mode" value={now.mode} onPick={pick('mode')} disabled={disabled} urgent={urgent} />
      <span className="max-md:hidden"><RuleChip of="pace" value={now.pace} onPick={pick('pace')} disabled={disabled} /></span>
    </>
  )
}

export function EffortChip({ value, efforts, shown, onPick, onOpen, disabled }: { value: string; /** What the button says when nothing is picked. */ shown?: string; efforts: readonly string[]; onPick: (v: string) => void; onOpen?: () => void; disabled?: boolean }) {
  if (efforts.length === 0) return null
  const name = value ? effortLabel(value) : shown ? effortLabel(shown) : t('Default')
  return (
    <ActionMenu
      side="top"
      onOpenChange={(o) => o && onOpen?.()}
      entries={[{ heading: t('Effort') }, ...efforts.map((e) => ({ label: effortLabel(e), checked: e === (value || shown), onSelect: () => onPick(e) }))]}
      trigger={<Chip gives={2} label={t('Effort: {name}', { name })} disabled={disabled} onPointerEnter={onOpen} icon={<Brain aria-hidden className="size-4 text-muted-foreground" />}>{name}</Chip>}
    />
  )
}

/** Moves an agent to another model, effort, account or CLI, and follows the work to the agent that took it over. */
export function useSwitch(host: HostRuntime, agent: Agent) {
  const app = useApp()
  return async (to: Parameters<typeof switchAgent>[2]) => {
    const { executor } = await switchAgent(host.client, agent.id, to)
    // The work moved to another agent: its chat, not the one of an agent that just ended.
    if (executor?.id && executor.id !== agent.id && app.store.getState().agentId === agent.id) go({ at: 'agent', host: host.info.id, agent: executor.id })
  }
}

/** The menu of what an agent that is there runs on. A pick on its own CLI reopens the same conversation; another CLI asks first. */
export function ModelMenu({ host, agent, trigger, choices }: { host: HostRuntime; agent: Agent; trigger: React.ReactElement<Record<string, unknown>>; /** Read already by who shows it. */ choices?: ReturnType<typeof useModelChoices> }) {
  const app = useApp()
  const accounts = useHostState(host, (s) => s.accounts)
  const askOperator = useAskOperator(host)
  const own = useModelChoices(host, { agent: agent.id }, agent.state)
  const { clis, loading, load } = choices ?? own
  const pick = useSwitch(host, agent)
  const tried = (to: Parameters<typeof pick>[0]) => void pick(to).catch((e: unknown) => app.notify(refusal(e), 'error'))
  const move = (cli: CliModels, model: string) =>
    ask({
      title: t('Move to {cli}?', { cli: cliName(cli.kind) }),
      text: tr(cli.moveNote),
      action: cli.busy ? t('Move now') : t('Move'),
      run: () => pick({ kind: cli.kind, model: model || cli.default?.model || '', effort: (model ? keptEffort(cli, model, shownEffort(agent)) : cli.default?.effort) || undefined, now: cli.busy || undefined }),
    })
  return (
    <ActionMenu
      side="top"
      onOpenChange={(o) => o && load()}
      entries={modelMenuEntries({
        clis, loading, accounts, kind: agent.kind, model: shownModel(agent), effort: agent.effort, account: agent.account, onOperator: askOperator,
        onModel: (kind, m) => {
          const cli = clis.find((c) => c.kind === kind)
          if (cli && kind !== agent.kind) move(cli, m)
          else tried({ model: m, effort: keptEffort(cli, m, shownEffort(agent)) || undefined })
        },
        onEffort: (effort) => agent.effort !== effort && tried({ effort }),
        onAccount: (account) => agent.account !== account && tried({ account }),
        onOther: () => ask({ title: t('Other model'), text: t('A model id of {cli} that is not in the list.', { cli: cliName(agent.kind) }), action: t('Switch'), line: { label: t('Model id'), value: '' }, run: (m) => pick({ model: m }) }),
      })}
      trigger={trigger}
    />
  )
}

/** The model and effort of an agent that is there. */
export function AgentChips({ host, agent, disabled }: { host: HostRuntime; agent: Agent; disabled?: boolean }) {
  const app = useApp()
  const choices = useModelChoices(host, { agent: agent.id }, agent.state)
  const { clis, load } = choices
  const pick = useSwitch(host, agent)
  const model = shownModel(agent)
  const pending = pendingText(agent)
  const next = agent.pendingReopen?.model || model
  const efforts = effortsOf(clis.find((c) => c.kind === agent.kind), model)
  return (
    <>
      <ModelMenu
        host={host} agent={agent} choices={choices}
        trigger={
          <Chip label={pending || t('Model: {name}', { name: model ? modelLabel(model) : cliName(agent.kind) })} disabled={disabled} onPointerEnter={load} className={cn(pending && 'text-needtx')} icon={<VendorIcon decorative kind={agent.kind} vendor={modelVendor(agent.kind, next)} className="size-4" />}>
            {next ? <><span className="max-md:hidden">{modelLabel(next)}</span><span className="md:hidden">{modelLabel(next).split(' ')[0]}</span></> : cliName(agent.kind)}
          </Chip>
        }
      />
      <EffortChip value={agent.pendingReopen?.effort || agent.effort} shown={shownEffort(agent)} efforts={efforts} onOpen={load} onPick={(effort) => void pick({ effort }).catch((e: unknown) => app.notify(refusal(e), 'error'))} disabled={disabled || agent.state === AgentState.STARTING} />
    </>
  )
}
