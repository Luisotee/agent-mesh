import { useCallback, useRef, useState } from 'react'
import { listModelChoices, type ChoicesFor } from '@/actions'
import { accountsOf, accountName } from '@/accounts'
import type { MenuEntry } from '@/components/ui/menu'
import { cliName } from '@/cli'
import { ModelMove, type CliModels, type ModelChoice } from '@/gen/agentmesh/v1/mesh_pb'
import type { Account } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { EFFORTS, currentModel, effortLabel, modelLabel } from '@/models'
import { modelVendor } from '@/vendor'
import { VendorIcon } from './vendor-icon'
import { en, t } from '@/lang'

/**
 * What can be chosen, as the host says it (`ListModelChoices`: every CLI's models with their pools and efforts, what a
 * pick naming no model runs on, and the CLI moves the agent may make), read the first time a picker is used rather than
 * for every composer drawn. `load` is safe on every hover, open and click: it asks once per `key`, and again after a
 * failed read (the host may only have been busy). The answer of an earlier key never fills a later one's list. `stamp`
 * (a live agent's state) asks again once it changes: what the agent may move to depends on it (a mid-turn lead can't).
 */
export function useModelChoices(host: HostRuntime, which: ChoicesFor, stamp: unknown = '') {
  const [clis, setClis] = useState<CliModels[]>([])
  const [loading, setLoading] = useState(false)
  const asked = useRef('')
  const key = `${host.info.id}/${which.agent ?? ''}/${which.role ?? ''}/${which.repo ?? ''}/${String(stamp)}`
  const load = useCallback(() => {
    if (asked.current === key) return
    asked.current = key
    setLoading(true)
    listModelChoices(host.client, which).then(
      (r) => {
        if (asked.current !== key) return
        setClis(r.clis)
        setLoading(false)
      },
      () => {
        if (asked.current !== key) return
        asked.current = ''
        setLoading(false)
      },
    )
    // `which` is read through `key`, which names every field of it.
  }, [host, key])
  return { clis, loading, load }
}

/** A model's name in a menu: its label, and Copilot's `auto` as a word. */
export const choiceLabel = (id: string): string => (id === 'auto' ? t('Auto') : modelLabel(id))

/** "Opus 5.5 · high": what a pick naming no model runs on, or "Automatic" when the host can't say. */
export function defaultLine(c: CliModels | undefined): string {
  const d = c?.default
  if (!d?.model) return d?.effort ? t('Automatic · {effort}', { effort: effortLabel(d.effort) }) : t('Automatic')
  return [choiceLabel(d.model), d.effort && effortLabel(d.effort)].filter(Boolean).join(' · ')
}

/** The efforts a model takes on a CLI, as the host lists them; every level for a model it doesn't list. */
export function effortsOf(c: CliModels | undefined, model: string): readonly string[] {
  if (!c) return EFFORTS
  const id = model || c.default?.model || ''
  const listed = c.models.find((m) => m.id === id) ?? c.models.find((m) => m.id === currentModel(id, c.models.map((x) => x.id)))
  return listed ? listed.efforts : EFFORTS
}

/** The effort that stays with another model: the one there was where the model takes it, else none (the host picks). */
export const keptEffort = (c: CliModels | undefined, model: string, effort: string): string => (effort && effortsOf(c, model).includes(effort) ? effort : '')

export type ModelMenuInput = {
  /** The host's answer (`useModelChoices`); empty while it is read. */
  clis: CliModels[]
  loading?: boolean
  /** Only this CLI's models (a draft locked to its CLI): no CLI level. */
  only?: string
  /** What is chosen now: the CLI, and the model and effort ("" is the automatic pick, in a draft or an approval). */
  kind: string
  model: string
  effort: string
  /** A draft or an approval: an "Automatic" row (nothing named, the host picks at start) and a "Default" effort. */
  automatic?: boolean
  /** The host's accounts: a CLI with more than one gets an Account submenu, which picks the one an agent runs on. */
  accounts?: Account[]
  account?: string
  /** A model chosen, with its CLI; "" is the automatic pick. */
  onModel(kind: string, model: string): void
  onEffort(effort: string): void
  onAccount?(account: string): void
  /** "Other model…", for a model id the lists don't have. */
  onOther?(): void
  /** Installs a CLI or signs it in: its row does that instead of being greyed. `request` is the Operator's, for a host
   * that can't do it itself. */
  onOperator?(request: string, kind: string, step: 'install' | 'login'): void
}

const LOADING = { loading: en('Reading the models') } as const

/** Why a CLI can't be picked here: not installed or logged out, or a move this agent can't make. */
function cliRefusal(c: CliModels): string | undefined {
  return c.unavailable || (c.move === ModelMove.REFUSED ? c.moveNote : undefined)
}

/** What the Operator can do about a CLI that can't start anything (the words the host's reasons carry). */
function offAction(c: CliModels): { what: string; action: string; request: string; step: 'install' | 'login' } | undefined {
  const why = c.unavailable
  const name = cliName(c.kind)
  if (why.includes('not installed')) return { what: t('Not installed'), action: t('Install'), step: 'install', request: `Install ${name} on this computer.` } // lang:ok read by the agent
  if (why.includes('not logged in')) return { what: t('Not signed in'), action: t('Sign in'), step: 'login', request: `Log in ${name} on this computer.` } // lang:ok read by the agent
  return undefined
}

/** A model row's hint: why it can't be picked, what it is, that it is the default, or that the CLI doesn't list it now. */
function rowHint(c: CliModels, m: ModelChoice, listedAny: boolean): string | undefined {
  if (m.whyNot) return m.whyNot
  if (m.note) return m.note
  if (m.id === c.default?.model) return 'default'
  if (listedAny && !m.listed) return t('not listed now')
  return undefined
}

/**
 * The model changer's menu, one for every place a model, effort or CLI is chosen (a live agent, a draft, a plan's
 * approval): the CLIs (each greyed with the host's reason when it can't be picked), each opening its models under the
 * pool they draw from, then Effort (only the levels the chosen model takes), Account and "Other model…". Pure: the
 * callers own the host calls, so a pick is one callback.
 */
export function modelMenuEntries(o: ModelMenuInput): MenuEntry[] {
  const own = o.accounts ? accountsOf(o.accounts, o.kind) : []
  const accountRow: MenuEntry[] =
    own.length > 1 && o.onAccount
      ? [
          {
            label: t('Account'),
            hint: accountName(o.accounts ?? [], o.kind, o.account ?? '') || t('default'),
            submenu: own.map((a): MenuEntry => ({
              label: a.id ? a.name : t('Default'),
              hint: a.id ? (a.paid ? t('paid') : t('free')) : t('your own login'),
              checked: (o.account ?? '') === a.id,
              onSelect: () => o.onAccount?.(a.id),
            })),
          },
        ]
      : []
  const here = o.clis.find((c) => c.kind === o.kind)
  const efforts = effortsOf(here, o.model)
  // The effort of the automatic pick shows in its Default row; a named model's own default effort is the CLI's.
  const autoEffort = !o.model ? here?.default?.effort : undefined
  const effortRow: MenuEntry[] =
    efforts.length === 0
      ? []
      : [
          {
            label: t('Effort'),
            hint: o.effort ? effortLabel(o.effort) : o.automatic ? (autoEffort ? effortLabel(autoEffort) : t('Default')) : undefined,
            submenu: [
              ...(o.automatic ? [{ label: autoEffort ? t('Default · {effort}', { effort: effortLabel(autoEffort) }) : t('Default'), checked: !o.effort, onSelect: () => o.onEffort('') } as const] : []),
              ...efforts.map((x): MenuEntry => ({ label: effortLabel(x), checked: o.effort === x, onSelect: () => o.onEffort(x) })),
            ],
          },
        ]
  const tailRest: MenuEntry[] = [...effortRow, ...accountRow, ...(o.onOther ? [{ label: t('Other model…'), onSelect: o.onOther } as const] : [])]
  const tail: MenuEntry[] = tailRest.length > 0 ? ['separator', ...tailRest] : []

  // One CLI's models, under the pools they draw from (a single pool needs no heading).
  const modelsOf = (c: CliModels): MenuEntry[] => {
    const off = cliRefusal(c)
    const current = c.kind === o.kind && o.model ? currentModel(o.model, c.models.map((m) => m.id)) : undefined
    const listedAny = c.models.some((m) => m.listed)
    const row = (m: ModelChoice): MenuEntry => ({
      label: choiceLabel(m.id),
      icon: <VendorIcon kind={c.kind} vendor={modelVendor(c.kind, m.id)} decorative />,
      hint: rowHint(c, m, listedAny),
      disabled: !!off || !!m.whyNot,
      checked: m.id === current,
      onSelect: () => o.onModel(c.kind, m.id),
    })
    const pools = [...new Set(c.models.map((m) => m.pool))]
    const rows: MenuEntry[] =
      pools.length > 1 ? pools.flatMap((p): MenuEntry[] => [{ heading: p || cliName(c.kind) }, ...c.models.filter((m) => m.pool === p).map(row)]) : c.models.map(row)
    const auto: MenuEntry[] = o.automatic
      ? [{ label: t('Automatic · {line}', { line: defaultLine(c) }), hint: c.default?.source || undefined, disabled: !!off, checked: c.kind === o.kind && !o.model, onSelect: () => o.onModel(c.kind, '') }]
      : []
    return [...auto, ...rows]
  }

  const shown = o.only ? o.clis.filter((c) => c.kind === o.only) : o.clis
  if (shown.length === 0) return [o.loading ? LOADING : { loading: t('No CLI can start an agent here') }, ...tail]
  if (shown.length === 1) return [...modelsOf(shown[0]!), ...(o.loading ? [LOADING] : []), ...tail]
  // What can start here first, in the usual order.
  const top = [...shown].sort((a, b) => Number(!!a.unavailable) - Number(!!b.unavailable)).map((c): MenuEntry => {
    const mine = c.kind === o.kind
    const off = cliRefusal(c)
    const fix = o.onOperator && offAction(c)
    if (fix) {
      return { label: cliName(c.kind), icon: <VendorIcon kind={c.kind} decorative />, hint: `${fix.what} · ${fix.action}`, onSelect: () => o.onOperator!(fix.request, c.kind, fix.step) }
    }
    return {
      label: cliName(c.kind),
      icon: <VendorIcon kind={c.kind} vendor={mine ? modelVendor(c.kind, o.model) : undefined} decorative />,
      hint: off ?? (mine ? (o.model ? choiceLabel(o.model) : defaultLine(c)) : undefined),
      disabled: !!off,
      submenu: modelsOf(c),
    }
  })
  return [...top, ...(o.loading ? [LOADING] : []), ...tail]
}
