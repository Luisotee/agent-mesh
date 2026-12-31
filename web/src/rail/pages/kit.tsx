import { ArrowLeft, Check, ChevronDown, Copy, Ellipsis, TriangleAlert, Unplug, type LucideIcon } from 'lucide-react'
import { useCallback, useEffect, useRef, useState, type ComponentProps, type ReactNode } from 'react'
import { create } from 'zustand'
import { ActionMenu, type MenuEntry } from '@/components/ui/menu'
import { Skeleton } from '@/components/ui/skeleton'
import { useApp, useAppState, useHostState } from '@/context'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import { cn } from '@/lib/utils'
import type { AppModel, HostRuntime } from '@/model'
import { refusal } from '@/models'
import { IconButton } from '../parts/bits'
import { leave } from '../router'
import { pageOf } from './list'
import { t, tr } from '@/lang'

/** What the pages share: the frame, groups of rows, small buttons and chips, and reading from a computer. As in the desktop app (`pages/kit.rs`). */

// ── the frame ──

/** The computer the app's own pages are about; the one last picked, else the first. */
const onHost = create<{ id?: string }>(() => ({}))
export function usePageHost(): HostRuntime {
  const hosts = useAppState((s) => s.hosts)
  const id = onHost((s) => s.id)
  return hosts.find((h) => h.info.id === id) ?? hosts[0]!
}

function HostPick() {
  const hosts = useAppState((s) => s.hosts)
  const at = usePageHost()
  if (hosts.length < 2) return null
  return (
    <MenuButton label={t("Computer")} entries={hosts.map((h) => ({ label: h.info.name, checked: h === at, onSelect: () => onHost.setState({ id: h.info.id }) }))} className="flex h-[34px] max-w-48 min-w-0 cursor-pointer items-center gap-1.5 rounded-[10px] bg-soft px-3 text-sm font-medium hover:bg-hover coarse:h-11">
      <span className="truncate">{at.info.name}</span><ChevronDown aria-hidden className="size-4 shrink-0 text-muted-foreground" />
    </MenuButton>
  )
}

/** A page: its icon, name and actions, then what it holds. `within` is the part of it that is open, which a phone shows alone. */
export function Page({ id, name, note, actions, within, hosts = false, children }: { id: string; name?: string; note?: ReactNode; actions?: ReactNode; within?: { name: string; up: () => void }; /** Of one computer: which is picked here. */ hosts?: boolean; children: ReactNode }) {
  const page = pageOf(id)!
  const Icon = page.icon
  return (
    <section aria-label={tr(page.name)} className="flex min-h-0 flex-1 flex-col">
      <header className="flex min-h-[66px] shrink-0 items-center gap-3 pt-4 pr-5 pb-2 pl-7 max-md:min-h-14 max-md:gap-1 max-md:px-1.5 max-md:py-1">
        <IconButton icon={ArrowLeft} label={t("Back")} size={24} className="md:hidden" onClick={() => (within ? within.up() : leave())} />
        <Icon aria-hidden className="size-6 shrink-0 text-muted-foreground max-md:hidden" />
        <div className="flex min-w-0 flex-1 flex-col">
          <h1 className="truncate text-[23px] leading-tight font-bold max-md:text-[19px]"><span className={cn(within && 'max-md:hidden')}>{name ?? tr(page.name)}</span>{within && <span className="md:hidden">{within.name}</span>}</h1>
          {note && <p className="truncate text-sm text-muted-foreground max-md:text-[13px]">{note}</p>}
        </div>
        <div className="flex shrink-0 items-center gap-1.5">{hosts && <HostPick />}{actions}</div>
      </header>
      {children}
    </section>
  )
}

/** A page's scrolling column. */
export const Column = ({ children, className }: { children: ReactNode; className?: string }) => (
  <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-7 pt-2 pb-7 max-md:px-4 max-md:pb-[max(1.75rem,env(safe-area-inset-bottom))]">
    <div className={cn('mx-auto flex w-full max-w-[980px] flex-col gap-[26px]', className)}>{children}</div>
  </div>
)

/** A list beside what is picked in it; a phone shows one of them. */
export const Beside = ({ list, open, children }: { list: ReactNode; open: boolean; children: ReactNode }) => (
  <div className="flex min-h-0 flex-1">
    <div className={cn('flex w-[248px] shrink-0 flex-col gap-4 overflow-y-auto overscroll-contain pt-2 pr-2.5 pb-5 pl-[18px] max-md:w-full max-md:px-3', open && 'max-md:hidden')}>{list}</div>
    <div className={cn('flex min-w-0 flex-1 flex-col md:border-l', !open && 'max-md:hidden')}>{children}</div>
  </div>
)

/** The entries of one kind in such a list, under its name. */
export const Entries = ({ name, children }: { name?: string; children: ReactNode }) => (
  <div className="flex flex-col gap-0.5">
    {name && <h2 className="px-2.5 pb-1 text-[13px] font-semibold text-muted-foreground">{name}</h2>}
    <ul className="contents">{children}</ul>
  </div>
)
export const Entry = ({ icon: Icon, name, note, on, href }: { icon: LucideIcon; name: string; note?: ReactNode; on: boolean; href: string }) => (
  <li>
    <a href={href} aria-current={on ? 'true' : undefined} className={cn('flex min-h-9 w-full items-center gap-2.5 rounded-[10px] px-2.5 py-1.5 text-[15px] max-md:min-h-12', on ? 'font-semibold md:bg-secondary max-md:font-normal' : 'hover:bg-soft')}>
      <Icon aria-hidden className={cn('size-[17px] shrink-0', on ? 'md:text-foreground' : '', 'text-muted-foreground')} />
      <span className="min-w-0 flex-1 truncate">{name}</span>
      {note !== undefined && <span className="shrink-0 text-[13px] font-normal text-muted-foreground tabular-nums">{note}</span>}
    </a>
  </li>
)
/** `titled`: a phone's header says the name already. */
export const DetailHead = ({ name, titled, children }: { name: string; titled?: boolean; children?: ReactNode }) => (
  <div className={cn('flex min-h-[34px] flex-wrap items-center gap-1.5', titled && 'max-md:justify-end')}>
    <h2 className={cn('min-w-0 flex-1 truncate text-[19px] font-bold', titled && 'max-md:sr-only')}>{name}</h2>
    {children}
  </div>
)

// ── groups and rows ──

/** Rows under a name, with what adds to them at the right. */
export function Section({ name, count, action, children, id }: { name?: string; count?: number | string; action?: ReactNode; children: ReactNode; id?: string }) {
  return (
    <section aria-label={name} id={id} className="flex flex-col gap-2.5">
      {(name || action) && (
        <div className="flex min-h-[34px] items-center gap-2">
          <h2 className="flex min-w-0 flex-1 items-baseline gap-2 text-[17px] font-bold"><span className="truncate">{name}</span>{count !== undefined && <span className="text-sm font-normal text-muted-foreground tabular-nums">{count}</span>}</h2>
          {action}
        </div>
      )}
      {children}
    </section>
  )
}
export const Group = ({ children, className }: { children: ReactNode; className?: string }) => <ul className={cn('flex flex-col divide-y overflow-hidden rounded-[14px] bg-card', className)}>{children}</ul>
export const Nothing = ({ children }: { children: ReactNode }) => <li className="px-4 py-3.5 text-[15px] text-muted-foreground">{children}</li>

/** A row's link or button whose `after` covers the row, so a click anywhere in it counts. */
const WHOLE = 'after:absolute after:inset-0'
/** One thing of a list: its icon, name, chips, lines about it, and what is done to it. */
export function Row({ icon: Icon, mark, name, open, chips, lines = [], wrong, actions, children, className, ...rest }: { icon?: LucideIcon; mark?: ReactNode; name: ReactNode; /** The row opens one thing: all of it is the link (an address) or the button. */ open?: string | (() => void); chips?: ReactNode; lines?: ReactNode[]; /** What is wrong with it. */ wrong?: string; actions?: ReactNode; children?: ReactNode } & Omit<ComponentProps<'li'>, 'name'>) {
  return (
    <li {...rest} className={cn('flex min-h-[58px] items-center gap-3.5 py-[11px] pr-3 pl-4', open && 'relative hover:bg-soft', className)}>
      <span className="grid w-[22px] shrink-0 place-items-center text-muted-foreground [&>svg]:size-5">{mark ?? (Icon && <Icon aria-hidden />)}</span>
      <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-3.5 gap-y-2">
        <div className={cn('flex min-w-0 grow flex-col gap-[3px]', actions ? 'basis-40' : 'basis-0')}>
          <div className="flex flex-wrap items-center gap-x-[7px] gap-y-1 text-[15px]"><span className="min-w-0 font-semibold break-words">{typeof open === 'string' ? <a href={open} target="_blank" rel="noreferrer" className={WHOLE}>{name}</a> : open ? <button type="button" onClick={open} className={cn(WHOLE, 'cursor-pointer')}>{name}</button> : name}</span>{chips}</div>
          {lines.filter(Boolean).map((l, i) => <div key={i} className="text-sm break-words text-muted-foreground">{l}</div>)}
          {wrong && <p title={wrong} className="line-clamp-3 text-sm text-needtx">{wrong}</p>}
          {children}
        </div>
        {actions && <div className="ml-auto flex max-w-full min-w-0 flex-wrap items-center justify-end gap-1.5">{actions}</div>}
      </div>
    </li>
  )
}
/** A fact on a line: its name, and the value with a way to copy it. */
export function Fact({ name, value, copy = true }: { name: string; value: string; copy?: boolean }) {
  return (
    <li className="flex min-h-11 items-center gap-3 py-1.5 pr-3 pl-4 text-[15px]">
      <span className="w-[130px] shrink-0 text-muted-foreground max-md:w-24">{name}</span>
      <span className="min-w-0 flex-1 break-words">{value || <span className="text-muted-foreground">{t('Not set')}</span>}</span>
      {copy && value && <CopyButton text={value} of={name.toLowerCase()} />}
    </li>
  )
}
/** Copies `text`: an icon beside what it copies, or with `word` a button that says so. */
export function CopyButton({ text, of, word }: { text: string; of: string; word?: string }) {
  const app = useApp()
  const [copied, setCopied] = useState(false)
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  const copy = () => void (navigator.clipboard?.writeText(text) ?? Promise.reject(new Error())).then(() => {
    setCopied(true)
    clearTimeout(timer.current)
    timer.current = setTimeout(() => setCopied(false), 1500)
  }, () => app.notify(t('This browser doesn’t let the page copy'), 'error'))
  if (word) return <Btn icon={copied ? Check : Copy} onClick={copy}>{copied ? t('Copied') : word}</Btn>
  return <IconButton icon={copied ? Check : Copy} label={copied ? t('Copied') : t('Copy the {what}', { what: of })} size={16} onClick={copy} />
}

/** A few words that say a state; `tone` when its colour does too. */
export const Tag = ({ tone, children, title }: { tone?: 'need' | 'done' | 'failed'; children: ReactNode; title?: string }) => (
  <span title={title} className={cn('inline-block max-w-full truncate rounded-[7px] bg-soft px-2 py-0.5 text-[12.5px] leading-[18px] font-normal', tone === 'need' ? 'text-needtx' : tone === 'done' ? 'text-state-done' : tone === 'failed' ? 'text-destructive' : 'text-muted-foreground')}>{children}</span>
)

/** A small button; `main` for the one thing a page or a form is there to do. */
export function Btn({ icon: Icon, main = false, danger = false, className, children, ...rest }: { icon?: LucideIcon; main?: boolean; danger?: boolean } & ComponentProps<'button'>) {
  return (
    <button type="button" {...rest} className={cn('inline-flex h-[34px] min-w-0 shrink-0 cursor-pointer items-center justify-center gap-[7px] rounded-[10px] px-[13px] text-[14.5px] font-medium whitespace-nowrap transition-colors disabled:cursor-default disabled:opacity-45 coarse:h-11', main ? 'bg-primary text-primary-foreground hover:bg-primary/90' : danger ? 'bg-destructive text-destructive-foreground' : 'bg-soft hover:bg-hover', className)}>
      {Icon && <Icon aria-hidden className="size-4 shrink-0" />}{children}
    </button>
  )
}
export const MenuButton = ({ label, entries, className, children, disabled }: { label: string; entries: MenuEntry[]; className?: string; children: ReactNode; disabled?: boolean }) => <ActionMenu align="end" entries={entries} trigger={<button type="button" aria-label={label} disabled={disabled} className={className}>{children}</button>} />
/** A button that opens a list to pick from; it shows what is picked. */
export const Pick = ({ label, value, entries, disabled }: { label: string; value: ReactNode; entries: MenuEntry[]; disabled?: boolean }) => <MenuButton label={label} disabled={disabled} entries={entries} className="inline-flex h-[34px] max-w-full min-w-0 cursor-pointer items-center gap-[7px] rounded-[10px] bg-soft px-[13px] text-[14.5px] font-medium hover:bg-hover disabled:cursor-default disabled:opacity-45 coarse:h-11"><span className="truncate">{value}</span><ChevronDown aria-hidden className="size-4 shrink-0 text-muted-foreground" /></MenuButton>
/** The "…" of a row, for what is done to it now and then. */
export const More = ({ of, entries }: { of: string; entries: MenuEntry[] }) => (entries.length > 0 ? <MenuButton label={t('More for {of}', { of })} entries={entries} className="grid size-[34px] shrink-0 cursor-pointer place-items-center rounded-[10px] text-muted-foreground hover:bg-soft hover:text-foreground coarse:size-11"><Ellipsis aria-hidden className="size-[17px]" /></MenuButton> : null)

/** A choice between a few things, all of them in view. */
export function Segments({ label, options, value, onPick, disabled }: { label: string; options: readonly (readonly [string, string])[]; value: string; onPick: (v: string) => void; disabled?: boolean }) {
  return (
    <div role="radiogroup" aria-label={label} className="inline-flex max-w-full flex-wrap gap-0.5 rounded-[11px] bg-soft p-[3px]">
      {options.map(([v, name]) => (
        <button key={v} type="button" role="radio" aria-checked={v === value} disabled={disabled} onClick={() => v !== value && onPick(v)} className={cn('cursor-pointer rounded-lg px-3 py-1 text-sm font-medium disabled:cursor-default disabled:opacity-50 coarse:min-h-10', v === value ? 'bg-primary text-primary-foreground' : 'hover:bg-soft')}>{name}</button>
      ))}
    </div>
  )
}

/** What the user approves, all of it as it is: a character that hides or reorders text shows as its code. */
export const exact = (text: string): string => text.replace(/[\p{Cc}\u00ad\u061c\u200b-\u200f\u2028-\u202e\u2060-\u206f\ufeff]/gu, (c) => (c === '\n' ? c : `\\u{${c.codePointAt(0)!.toString(16)}}`))
export const Exactly = ({ children }: { children: string }) => <pre className="w-full rounded-[10px] bg-background px-3 py-2.5 font-mono text-[13px] leading-[19px] break-words whitespace-pre-wrap">{exact(children)}</pre>

// ── states ──

export const RowsSkeleton = ({ rows = 3, label }: { rows?: number; label?: string }) => (
  <div role="status" aria-label={label ?? t('Loading')} className="flex flex-col divide-y overflow-hidden rounded-[14px] bg-card">
    {Array.from({ length: rows }, (_, i) => (
      <div key={i} className="flex min-h-[58px] items-center gap-3.5 px-4"><Skeleton className="size-5 rounded-md" /><div className="flex flex-1 flex-col gap-2"><Skeleton className="h-3 w-44 max-w-full rounded-md" /><Skeleton className="h-2.5 w-72 max-w-full rounded-md" /></div></div>
    ))}
  </div>
)
/** What went wrong, with a way to try again. */
export const Problem = ({ why, onRetry }: { why: string; onRetry?: () => void }) => (
  <div role="alert" className="flex items-center gap-3 rounded-[14px] bg-needbg px-4 py-2.5 text-[15px]">
    <TriangleAlert aria-hidden className="size-[18px] shrink-0 text-state-needs" />
    <p className="min-w-0 flex-1 break-words">{why}</p>
    {onRetry && <Btn onClick={onRetry}>{t('Try again')}</Btn>}
  </div>
)
/** Nothing to show: an icon and a few words, and what to do about it. */
export const Blank = ({ icon: Icon, children, action }: { icon: LucideIcon; children: ReactNode; action?: ReactNode }) => (
  <div className="flex flex-1 flex-col items-center justify-center gap-3 px-6 py-16 text-center">
    <Icon aria-hidden className="size-[34px] text-muted-foreground" />
    <p className="max-w-[420px] text-muted-foreground">{children}</p>
    {action}
  </div>
)
/** What a page shows in place of a computer's data: it is not reached yet, or can't be. Nothing when it can. */
export function useUnreached(host: HostRuntime): ReactNode {
  const conn = useHostState(host, (s) => s.conn)
  if (conn.kind === 'ready') return null
  if (conn.kind === 'connecting') return <Column><RowsSkeleton label={t('Connecting to {name}', { name: host.info.name })} /></Column>
  const why = conn.kind === 'reconnecting' ? conn.error : conn.message
  return <Blank icon={Unplug} action={<Btn onClick={() => host.connection.retryNow()}>{t('Try again')}</Btn>}>{t('Can’t reach {name}: {why}', { name: host.info.name, why })}</Blank>
}
/** This browser may look at the computer and change nothing. */
export const useReadOnly = (host: HostRuntime): boolean => useHostState(host, (s) => s.daemon?.actor?.class === ActorClass.READ_ONLY_DEVICE)

// ── reading and changing ──

/** What pages last read, for as long as the page runs: one visited again shows it at once, and reads it anew behind. */
const kept = new Map<string, unknown>() // lang:ok: type
// lang:ok: type
export interface Read<T> { value?: T; error: string; loading: boolean; again: () => void; set: (v: T) => void }
/** Reads from a computer when the page opens, when it is reached again, whenever `epoch` changes, and `every` so many milliseconds. */
export function useRead<T>(host: HostRuntime, what: string, call: () => Promise<T>, epoch: unknown = '', every = 0): Read<T> {
  const key = `${host.info.id}/${what}`
  const [, draw] = useState(0)
  const [error, setError] = useState('')
  const [loading, setLoading] = useState(true)
  const turn = useRef(0)
  const ask = useRef(call)
  ask.current = call
  const up = useHostState(host, (s) => s.conn.kind === 'ready')
  const set = useCallback((v: T) => {
    kept.set(key, v)
    draw((n) => n + 1)
  }, [key])
  const again = useCallback(() => {
    const mine = ++turn.current
    setLoading(true)
    ask.current().then(
      (v) => mine === turn.current && (setError(''), setLoading(false), set(v)),
      (e: unknown) => mine === turn.current && (setError(refusal(e)), setLoading(false)),
    )
  }, [set])
  useEffect(() => {
    if (!up) return
    again()
    const t = every > 0 ? setInterval(again, every) : undefined
    return () => {
      clearInterval(t)
      turn.current++
    }
  }, [up, again, epoch, every])
  return { value: kept.get(key) as T | undefined, error, loading, again, set }
}
/** Makes a change; a refusal shows as a notice. */
export function useAct(): { busy: boolean; act: (call: () => Promise<unknown>, done?: string) => void } {
  const app = useApp()
  const [busy, setBusy] = useState(false)
  return { busy, act: (call, done) => { setBusy(true); void tell(app, call, done).finally(() => setBusy(false)) } }
}
export const tell = (app: AppModel, call: () => Promise<unknown>, done?: string): Promise<void> => call().then(() => void (done && app.notify(done)), (e: unknown) => app.notify(refusal(e), 'error')) // lang:ok: type

/** How long ago, in words, for a time by the host's clock. */
export function ago(host: HostRuntime, ms: number): string {
  const m = Math.floor((Date.now() + host.store.getState().clockSkewMs - ms) / 60_000)
  return !ms ? '' : m < 1 ? t('now') : m < 60 ? t('{n} min ago', { n: m }) : m < 1440 ? t('{n} h ago', { n: Math.floor(m / 60) }) : t('{n} d ago', { n: Math.floor(m / 1440) })
}
