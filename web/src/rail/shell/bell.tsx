import { Dialog } from '@base-ui/react/dialog'
import { Popover } from '@base-ui/react/popover'
import { ArrowRight, Bell as BellIcon, Settings } from 'lucide-react'
import { useCallback, useEffect, useRef, useState, useSyncExternalStore, type KeyboardEvent } from 'react'
import { create } from 'zustand'
import { markRead, readTranscript } from '@/actions'
import { TranscriptKind } from '@/gen/agentmesh/v1/chat_pb'
import { repoName } from '@/derive'
import { cn } from '@/lib/utils'
import { markedRead } from '@/store'
import { bellOf, newest, readMarks, type Bell, type Line } from '../bell'
import type { Project } from '../lists'
import { projectIcon, toneStyle } from '../look'
import { IconButton } from '../parts/bits'
import { Tile } from '../parts/disc'
import { go, href } from '../router'
import { useLists, type HostLists } from '../use'
import { everyProject } from './rail'
import { t } from '@/lang'

export const bellOpen = create<{ open: boolean }>(() => ({ open: false }))

/** The badge: what waits and what is new. The lists carry neither notices nor read marks, so it follows those itself. */
function useBadge(all: HostLists[]): number {
  useSyncExternalStore(
    useCallback((f: () => void) => {
      const offs = all.map(({ host }) => host.store.subscribe(f))
      return () => offs.forEach((off) => off())
    }, [all]),
    () => all.map(({ host }) => {
      const s = host.store.getState()
      return `${newest(s)}.${s.activity.length}.${s.activityRead}`
    }).join(),
  )
  const b = bellOf(all, readMarks(all))
  return b.waiting.length + b.fresh.length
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
  const n = useBadge(all)
  const set = (o: boolean) => bellOpen.setState({ open: o })
  const button = (
    <IconButton icon={BellIcon} label={n === 0 ? t('Notifications') : t('Notifications, {n} new or waiting', { n })} size={phone ? 21 : 18} on={open || undefined}>
      {n > 0 && <span className="absolute top-0 right-0 grid h-4 min-w-4 place-items-center rounded-full bg-state-needs px-[3px] text-[10.5px] leading-none font-extrabold text-onneed coarse:top-1 coarse:right-1">{n > 99 ? '99+' : n}</span>}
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

function Panel({ close, title }: { close: () => void; title: React.ReactNode }) {
  const all = useLists()
  // What had been read as it opened: what came after stays marked as new while it is open.
  const [since] = useState(() => readMarks(all))
  const bell = bellOf(all, since)
  const said = answers()
  const list = useRef<HTMLDivElement>(null)
  const seen = all.map((h) => newest(h.host.store.getState())).join()
  useEffect(() => {
    for (const { host } of all) {
      const s = host.store.getState()
      const last = newest(s)
      if (s.activityRead === undefined || last <= s.activityRead) continue
      host.store.setState((cur) => markedRead(cur, '', last))
      markRead(host.client, '', last).catch(() => {})
    }
    readAnswers(all, bellOf(all, since))
  }, [seen])
  const projects = everyProject(all)
  const arrows = (e: KeyboardEvent) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return
    e.preventDefault()
    const stops = [...(list.current?.querySelectorAll<HTMLElement>('a[href]') ?? [])]
    const at = stops.indexOf(document.activeElement as HTMLElement)
    stops[Math.min(stops.length - 1, Math.max(0, at + (e.key === 'ArrowDown' ? 1 : -1)))]?.focus()
  }
  const parts: ['waiting' | 'new', string, Line[], string][] = [['waiting', t('Waiting for you'), bell.waiting, 'text-needtx'], ['new', t('New'), bell.fresh, '']]
  const first = bell.waiting[0]
  return (
    <>
      <div className="flex shrink-0 items-center justify-between pl-2">
        {title}
        <IconButton icon={Settings} label={t("Notification settings")} size={16} onClick={() => (close(), go({ at: 'page', page: 'settings', sub: 'notifications' }))} />
      </div>
      <div ref={list} onKeyDown={arrows} className="min-h-0 overflow-y-auto overscroll-contain">
        {first && bell.waiting.length > 1 && (
          <a href={href({ at: 'agent', host: first.host, agent: first.agent })} onClick={close} className="mx-1 mt-1 flex h-9 items-center justify-between rounded-[10px] bg-state-needs px-3 text-[13px] font-bold text-onneed coarse:h-11">{t('Next waiting')}<ArrowRight aria-hidden className="size-4" strokeWidth={2.4} /></a>
        )}
        {parts.filter(([, , lines]) => lines.length > 0).map(([kind, name, lines, tone]) => (
          <section key={kind} aria-label={name}>
            <h3 className={cn('px-2 pt-2.5 pb-1 text-xs font-bold', tone)}>{name}</h3>
            <ul>{lines.map((l) => <Row key={l.key} line={l} all={all} projects={projects} part={kind} body={l.body || (said[`${l.host}/${l.agent}`]?.seq === l.seq ? said[`${l.host}/${l.agent}`]!.text : '')} close={close} />)}</ul>
          </section>
        ))}
        {parts.every(([, , lines]) => lines.length === 0) && <p className="px-2 py-6 text-center text-sm text-muted-foreground">{t('Nothing new')}</p>}
      </div>
    </>
  )
}

const ago = (at: number) => {
  const m = Math.max(0, Math.floor((Date.now() - at) / 60_000))
  return m < 1 ? t('now') : m < 60 ? t('{n} min', { n: m }) : m < 1440 ? t('{n} h', { n: Math.floor(m / 60) }) : t('{n} d', { n: Math.floor(m / 1440) })
}

function Row({ line: l, all, projects, part, body, close }: { line: Line; all: HostLists[]; projects: Project[]; part: 'waiting' | 'new'; body: string; close: () => void }) {
  const at = all.find((h) => h.host.info.id === l.host)
  const agent = at?.host.store.getState().agents[l.agent]
  const project = at?.lists.projects.find((p) => [...p.leads, ...p.earlier].some((r) => r.run.id === agent?.runId)) ?? at?.lists.projects.find((p) => p.repo && p.repo === agent?.repo)
  const inside = (
    <>
      <span style={toneStyle(project, projects)} className="mt-0.5"><Tile icon={project ? projectIcon(project, projects) : BellIcon} size={28} /></span>
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="flex items-center gap-1.5">
          <span className={cn('min-w-0 flex-1 truncate text-[13px] font-semibold max-md:text-[15px]', part === 'waiting' && 'text-needtx')}>{l.title}</span>
          {l.count > 1 && <span className="rounded-full bg-disc px-1.5 text-[11px] text-muted-foreground tabular-nums">×{l.count}</span>}
          {l.at > 0 && <span className="shrink-0 text-[11.5px] text-muted-foreground tabular-nums">{ago(l.at)}</span>}
        </span>
        <span className="truncate text-[12.5px] text-muted-foreground max-md:text-sm">{body || (agent ? repoName(agent.repo) : '')}</span>
      </span>
      {part === 'new' && <span aria-hidden className="mt-1.5 size-[7px] shrink-0 rounded-full bg-state-needs" />}
    </>
  )
  const look = 'flex w-full items-start gap-2.5 rounded-lg px-2 py-1.5 text-left max-md:py-2.5'
  return <li>{l.agent ? <a href={href({ at: 'agent', host: l.host, agent: l.agent })} onClick={close} className={cn(look, 'hover:bg-soft')}>{inside}</a> : <div className={look}>{inside}</div>}</li>
}
