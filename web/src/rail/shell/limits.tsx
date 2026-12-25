import { useMemo, useState } from 'react'
import { clearModelHold, getUsage } from '@/actions'
import { VendorIcon } from '@/components/vendor-icon'
import { Popover } from '@/components/ui/popover'
import type { HostRuntime } from '@/model'
import { cn } from '@/lib/utils'
import { usePolled } from '@/polled'
import { COLUMNS, gapAt, holdModel, holdText, holdsOf, quotaBars, quotaSections, quotaWorst, resetText, type HoldRow, type QuotaGap, type QuotaSection } from '@/usage'
import type { HostLists } from '../use'
import { en, t, tr } from '@/lang'

const used = (s: QuotaSection) => Math.round(quotaWorst(s.lines).used)
const tone = (n: number) => (n >= 100 ? 'text-destructive' : n >= 90 ? 'text-state-needs' : '')

/** How much of a limit is used, as a ring; around a vendor's mark in the title bar, on its own in the composer. */
export function Ring({ percent, size, width = 2.5, className, children }: { percent: number; size: number; width?: number; className?: string; children?: React.ReactNode }) {
  const r = (size - width) / 2
  return (
    <span className={cn('relative grid shrink-0 place-items-center', className)} style={{ width: size, height: size }}>
      <svg aria-hidden viewBox={`0 0 ${size} ${size}`} className="absolute inset-0 -rotate-90 fill-none">
        <circle cx={size / 2} cy={size / 2} r={r} strokeWidth={width} className="stroke-track" />
        <circle cx={size / 2} cy={size / 2} r={r} strokeWidth={width} stroke="currentColor" strokeLinecap="round" pathLength="100" strokeDasharray={`${Math.max(0, Math.min(100, percent))} 200`} />
      </svg>
      {children}
    </span>
  )
}

/** Each subscription's fullest limit as a ring, of every computer; a click lists all windows and what is held. */
export function Limits({ all, compact = false }: { all: HostLists[]; compact?: boolean }) {
  const hosts = all.filter((h) => h.up).map((h) => h.host)
  const { value, error } = usePolled(async () => Promise.all(hosts.map(async (host) => ({ host, usage: await getUsage(host.client) }))), hosts.map((h) => h.info.id).join(' '), 60_000, hosts.length > 0)
  // Several computers signed in to one subscription read the same limit: it shows once.
  const rows = useMemo(() => {
    const seen = new Map<string, QuotaSection>()
    for (const v of value ?? []) for (const s of quotaSections(v.usage).sections) if (!seen.has(s.name)) seen.set(s.name, s)
    return [...seen.values()]
  }, [value])
  const holds = useMemo(() => (value ?? []).flatMap((v) => holdsOf(v.usage).map((hold) => ({ host: v.host, hold }))), [value])
  if (rows.length === 0 && holds.length === 0) return null
  const shown = compact ? rows.slice(0, 3) : rows
  return (
    <Popover
      side="bottom"
      align="center"
      className="w-[min(30rem,calc(100vw-1.5rem))] rounded-2xl p-4"
      trigger={
        <button type="button" aria-label={t('Limits: {list}', { list: rows.map((s) => `${s.name} ${used(s)}%`).join(', ') })} className={cn('flex h-11 min-w-0 cursor-pointer items-center rounded-xl', compact ? 'gap-2 px-0.5' : 'gap-5 px-3 hover:bg-soft')}>
          {shown.map((s) => {
            const n = used(s)
            const line = quotaWorst(s.lines)
            return (
              <span key={s.name} className="flex min-w-0 items-center gap-2">
                <Ring percent={n} size={compact ? 32 : 30} className={tone(n) || `text-vendor-${s.vendor}`}>
                  <VendorIcon decorative vendor={s.vendor} className={compact ? 'size-3.5' : 'size-3'} />
                </Ring>
                {!compact && (
                  <span className="hidden min-w-0 flex-col text-left leading-tight lg:flex">
                    <span className="truncate text-[12.5px] font-bold">{s.name}</span>
                    <span className={cn('text-[11.5px] text-muted-foreground tabular-nums', tone(n))}>{COLUMNS[quotaBars(s.lines).findIndex((b) => b?.line === line)] ?? line.label} {n}%</span>
                  </span>
                )}
              </span>
            )
          })}
        </button>
      }
    >
      <LimitsTable rows={rows} holds={holds} />
      {error && <p role="alert" className="mt-2 text-xs text-destructive">{t("Couldn't read the newest numbers: {error}", { error })}</p>}
    </Popover>
  )
}

const HEADS = [en('5 hours'), en('Week'), en('Month')]

function LimitsTable({ rows, holds }: { rows: QuotaSection[]; holds: { host: HostRuntime; hold: HoldRow }[] }) {
  return (
    <div className="flex flex-col gap-3">
      <h2 className="text-[15px] font-bold">{t('Limits')}</h2>
      <table className="w-full text-[13px]">
        <thead>
          <tr className="text-left text-xs text-muted-foreground">
            <th className="font-medium"><span className="sr-only">{t('Subscription')}</span></th>
            {HEADS.map((name) => <th key={name} className="pb-1 pl-3 font-medium">{tr(name)}</th>)}
          </tr>
        </thead>
        <tbody>
          {rows.map((s) => (
            <tr key={s.name} className="align-top">
              <th className="py-1.5 pr-1 text-left font-semibold"><span className="flex items-center gap-2"><VendorIcon decorative vendor={s.vendor} />{s.name}</span></th>
              {HEADS.map((_, i) => {
                const bar = quotaBars(s.lines)[i]
                const n = bar ? Math.round(bar.line.used) : 0
                return (
                  <td key={i} className="py-1.5 pl-3">
                    {!bar ? <Gap {...gapAt(s, i)} /> : (
                      <span className="flex flex-col gap-1">
                        <span className={cn('font-semibold tabular-nums', tone(n))}>{n}%</span>
                        <span className="h-1 overflow-hidden rounded-full bg-track"><span className={cn('block h-full rounded-full bg-current', tone(n) || `text-vendor-${s.vendor}`)} style={{ width: `${Math.min(100, n)}%` }} /></span>
                        <span className="text-xs text-muted-foreground">{bar.line.resetsIn ? t('resets in {time}', { time: bar.line.resetsIn }) : resetText(bar.line.resetsAt)}</span>
                      </span>
                    )}
                  </td>
                )
              })}
            </tr>
          ))}
        </tbody>
      </table>
      {holds.length > 0 && (
        <section aria-label={t("Held at a limit")} className="flex flex-col gap-1.5 border-t pt-3">
          <h3 className="text-[13px] font-bold">{t('Held at a limit')}</h3>
          {holds.map((h) => <Hold key={`${h.host.info.id} ${h.hold.kind} ${h.hold.model}`} {...h} />)}
        </section>
      )}
    </div>
  )
}

/** Said, not left out: an empty cell would read as a figure that is missing. */
const Gap = ({ word, about }: QuotaGap) => <span title={about} className="text-xs text-muted-foreground">{word}</span>

function Hold({ host, hold }: { host: HostRuntime; hold: HoldRow }) {
  const [state, setState] = useState<'' | 'busy' | 'done' | string>('')
  if (state === 'done') return null
  return (
    <p className="flex items-center gap-2 text-[13px]">
      <span className="min-w-0 flex-1 truncate">{holdModel(hold)}</span>
      <span className="text-xs text-muted-foreground">{state && state !== 'busy' ? state : holdText(hold)}</span>
      <button
        type="button"
        disabled={state === 'busy'}
        className="h-7 cursor-pointer rounded-lg bg-soft px-2.5 text-xs font-semibold hover:bg-hover coarse:h-9"
        onClick={() => {
          setState('busy')
          clearModelHold(host.client, hold.kind, hold.model, hold.account).then(() => setState('done'), (e: unknown) => setState(e instanceof Error ? e.message : String(e)))
        }}
      >
        {t('Lift')}
      </button>
    </p>
  )
}
