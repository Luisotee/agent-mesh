import { useCallback, useRef, useState } from 'react'
import { checkModels } from '@/actions'
import { accountsOf, accountName } from '@/accounts'
import type { MenuEntry } from '@/components/ui/menu'
import { cliName } from '@/cli'
import type { Account } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { isLocalModel, type LocalChoice } from '@/local-engines'
import { EFFORTS, currentModel, effortLabel, familiesOf, modelLabel, providersOf } from '@/models'
import { VENDOR_NAME, modelVendor, vendorOfModel, type Vendor } from '@/vendor'
import { VendorIcon } from './vendor-icon'

type Listed = Parameters<typeof familiesOf>[0]

/**
 * The host's own model lists (`CheckModels`, one read for every CLI), read the first time a picker is used and not for every
 * composer drawn. `load` is safe to call on every hover, open and click: it asks once per `scope`, and again after a failed
 * read (the host may only have been busy). The answer of an earlier scope never fills the list of a later one.
 */
export function useModelsRead(host: HostRuntime, scope = '') {
  const [listed, setListed] = useState<Listed>([])
  const [loading, setLoading] = useState(false)
  const asked = useRef('')
  const load = useCallback(() => {
    const key = `${host.info.id}/${scope}`
    if (asked.current === key) return
    asked.current = key
    setLoading(true)
    checkModels(host.client).then(
      (r) => {
        if (asked.current !== key) return
        setListed(r.kinds)
        setLoading(false)
      },
      () => {
        if (asked.current !== key) return
        asked.current = ''
        setLoading(false)
      },
    )
  }, [host, scope])
  return { listed, loading, load }
}

export type ModelMenuInput = {
  /** The CLIs to choose between: more than one makes them the top level, each opening its models. */
  kinds: string[]
  /** What is chosen now (a live agent's own). */
  kind: string
  model: string
  effort: string
  /** A draft: the models and the effort may be left to the CLI ("Default"), and a model of another CLI changes the CLI too. */
  draft?: boolean
  /** Why a CLI cannot start here ("not installed on this host", "logged out on this host"), by kind: shown greyed with the reason, never hidden. */
  unavailable?: Readonly<Record<string, string>>
  /** The host's accounts: a CLI with more than one gets an Account submenu, which picks the one an agent runs on. */
  accounts?: Account[]
  /** The account chosen now ("" is the implicit default, the user's own login). */
  account?: string
  modelsOf(kind: string): string[]
  loading?: boolean
  /** What an unnamed model or effort on a CLI resolves to (a draft lead's `leads.chain` pick), so "Default" can name it. */
  defaultOf?(kind: string): { model: string; effort: string }
  /** A model chosen, with the CLI it belongs to; an empty model is the CLI's own. */
  onModel(kind: string, model: string): void
  onEffort(effort: string): void
  /** An account chosen for this CLI; "" is the implicit default. Given only when the account may be picked. */
  onAccount?(account: string): void
  /** "Other model…", for a model id the lists don't have. */
  onOther?(): void
  /**
   * The host's local engines (`localChoice`) and the CLI a pick of one of their models goes to: a "Local" entry after
   * the CLIs, greyed with the reason when no engine can serve. Their models leave the CLIs' own lists, so each is
   * offered once.
   */
  local?: LocalChoice & { kind: string }
}

const LOADING = { loading: 'Reading the models' } as const

/** The models of a CLI under the vendors that make them (a model of no known vendor goes under the CLI's own). */
function providerGroups(kind: string, model: string, models: string[]): Array<{ vendor: Vendor; models: string[] }> {
  const own = modelVendor(kind, '')
  return providersOf(kind, model, models)
    .map((vendor) => ({ vendor, models: models.filter((m) => vendorOfModel(m) === vendor || (vendorOfModel(m) === 'other' && vendor === own)) }))
    .filter((g) => g.models.length > 0)
}

/**
 * The cascading menu of the model chips (a draft's and a live agent's): the CLIs at the top, or when the CLI is fixed its
 * providers (its models, when it has one provider), each opening a second menu with the models, then an Effort submenu (none for Cursor) and,
 * for a live agent, "Other model…". Pure: the chips own the host calls, so a pick is one callback.
 */
export function modelMenuEntries(o: ModelMenuInput): MenuEntry[] {
  // The Account submenu appears only where there is a choice: the CLI's own login is always the first account.
  const own = o.accounts ? accountsOf(o.accounts, o.kind) : []
  const accountRow: MenuEntry[] =
    own.length > 1 && o.onAccount
      ? [
          {
            label: 'Account',
            hint: accountName(o.accounts ?? [], o.kind, o.account ?? '') || 'default',
            submenu: own.map((a): MenuEntry => ({
              label: a.id ? a.name : 'Default',
              hint: a.id ? (a.paid ? 'paid' : 'free') : 'your own login',
              checked: (o.account ?? '') === a.id,
              onSelect: () => o.onAccount?.(a.id),
            })),
          },
        ]
      : []
  // The chain's effort applies only with no model named: a named model skips the chain walk at spawn.
  const ownDefaultEffort = !o.model ? o.defaultOf?.(o.kind)?.effort : undefined
  // Cursor has no separate effort axis (its effort, where it has one, is in the model id), so its menu offers none.
  const effortRow: MenuEntry[] = o.kind === 'cursor' ? [] : [
    {
      label: 'Effort',
      hint: o.effort ? effortLabel(o.effort) : o.draft ? (ownDefaultEffort ? effortLabel(ownDefaultEffort) : 'Default') : undefined,
      submenu: [
        ...(o.draft
          ? [{ label: ownDefaultEffort ? effortLabel(ownDefaultEffort) : 'Default', hint: ownDefaultEffort ? 'default' : undefined, checked: !o.effort, onSelect: () => o.onEffort('') } as const]
          : []),
        ...EFFORTS.map((x): MenuEntry => ({ label: effortLabel(x), checked: o.effort === x, onSelect: () => o.onEffort(x) })),
      ],
    },
  ]
  const tailRest: MenuEntry[] = [
    ...effortRow,
    ...accountRow,
    ...(o.onOther ? [{ label: 'Other model…', onSelect: o.onOther } as const] : []),
  ]
  // The separator leads the tail only when something follows it: a Cursor draft with no account row would
  // otherwise end its menu on a dangling divider.
  const tail: MenuEntry[] = tailRest.length > 0 ? ['separator', ...tailRest] : []
  const modelRow = (k: string, m: string, current: string | undefined): MenuEntry => ({ label: modelLabel(m), checked: m === current, onSelect: () => o.onModel(k, m) })
  const defaultRow = (k: string): MenuEntry => {
    const def = o.defaultOf?.(k)
    return def?.model
      ? { label: modelLabel(def.model), hint: 'default', checked: k === o.kind && !o.model, onSelect: () => o.onModel(k, '') }
      : { label: 'Default', hint: 'the CLI\'s own', checked: k === o.kind && !o.model, onSelect: () => o.onModel(k, '') }
  }

  const modelsOf = (k: string) => (o.local ? o.modelsOf(k).filter((m) => !isLocalModel(m)) : o.modelsOf(k))
  const local = o.local
  const localRow: MenuEntry[] = local
    ? [
        {
          label: 'Local',
          icon: <VendorIcon vendor="local" decorative />,
          hint: local.why ?? (isLocalModel(o.model) ? modelLabel(o.model) : local.hint),
          disabled: !!local.why,
          submenu: local.models.map((m): MenuEntry => ({ label: modelLabel(m), checked: m === o.model, disabled: !!local.why, onSelect: () => o.onModel(local.kind, m) })),
        },
      ]
    : []

  if (o.kinds.length > 1) {
    const top = o.kinds.map((k): MenuEntry => {
      const here = k === o.kind
      const models = modelsOf(k)
      const current = here ? currentModel(o.model, models) : undefined
      const groups = providerGroups(k, '', models)
      const why = o.unavailable?.[k]
      const row = (e: MenuEntry): MenuEntry => (why && e !== 'separator' && !('heading' in e) && !('loading' in e) ? { ...e, disabled: true } : e)
      return {
        label: cliName(k),
        icon: <VendorIcon kind={k} vendor={here ? modelVendor(k, o.model) : undefined} decorative />,
        hint: why ?? (here ? modelLabel(o.model || o.defaultOf?.(k)?.model || '') : undefined),
        disabled: !!why,
        submenu: [
          row(defaultRow(k)),
          ...(groups.length > 1
            ? groups.flatMap((g): MenuEntry[] => [{ heading: VENDOR_NAME[g.vendor] }, ...g.models.map((m) => row(modelRow(k, m, current)))])
            : models.map((m) => row(modelRow(k, m, current)))),
          ...(o.loading ? [LOADING] : []),
        ],
      }
    })
    return [...top, ...localRow, ...tail]
  }

  const k = o.kinds[0] ?? o.kind
  const models = modelsOf(k)
  const current = currentModel(o.model, models)
  const groups = providerGroups(k, o.model, models)
  const top: MenuEntry[] =
    groups.length > 1
      ? groups.map((g): MenuEntry => ({
          label: VENDOR_NAME[g.vendor],
          icon: <VendorIcon kind={k} vendor={g.vendor} decorative />,
          hint: current && g.models.includes(current) ? modelLabel(current) : undefined,
          submenu: g.models.map((m) => modelRow(k, m, current)),
        }))
      : models.map((m) => modelRow(k, m, current))
  return [...(o.draft ? [defaultRow(k)] : []), ...top, ...localRow, ...(o.loading ? [LOADING] : []), ...tail]
}
