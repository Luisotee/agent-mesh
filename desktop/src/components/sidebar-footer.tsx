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
import { COLUMNS, holdsOf, quotaBars, quotaSections, resetText, type FooterBar, type QuotaLine, type QuotaSection, type QuotaTone } from '@/usage'
import { VendorIcon } from './vendor-icon'
import { AddHostDialog, HoldsDialog, RemoveHostDialog } from './host-dialogs'
import { ActivityBell } from './activity-list'
import { canSignInBrowser } from './browser-code'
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
  // A paired device (not read-only) of a host with a relay may sign a browser in by a code, on the same screen.
  const maySignIn = useHostState(host ?? hosts[0]!, (s) => !!host && canSignInBrowser(s))
  const [adding, setAdding] = useState(false)
  const [removing, setRemoving] = useState<HostRuntime>()
  const fixed = app.api.hosts.fixed
  // The page meshd serves has that one host: nothing to connect, only to sign out of (Remove). The hosted page signs in
  // to more through their relay (browserSignIn).
  const noAdd = fixed || (app.api.platform === 'web' && !app.api.browserSignIn)
  const many = hosts.length > 1
  // One way to each thing: the gear opens the settings; a new lead starts from a tab's
  // + or a project's menu. The Hosts menu is for the hosts themselves (and each one's settings when there are several).
  const hostEntries: MenuEntry[] = [
    ...(many ? hosts.map((h) => ({ label: `${h.info.name}: settings`, onSelect: () => { pickHost(app, h.info.id); app.openSettings(true) } })) : []),
    ...(noAdd ? [] : ([...(many ? ['separator' as const] : []), { label: 'Connect a host…', onSelect: () => setAdding(true) }] as MenuEntry[])),
    // Only the host's own device makes pairing links; a paired machine asks the setup assistant, which has the right to.
    mayPair
      ? { label: 'Pair a device', onSelect: () => app.openPairing(true), disabled: !ready }
      : { label: 'Pair a device with the assistant', onSelect: () => void app.openSetup((host ?? hosts[0]!).info.id), disabled: !ready },
    ...(!mayPair && maySignIn ? [{ label: 'Sign in a browser', onSelect: () => app.openPairing(true) }] : []),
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
      {!noAdd && <AddHostDialog open={adding} onOpenChange={setAdding} />}
      {removing && <RemoveHostDialog host={removing} open onOpenChange={(o) => !o && setRemoving(undefined)} />}
    </footer>
  )
}

/** "wsl, daemon 0.9.1, you are Desktop": which host the settings and pairing screens are of. */
function HostLine({ host }: { host: HostRuntime }) {
  const c = useHostState(host, (s) => s.conn)
  return (
    <span role="status" aria-label={`Host ${host.info.name}, ${c.kind}`}>
      {c.kind === 'ready' ? `${host.info.name}, daemon ${c.hello.version}${c.hello.actor?.name ? `, you are ${c.hello.actor.name}` : ''}` : `${host.info.name}, ${c.kind}`}
    </span>
  )
}

/** Makes a host the one the host screens are of; the open agent stays open when it is that host's. */
function pickHost(app: ReturnType<typeof useApp>, hostId: string) {
  if (app.store.getState().hostId !== hostId) app.selectHost(hostId)
}

const METER_TONE: Record<QuotaTone, MeterTone> = { ok: 'ok', ahead: 'warn', stop: 'over' }
const PCT_TONE: Record<QuotaTone, string> = { ok: 'text-muted-foreground', ahead: 'font-semibold text-state-needs', stop: 'font-semibold text-destructive' }

/** What a quota bar says in its tip: the window, how full, when it resets and where the host stops starting work. */
const lineTip = (l: QuotaLine) =>
  [
    `${l.title}: ${Math.round(l.used)}% used`,
    resetWords(l),
    l.reviewsOnly ? 'only PR reviews start on it now' : '',
    l.reserve < 100 ? `the host starts nothing new from ${l.reserve}%` : 'no reserve set',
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

/** One host's quota (`QuotaRows`), with rings in its place until the first reading, and the models it holds at a limit. */
function HostQuota({ host, many }: { host: HostRuntime; many: boolean }) {
  const up = useHostState(host, (s) => s.conn.kind === 'ready')
  // A lift reads again at once, without blanking the rings meanwhile.
  const [afterLift, setAfterLift] = useState('')
  const usage = usePolled(() => getUsage(host.client), host.info.id, 60_000, up, afterLift)
  const q = useMemo(() => (usage.value ? quotaSections(usage.value) : undefined), [usage.value])
  const holds = useMemo(() => (usage.value ? holdsOf(usage.value) : []), [usage.value])
  const [lifting, setLifting] = useState(false)
  // The first reading can take a while (agy's is read from its CLI): rings in its place, so the footer does not jump when it lands.
  if (!q && !usage.error) {
    return up ? (
      <div role="status" aria-label={`Reading the quota${many ? ` of ${host.info.name}` : ''}`} className="mb-1 flex items-center gap-1.5 px-1.5 py-1">
        <Skeleton className="size-3.5 shrink-0 rounded-full" />
        <Skeleton className="h-3 w-11 shrink-0" />
        <div className="grid min-w-0 flex-1 grid-cols-3 gap-x-2">
          {[0, 1, 2].map((i) => (
            <span key={i} className="flex items-center gap-1">
              <Skeleton className="size-5 shrink-0 rounded-full" />
              <Skeleton className="h-3 w-7" />
            </span>
          ))}
        </div>
      </div>
    ) : null
  }
  if (!q || q.sections.length === 0) return null
  return (
    <>
      <QuotaRows sections={q.sections} host={many ? host.info.name : undefined} />
      {holds.length > 0 && (
        <button type="button" onClick={() => setLifting(true)} className="mb-1 w-fit px-1.5 text-left text-xs text-state-needs hover:underline">
          {holds.length === 1 ? '1 model held at a limit' : `${holds.length} models held at a limit`} · lift…
        </button>
      )}
      <HoldsDialog host={host} holds={holds} open={lifting} onOpenChange={setLifting} onLifted={() => setAfterLift(String(Date.now()))} />
    </>
  )
}

/**
 * A row per provider in use: its mark and name, then a small ring and its percent in the column of each window length (five-hour,
 * weekly, and monthly when a provider has one), so every window is in sight and the same lengths line up. A ring keeps its size
 * where a bar took what the row left over. The red arc of a ring is the reserve, from where the host starts nothing new
 * (`quota_stop`, `quota_stop_weekly`); a window with no reserve has none.
 * Amber says the host sees the window running ahead of its pace, red that it is near the reserve. Every window, its reset and its
 * reserve are in the row's tip (and each ring's value text, for a screen reader).
 */
export function QuotaRows({ sections, host }: { sections: QuotaSection[]; /** Named when there are several hosts. */ host?: string }) {
  const rows = sections.map((s) => ({ s, bars: quotaBars(s.lines) }))
  const columns = rows.some((r) => r.bars[2]) ? 3 : 2
  const grid = `grid min-w-0 flex-1 gap-x-2 gap-y-1 ${columns === 3 ? 'grid-cols-3' : 'grid-cols-2'}`
  return (
    <div className="mb-1 flex w-full flex-col gap-1 px-1.5 py-1">
      {host && <span className="text-xs font-medium text-muted-foreground">{host}</span>}
      <div aria-hidden className="flex gap-1.5 text-xs text-muted-foreground">
        <span className="w-3.5 shrink-0" />
        <span className="w-11 shrink-0" />
        <div className={grid}>
          {COLUMNS.slice(0, columns).map((c) => <span key={c}>{c}</span>)}
        </div>
      </div>
      <ul aria-label="Quota" className="flex flex-col gap-1">
        {rows.map(({ s, bars }) => (
          <Tip key={s.name} side="right" label={<div className="flex flex-col gap-0.5">{s.lines.map((l) => <span key={l.title} className={l.minor ? 'text-muted-foreground' : undefined}>{lineTip(l)}</span>)}</div>}>
            <li className="flex items-center gap-1.5 text-xs">
              <VendorIcon vendor={s.vendor} decorative />
              <span className="w-11 shrink-0 truncate text-muted-foreground" title={s.name}>{s.name.replace(/^OpenCode (?=Go\b)/, '')}</span>
              <div className={grid}>
                {/* A provider with no window of a column's length starts at the first one, not on a line below empty cells. */}
                {(bars.slice(0, COLUMNS.length).some(Boolean) ? [...bars.slice(0, columns), ...bars.slice(COLUMNS.length)] : bars.slice(COLUMNS.length)).map((b, i) => (b ? <QuotaBarCell key={i} name={s.name} bar={b} column={i < columns ? COLUMNS[i] : undefined} /> : <span key={i} aria-hidden />))}
              </div>
            </li>
          </Tip>
        ))}
      </ul>
    </div>
  )
}

/** One window of a provider's row: a ring with the reserve arc and its percent, named when its column does not say what it is. */
function QuotaBarCell({ name, bar, column }: { name: string; bar: FooterBar; column?: string }) {
  const { line: l, tone } = bar
  return (
    <span className="flex min-w-0 items-center gap-1">
      {bar.label !== column && <span className="max-w-8 shrink-0 truncate text-muted-foreground">{bar.label}</span>}
      {/* The zone is the reserve (never the window's elapsed time): none for a window the host does not stop on. */}
      <Meter label={`${name} ${l.label}`} valueText={lineTip(l)} value={l.used} tone={METER_TONE[tone]} mark={l.reserve} />
      <span className={`min-w-7 shrink-0 tabular-nums ${PCT_TONE[tone]}`}>{Math.round(l.used)}%</span>
    </span>
  )
}
