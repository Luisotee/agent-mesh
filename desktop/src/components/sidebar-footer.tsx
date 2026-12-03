import { Server, Settings } from 'lucide-react'
import { useMemo, useState } from 'react'
import { getUsage } from '@/actions'
import { Button } from '@/components/ui/button'
import { ActionMenu, type MenuEntry } from '@/components/ui/menu'
import { Meter, type MeterTone } from '@/components/ui/meter'
import { Skeleton } from '@/components/ui/skeleton'
import { Tip } from '@/components/ui/tooltip'
import { useApp, useAppState, useHostState, useSelectedHost } from '@/context'
import { displayChord } from '@/keys'
import type { HostRuntime } from '@/model'
import { usePolled } from '@/polled'
import { useKeys } from '@/hooks'
import { quotaSections, quotaWorst, resetText, type QuotaLine } from '@/usage'
import { VendorIcon } from './vendor-icon'
import { AddHostDialog, RemoveHostDialog } from './host-dialogs'
import { ActivityBell } from './activity-list'
import { canPair, LOCAL_DEVICE } from './pair-panel'
import { RecordControl } from './record-control'

/** The sidebar's foot: the quota of each host as small meters, then Settings, the hosts and the + menu. */
export function SidebarFooter() {
  const app = useApp()
  const hosts = useAppState((s) => s.hosts)
  const host = useSelectedHost()
  const settingsOpen = useAppState((s) => s.settingsOpen)
  const keys = useKeys(hosts)
  const ready = useHostState(host ?? hosts[0]!, (s) => !!host && s.conn.kind === 'ready')
  // The host's own device, by its last hello: the label does not flip while the connection drops and comes back.
  const mayPair = useHostState(host ?? hosts[0]!, (s) => !!host && (canPair(host.store) || (s.conn.kind !== 'ready' && s.daemon?.actor?.id === LOCAL_DEVICE)))
  const [adding, setAdding] = useState(false)
  const [removing, setRemoving] = useState<HostRuntime>()
  const fixed = app.api.hosts.fixed
  const many = hosts.length > 1
  // One way to each thing: the gear opens the settings and the quota opens Usage and cost; a new lead starts from a tab's
  // + or a project's menu. The Hosts menu is for the hosts themselves (and each one's settings when there are several).
  const hostEntries: MenuEntry[] = [
    ...(many ? hosts.map((h) => ({ label: `${h.info.name}: settings`, onSelect: () => { pickHost(app, h.info.id); app.openSettings(true) } })) : []),
    ...(fixed ? [] : ([...(many ? ['separator' as const] : []), { label: 'Connect a host…', onSelect: () => setAdding(true) }] as MenuEntry[])),
    // Only the host's own device makes pairing links; a paired machine asks the setup assistant, which has the right to.
    mayPair
      ? { label: 'Pair a device', onSelect: () => app.openPairing(true), disabled: !ready }
      : { label: 'Pair a device with the assistant', onSelect: () => void app.openSetup((host ?? hosts[0]!).info.id), disabled: !ready },
    ...(fixed ? [] : (['separator', ...hosts.map((h) => ({ label: `Remove ${h.info.name}…`, onSelect: () => setRemoving(h), destructive: true }))] as MenuEntry[])),
  ]
  return (
    <footer className="border-t px-2 pt-2 pb-2.5">
      {hosts.map((h) => <HostQuota key={h.info.id} host={h} many={many} />)}
      <div className="mt-1 flex items-center gap-1">
        <Tip label={`Settings${host && many ? ` of ${host.info.name}` : ''} (${displayChord(keys.settings)})`}>
          <Button size="icon" variant={settingsOpen ? 'secondary' : 'ghost'} aria-label="Settings" aria-pressed={settingsOpen} disabled={!host} onClick={() => app.openSettings(!settingsOpen)}>
            <Settings />
          </Button>
        </Tip>
        {host && <ActivityBell host={host} />}
        <RecordControl />
        <ActionMenu side="top" entries={hostEntries} trigger={<Button size="icon" variant="ghost" aria-label="Hosts"><Server /></Button>} />
        <span className="min-w-0 flex-1 truncate px-1 text-xs text-muted-foreground">{host && <HostLine host={host} />}</span>
      </div>
      {!fixed && <AddHostDialog open={adding} onOpenChange={setAdding} />}
      {removing && <RemoveHostDialog host={removing} open onOpenChange={(o) => !o && setRemoving(undefined)} />}
    </footer>
  )
}

/** "wsl, daemon 0.9.1, you are Desktop": which host the settings, usage and pairing screens are of. */
function HostLine({ host }: { host: HostRuntime }) {
  const c = useHostState(host, (s) => s.conn)
  return (
    <span role="status" aria-label={`Host ${host.info.name}, ${c.kind}`}>
      {c.kind === 'ready' ? `${host.info.name}, daemon ${c.hello.version}${c.hello.actor?.name ? `, you are ${c.hello.actor.name}` : ''}` : `${host.info.name}, ${c.kind}`}
    </span>
  )
}

/** Opens a host's Usage and cost, or closes it when it is the one showing. */
function toggleUsage(app: ReturnType<typeof useApp>, hostId: string) {
  const st = app.store.getState()
  if (st.usageOpen && st.hostId === hostId) return app.openUsage(false)
  pickHost(app, hostId)
  app.openUsage(true)
}

/** Opens a host's Usage and cost (and makes it the host the screens are of). */
export function showUsage(app: ReturnType<typeof useApp>, hostId: string) {
  pickHost(app, hostId)
  app.openUsage(true)
}

/** Makes a host the one the host screens are of; the open agent stays open when it is that host's. */
function pickHost(app: ReturnType<typeof useApp>, hostId: string) {
  if (app.store.getState().hostId !== hostId) app.selectHost(hostId)
}

const toneOf = (r: QuotaLine): MeterTone => (r.used >= 100 ? 'over' : r.atReserve || r.reviewsOnly ? 'warn' : 'ok')

/** What a quota bar says in its tip: the window, how full, when it resets and where the host stops starting work. */
const lineTip = (l: QuotaLine) =>
  [
    `${l.title}: ${Math.round(l.used)}% used`,
    resetWords(l),
    l.reviewsOnly ? 'only PR reviews start on it now' : '',
    l.reserve < 100 ? `the host starts nothing new from ${l.reserve}%` : '',
    l.pace,
    l.worth ? `left: ${l.worth}` : '',
  ]
    .filter(Boolean)
    .join(', ')

/** When a window resets: a time as a span ("resets in 2 h"), agy's own text as it gave it ("resets in 1h" for a span, else "resets 12:00"). */
function resetWords(l: QuotaLine): string {
  if (l.resetsAt) return resetText(l.resetsAt)
  const t = l.resetsIn?.trim()
  if (!t) return ''
  const at = /^\d{4}-\d\d-\d\dT/.test(t) ? new Date(t) : undefined
  if (at && !Number.isNaN(at.getTime())) return resetText(at)
  return /^(\d+\s*[dhms][a-z]*\s*)+$/i.test(t) ? `resets in ${t}` : `resets ${t}`
}

/**
 * One host's quota, a row per provider: its mark and name, one bar for its fullest window with a line at the reserve, a thin bar under it for the 5h (or
 * the longer window when the 5h is the fullest), and the fullest window's percent. Every window, its reset and the reserve are in the row's tip (and the bar's value text, for a screen
 * reader). Green, amber from the reserve on, red when used up; a click opens Usage and cost.
 */
function HostQuota({ host, many }: { host: HostRuntime; many: boolean }) {
  const app = useApp()
  const up = useHostState(host, (s) => s.conn.kind === 'ready')
  const usage = usePolled(() => getUsage(host.client), host.info.id, 60_000, up)
  const q = useMemo(() => (usage.value ? quotaSections(usage.value) : undefined), [usage.value])
  // A host with no reading (no Claude account, no agy, a failed or slow read) still has its Usage and cost screen: the way in stays.
  // The first reading can take a while (agy's is read from its CLI): bars in its place, so the footer does not jump when it lands.
  if (!q && !usage.error) {
    return up ? (
      <div role="status" aria-label={`Reading the quota${many ? ` of ${host.info.name}` : ''}`} className="mb-1 flex flex-col gap-1.5 px-1.5 py-1">
        <Skeleton className="h-3 w-1/3" />
        <Skeleton className="h-1.5 w-full" />
      </div>
    ) : null
  }
  if (!q || q.sections.length === 0) {
    return (
      <Button type="button" size="sm" variant="ghost" className="mb-1 h-6 w-full justify-start px-1.5 text-xs text-muted-foreground" aria-label={`Quota${many ? ` of ${host.info.name}` : ''}: open usage and cost`} onClick={() => toggleUsage(app, host.info.id)}>
        Usage and cost
      </Button>
    )
  }
  return (
    <button
      type="button"
      aria-label={`Quota${many ? ` of ${host.info.name}` : ''}: open usage and cost`}
      onClick={() => toggleUsage(app, host.info.id)}
      className="mb-1 flex w-full flex-col gap-1 rounded-md px-1.5 py-1 text-left outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring"
    >
      {many && <span className="text-xs font-medium text-muted-foreground">{host.info.name}</span>}
      <ul aria-label="Quota" className="flex flex-col gap-1">
        {q.sections.map((s) => {
          const w = quotaWorst(s.lines)
          const tone = toneOf(w)
          // The short window (5h) as a thin second bar under the fullest one, so it shows without a second row; when the 5h is the fullest, the longest other window is the thin one.
          const rest = s.lines.filter((l) => l !== w && !l.minor)
          const side = rest.find((l) => l.label === '5h') ?? rest[0]
          return (
            <Tip key={s.name} side="right" label={<div className="flex flex-col gap-0.5">{s.lines.map((l) => <span key={l.title} className={l.minor ? 'text-muted-foreground' : undefined}>{lineTip(l)}</span>)}</div>}>
              <li className="grid grid-cols-[auto_5rem_minmax(0,1fr)_2.5rem] items-center gap-1.5 text-xs">
                <VendorIcon vendor={s.vendor} decorative />
                <span className="whitespace-nowrap text-muted-foreground">{s.name}</span>
                <div className="flex min-w-0 flex-col gap-0.5">
                  <Meter label={`${s.name} ${w.label}`} valueText={s.lines.map(lineTip).join('; ')} value={w.used} tone={tone} mark={w.reserve} />
                  {side && <Meter label={`${s.name} ${side.label}`} value={side.used} tone={toneOf(side)} mark={side.reserve} className="[&>*:first-child]:h-1" />}
                </div>
                <span className={tone === 'ok' ? 'text-right tabular-nums text-muted-foreground' : 'text-right font-semibold tabular-nums text-state-needs'}>{Math.round(w.used)}%</span>
              </li>
            </Tip>
          )
        })}
      </ul>
    </button>
  )
}
