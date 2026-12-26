import { Dialog } from '@base-ui/react/dialog'
import { Popover } from '@base-ui/react/popover'
import { ArrowRight, Bell as BellIcon, Check, Settings } from 'lucide-react'
import { useCallback, useEffect, useRef, useState, useSyncExternalStore, type KeyboardEvent } from 'react'
import { create } from 'zustand'
import { readTranscript } from '@/actions'
import { TranscriptKind } from '@/gen/agentmesh/v1/chat_pb'
import { repoName } from '@/derive'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { news } from '@/store'
import { bellOf, readNotices, type Bell, type Line } from '../bell'
import { bellOpen, see } from '../cards'
import type { Project } from '../lists'
import { IconButton } from '../parts/bits'
import { go, href } from '../router'
import { useLists, type HostLists } from '../use'
import { FaceTile, projectOfRun } from './face'
import { everyProject } from './rail'
import { t } from '@/lang'

export { bellOpen }

/** How long a clear can be undone: the hosts are told after it. */
const UNDO = 6000

/** The rows just cleared, which their hosts are not told of yet. */
const cleared = create<{ rows: { host: HostRuntime; seqs: bigint[] }[] }>(() => ({ rows: [] }))
let telling: ReturnType<typeof setTimeout> | undefined // lang:ok: generic type
function tell() {
  clearTimeout(telling)
  const { rows } = cleared.getState()
  cleared.setState({ rows: [] })
  for (const { host, seqs } of rows) readNotices(host, seqs)
}
function clear(all: HostLists[], lines: Line[]) {
  const rows = lines.flatMap((l) => {
    const host = all.find((h) => h.host.info.id === l.host)?.host
    return host ? [{ host, seqs: l.seqs }] : []
  })
  if (rows.length === 0) return
  cleared.setState((s) => ({ rows: [...s.rows, ...rows] }))
  clearTimeout(telling)
  telling = setTimeout(tell, UNDO)
}
function undo() {
  clearTimeout(telling)
  cleared.setState({ rows: [] })
}
// A page that goes tells what it was still holding back.
if (typeof window !== 'undefined') window.addEventListener('pagehide', tell)

const clearedSet = (rows: { host: HostRuntime; seqs: bigint[] }[]) => new Set(rows.flatMap((r) => r.seqs.map((q) => `${r.host.info.id}/${q}`)))

/** How many wait, and how many have news. The lists carry neither notices nor read marks, so it follows those itself. */
function useBadge(all: HostLists[]): { waiting: number; fresh: number } {
  useSyncExternalStore(
    useCallback((f: () => void) => {
      const offs = all.map(({ host }) => host.store.subscribe(f))
      return () => offs.forEach((off) => off())
    }, [all]),
    () => all.map(({ host }) => news(host.store.getState()).map((i) => i.seq).join()).join('|'),
  )
  const rows = cleared((s) => s.rows)
  const b = bellOf(all, clearedSet(rows))
  return { waiting: b.waiting.length, fresh: b.fresh.length }
}

/** The last answer of agents whose "answered" notice says nothing of its own, by agent, with the notice it is of. */
const answers = create<Record<string, { seq: bigint; text: string }>>(() => ({})) // lang:ok: generic type
function readAnswers(all: HostLists[], b: Bell) {
  const seen = new Set<string>() // lang:ok: generic type
  for (const l of b.fresh) {
    const key = `${l.host}/${l.agent}`
    if (l.kind !== 'answered' || l.body || !l.agent || seen.has(key)) continue
    seen.add(key)
    if ((answers.getState()[key]?.seq ?? -1n) >= l.seq) continue
    const host = all.find((h) => h.host.info.id === l.host)?.host
    if (!host) continue
    answers.setState({ [key]: { seq: l.seq, text: '' } })
    readTranscript(host.client, l.agent, 0n, true, 65_536).then((r) => {
      const last = r.entries.findLast((e) => e.kind === TranscriptKind.ASSISTANT && !e.summary)
      if (last) answers.setState({ [key]: { seq: l.seq, text: last.text.split('\n').map((x) => x.trim()).find(Boolean) ?? '' } })
    }, () => {})
  }
}

export function BellButton({ all, phone }: { all: HostLists[]; phone?: boolean }) {
  const open = bellOpen((s) => s.open)
  const { waiting, fresh } = useBadge(all)
  const set = (o: boolean) => bellOpen.setState({ open: o })
  const label = waiting > 0 ? t('Notifications, {count} waiting for you', { count: waiting }) : fresh > 0 ? t('Notifications, something new') : t('Notifications')
  // The rail's own marks: a yellow number for what needs the user, else a white dot for news.
  const button = (
    <IconButton icon={BellIcon} label={label} size={phone ? 21 : 18} on={open || undefined}>
      {waiting > 0 && <span className="absolute top-0 right-0 grid h-4 min-w-4 place-items-center rounded-full bg-state-needs px-[3px] text-[10.5px] leading-none font-extrabold text-onneed coarse:top-1 coarse:right-1">{waiting > 99 ? '99+' : waiting}</span>}
      {waiting === 0 && fresh > 0 && <span className="absolute top-1.5 right-1.5 size-2 rounded-full bg-foreground coarse:top-2.5 coarse:right-2.5" />}
    </IconButton>
  )
  if (phone)
    return (
      <Dialog.Root open={open} onOpenChange={set}>
        <Dialog.Trigger render={button} />
        <Dialog.Portal>
          <Dialog.Backdrop className="fixed inset-0 z-40 bg-black/60 transition-opacity duration-200 data-ending-style:opacity-0 data-starting-style:opacity-0 motion-reduce:transition-none" />
          <Dialog.Popup className="fixed inset-x-0 bottom-0 z-50 flex max-h-[82dvh] min-h-60 flex-col rounded-t-3xl bg-popover px-2.5 pt-3 pb-[max(0.75rem,env(safe-area-inset-bottom))] outline-none transition-transform duration-250 ease-drawer data-ending-style:translate-y-full data-starting-style:translate-y-full motion-reduce:transition-none">
            <Panel close={() => set(false)} title={<Dialog.Title className="text-lg font-bold">{t('Notifications')}</Dialog.Title>} />
          </Dialog.Popup>
        </Dialog.Portal>
      </Dialog.Root>
    )
  return (
    <Popover.Root open={open} onOpenChange={set}>
      <Popover.Trigger render={button} />
      <Popover.Portal>
        <Popover.Positioner side="bottom" align="end" sideOffset={8} className="z-50">
          <Popover.Popup className="flex max-h-[70dvh] w-[360px] origin-(--transform-origin) flex-col rounded-2xl border bg-popover p-2 shadow-2xl shadow-black/40 outline-none transition-[scale,opacity] duration-150 ease-out data-ending-style:scale-[0.98] data-ending-style:opacity-0 data-starting-style:scale-[0.98] data-starting-style:opacity-0 motion-reduce:transition-none">
            <Panel close={() => set(false)} title={<Popover.Title className="text-[14.5px] font-bold">{t('Notifications')}</Popover.Title>} />
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}

/** Looking reads nothing: a row goes when it is opened or cleared. */
function Panel({ close, title }: { close: () => void; title: React.ReactNode }) {
  const all = useLists()
  const rows = cleared((s) => s.rows)
  const bell = bellOf(all, clearedSet(rows))
  const said = answers()
  const list = useRef<HTMLDivElement>(null)
  // The rows with nowhere to go that were clicked: they show whole, and are read as the panel closes.
  const [unfolded, setUnfolded] = useState<Line[]>([])
  const atClose = useRef({ all, unfolded })
  atClose.current = { all, unfolded }
  useEffect(() => () => {
    clear(atClose.current.all, atClose.current.unfolded)
    tell()
  }, [])
  // What waits carries its notice's number, so one that came before the app was opened is seen too.
  const asked = all.map(({ host }) => host.store.getState().waiting.filter((w) => w.forUser).map((w) => w.noticeSeq))
  const seen = [...[...bell.waiting, ...bell.fresh].map((l) => `${l.key}.${l.seqs.join()}`), ...all.map(({ host }, i) => `${host.info.id}:${asked[i]!.join()}`)].join()
  useEffect(() => {
    readAnswers(all, bell)
    // What is in view here was seen: the phone's notification of it goes.
    all.forEach(({ host }, i) => see(host, [...asked[i]!, ...bell.fresh.filter((l) => l.host === host.info.id).flatMap((l) => l.seqs)]))
  }, [seen])
  const projects = everyProject(all)
  const keys = (e: KeyboardEvent) => {
    if (e.key === 'Delete' && e.shiftKey) return clear(all, bell.fresh)
    const stops = [...(list.current?.querySelectorAll<HTMLElement>('[data-row]') ?? [])]
    const at = stops.indexOf(document.activeElement as HTMLElement)
    if (e.key === 'Delete') {
      const line = bell.fresh.find((l) => l.key === stops[at]?.dataset.row)
      if (!line) return
      // The keys stay in the list, at the row that takes its place.
      ;(stops[at + 1] ?? stops[at - 1])?.focus()
      return clear(all, [line])
    }
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return
    e.preventDefault()
    stops[Math.min(stops.length - 1, Math.max(0, at + (e.key === 'ArrowDown' ? 1 : -1)))]?.focus()
  }
  const parts: ['waiting' | 'new', string, Line[], string][] = [['waiting', t('Waiting for you'), bell.waiting, 'text-needtx'], ['new', t('New'), bell.fresh, '']]
  const first = bell.waiting[0]
  const openRow = (l: Line) => {
    const host = all.find((h) => h.host.info.id === l.host)?.host
    // Opening it reads all the row stands for.
    if (host) readNotices(host, l.seqs)
    close()
  }
  return (
    <div className="flex min-h-0 flex-col gap-1" onKeyDown={keys}>
      <div className="flex shrink-0 items-center justify-between pl-2">
        {title}
        <IconButton icon={Settings} label={t("Notification settings")} size={16} onClick={() => (close(), go({ at: 'page', page: 'settings', sub: 'notifications' }))} />
      </div>
      <div ref={list} className="min-h-0 overflow-y-auto overscroll-contain">
        {first && bell.waiting.length > 1 && (
          <a href={href({ at: 'agent', host: first.host, agent: first.agent })} onClick={close} className="mx-1 mt-1 flex h-9 items-center justify-between rounded-[10px] bg-state-needs px-3 text-[13px] font-bold text-onneed coarse:h-11">{t('Next waiting')}<ArrowRight aria-hidden className="size-4" strokeWidth={2.4} /></a>
        )}
        {parts.filter(([, , lines]) => lines.length > 0).map(([kind, name, lines, tone]) => (
          <section key={kind} aria-label={name}>
            <div className="flex min-h-7 items-center justify-between px-2 pt-1.5">
              <h3 className={cn('text-xs font-bold', tone)}>{name}</h3>
              {kind === 'new' && <button type="button" onClick={() => clear(all, lines)} className="cursor-pointer rounded-md px-2 py-0.5 text-xs font-bold hover:bg-soft coarse:min-h-9">{t('Clear')}</button>}
            </div>
            <ul>
              {lines.map((l) => (
                <Row
                  key={l.key}
                  line={l}
                  all={all}
                  projects={projects}
                  part={kind}
                  body={l.body || (said[`${l.host}/${l.agent}`]?.seq === l.seq ? said[`${l.host}/${l.agent}`]!.text : '')}
                  whole={unfolded.some((x) => x.key === l.key)}
                  onOpen={() => (l.agent ? openRow(l) : setUnfolded((u) => (u.some((x) => x.key === l.key) ? u : [...u, l])))}
                  onClear={() => clear(all, [l])}
                />
              ))}
            </ul>
          </section>
        ))}
        {parts.every(([, , lines]) => lines.length === 0) && rows.length === 0 && <p className="px-2 py-6 text-center text-sm text-muted-foreground">{t('Nothing new')}</p>}
      </div>
      {rows.length > 0 && (
        <div role="status" className="flex shrink-0 items-center justify-between gap-2.5 rounded-[10px] bg-soft py-1.5 pr-1.5 pl-3 text-[13px]">
          <span>{t('Cleared {n}', { n: rows.length })}</span>
          <button type="button" onClick={undo} className="cursor-pointer rounded-[7px] bg-foreground px-3 py-0.5 font-bold text-background coarse:min-h-9">{t('Undo')}</button>
        </div>
      )}
    </div>
  )
}

const ago = (at: number) => {
  const m = Math.max(0, Math.floor((Date.now() - at) / 60_000))
  return m < 1 ? t('now') : m < 60 ? t('{n} min', { n: m }) : m < 1440 ? t('{n} h', { n: Math.floor(m / 60) }) : t('{n} d', { n: Math.floor(m / 1440) })
}

function Row({ line: l, all, projects, part, body, whole, onOpen, onClear }: { line: Line; all: HostLists[]; projects: Project[]; part: 'waiting' | 'new'; body: string; whole: boolean; onOpen: () => void; onClear: () => void }) {
  const project = projectOfRun(all, l.host, l.run)
  const agent = all.find((h) => h.host.info.id === l.host)?.host.store.getState().agents[l.agent]
  const count = l.seqs.length
  const inside = (
    <>
      <span className="mt-0.5 flex"><FaceTile project={project} projects={projects} size={30} badge={part === 'waiting' ? 'asks' : l.failed ? 'failed' : undefined} /></span>
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="flex items-center gap-1.5">
          {/* A notice of the computer itself has no agent to open: its title is the news, so it wraps. */}
          <span className={cn('min-w-0 text-[13px] font-semibold max-md:text-[15px]', l.agent ? 'truncate' : 'line-clamp-3 break-words', part === 'waiting' && 'text-needtx')}>{l.title}</span>
          {count > 1 && <span className="rounded-full bg-disc px-1.5 text-[11px] text-muted-foreground tabular-nums">×{count}</span>}
          {/* The check of a new row takes the time's place, so every row keeps one right edge. */}
          {l.at > 0 && <span className={cn('ml-auto shrink-0 text-[11.5px] text-muted-foreground tabular-nums', part === 'new' && 'group-focus-within:invisible group-hover:invisible coarse:visible!')}>{ago(l.at)}</span>}
        </span>
        <span className={cn('text-[12.5px] text-muted-foreground max-md:text-sm', whole ? 'break-words' : 'truncate', part === 'new' && 'coarse:pr-9')}>{body || project?.name || (agent ? repoName(agent.repo) : '')}</span>
      </span>
    </>
  )
  const look = 'flex w-full items-start gap-2.5 rounded-lg px-2 py-1.5 text-left hover:bg-soft focus-visible:bg-soft max-md:py-2.5'
  return (
    <li className="group relative">
      {l.agent
        ? <a data-row={l.key} href={href({ at: 'agent', host: l.host, agent: l.agent })} onClick={onOpen} className={look}>{inside}</a>
        : <button type="button" data-row={l.key} onClick={onOpen} className={cn(look, 'cursor-pointer')}>{inside}</button>}
      {part === 'new' && (
        <button type="button" aria-label={t('Clear this one')} title={t('Clear this one')} onClick={onClear} className="absolute top-1 right-0.5 grid size-7 cursor-pointer place-items-center rounded-lg opacity-0 group-hover:opacity-100 focus-visible:opacity-100 coarse:top-auto coarse:bottom-0 coarse:size-11 coarse:opacity-100">
          <Check aria-hidden className="size-4" />
        </button>
      )}
    </li>
  )
}
