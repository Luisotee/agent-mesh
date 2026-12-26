import { X } from 'lucide-react'
import { AnimatePresence, m } from 'motion/react'
import { useEffect, useRef, useState, useSyncExternalStore } from 'react'
import { cn } from '@/lib/utils'
import { useApp } from '@/context'
import { t } from '@/lang'
import { news } from '@/store'
import { bellOpen, cards, dismiss, MOST, type Card } from '../cards'
import { useInFront } from '../chat/reading'
import type { HostLists } from '../use'
import { go, useRoute } from '../router'
import { toneStyle } from '../look'
import { FaceTile, projectOfRun } from './face'
import { everyProject } from './rail'

/** How long a card stays, ms: longer when it asks or tells of a failure. */
const STAYS = 10_000
const NEEDS_STAYS = 20_000

export function Cards({ all, phone, narrow }: { all: HostLists[]; phone: boolean; /** The right-hand strip is the narrow one: the cards stop before it. */ narrow: boolean }) {
  const { list, more } = cards()
  const front = useInFront()
  const route = useRoute()
  useRetract(all, route.at === 'agent' && front ? route.agent : undefined)
  const projects = everyProject(all)
  const shown = list.slice(0, MOST)
  const waiting = list.length - shown.length + more
  return (
    <div role="region" aria-label={t('Notifications')} className={cn('pointer-events-none fixed z-40 flex flex-col items-end gap-2.5', phone ? 'inset-x-2 top-[max(0.5rem,env(safe-area-inset-top))]' : 'top-[58px] w-[382px]', narrow ? 'right-[72px]' : 'right-[100px]')}>
      <AnimatePresence initial={false}>
        {shown.map((c) => (
          <m.div key={c.id} layout="position" initial={{ x: 24, opacity: 0 }} animate={{ x: 0, opacity: 1 }} exit={{ opacity: 0 }} transition={{ duration: 0.2, ease: [0.23, 1, 0.32, 1] }} className="pointer-events-auto w-full">
            <CardView card={c} all={all} projects={projects} front={front} />
          </m.div>
        ))}
      </AnimatePresence>
      {waiting > 0 && <button type="button" onClick={() => bellOpen.setState({ open: true })} className="pointer-events-auto cursor-pointer rounded-full border bg-popover px-2.5 py-0.5 text-[12.5px] text-muted-foreground shadow-md hover:text-foreground coarse:min-h-9">{t('{n} more', { n: waiting })}</button>}
    </div>
  )
}

function CardView({ card: c, all, projects, front }: { card: Card; all: HostLists[]; projects: ReturnType<typeof everyProject>; front: boolean }) {
  const [pointed, setPointed] = useState(false)
  const close = () => dismiss((x) => x.id === c.id)
  const open = () => {
    close()
    if (c.agent) go({ at: 'agent', host: c.host.info.id, agent: c.agent })
    else bellOpen.setState({ open: true })
  }
  const project = projectOfRun(all, c.host.info.id, c.run)
  const word = c.kind === 'input' || c.kind === 'question' ? t('Answer') : c.kind === 'plan' ? t('Review plan') : t('Open')
  return (
    <div
      role={c.needs ? 'alert' : 'status'}
      onPointerEnter={() => setPointed(true)}
      onPointerLeave={() => setPointed(false)}
      onAuxClick={(e) => e.button === 1 && close()}
      className="group relative overflow-hidden rounded-xl border bg-popover shadow-xl shadow-black/30"
    >
      <div className="flex items-start gap-3.5 px-3 pt-3 pb-2">
        <FaceTile project={project} projects={projects} badge={c.needs ? 'asks' : c.failed ? 'failed' : undefined} size={34} />
        <div className="min-w-0 flex-1 text-[13.5px]">
          <button type="button" onClick={open} className="flex w-full cursor-pointer items-center gap-1.5 text-left font-bold after:absolute after:inset-0 coarse:pr-8">
            <span className="min-w-0 truncate">{c.title}</span>
            {c.count > 1 && <span className="shrink-0 rounded-full bg-soft px-1.5 text-[11.5px] tabular-nums">×{c.count}</span>}
            {project && <span style={toneStyle(project, projects)} className="ml-auto max-w-[110px] shrink-0 truncate text-xs font-semibold text-tone group-focus-within:invisible group-hover:invisible coarse:visible!">{project.name}</span>}
          </button>
          <p className={cn('break-words', !pointed && 'line-clamp-2')}>{c.body}</p>
          <div className="flex justify-end pt-1.5">
            <span aria-hidden className={cn('rounded-lg px-3 py-1 font-bold', c.needs ? 'bg-state-needs text-onneed' : 'bg-soft')}>{word}</span>
          </div>
        </div>
      </div>
      <button type="button" aria-label={t('Close')} onClick={close} className="absolute top-2 right-2 z-10 grid size-6 cursor-pointer place-items-center rounded-md bg-popover text-muted-foreground opacity-0 group-hover:opacity-100 hover:bg-soft focus-visible:opacity-100 coarse:size-9 coarse:opacity-100"><X aria-hidden className="size-3.5" /></button>
      <div className="mx-3 mb-1.5 h-[3px] overflow-hidden rounded-full bg-soft">
        {/* The line is the card's time: it runs out only while the page is in front and the card is not pointed at. */}
        <div
          key={c.turn}
          onAnimationEnd={close}
          style={{ animationDuration: `${c.needs || c.failed ? NEEDS_STAYS : STAYS}ms`, animationPlayState: front && !pointed ? 'running' : 'paused' }}
          className={cn('h-full origin-left animate-countdown motion-reduce:[animation-timing-function:steps(1,end)]', c.failed ? 'bg-destructive' : c.needs ? 'bg-state-needs' : 'bg-muted-foreground')}
        />
      </div>
    </div>
  )
}

/** Takes down what was read, cleared or answered anywhere, cards and system notifications alike. */
function useRetract(all: HostLists[], looking?: string) {
  const app = useApp()
  const list = cards((s) => s.list)
  // What the hosts say moves these: their unread lists and who waits.
  const state = useSyncExternalStore(
    (f) => {
      const offs = all.map(({ host }) => host.store.subscribe(f))
      return () => offs.forEach((off) => off())
    },
    () => all.map(({ host }) => { const s = host.store.getState(); return `${s.synced} ${news(s).map((i) => i.seq).join()}` }).join('|'),
  )
  const asking = all.map((h) => [...h.lists.asking].join()).join('|')
  const asked = useRef(new Set<string>()) // lang:ok: generic type
  // Going to an agent takes its cards along. Not on every change: one about what its chat doesn't show stays.
  useEffect(() => {
    if (looking) dismiss((c) => c.agent === looking)
  }, [looking])
  useEffect(() => {
    for (const c of list) if (c.needs && all.some((h) => h.lists.asking.has(c.agent))) asked.current.add(c.id)
    dismiss((c) => {
      const at = all.find((h) => h.host.info.id === c.host.info.id)
      if (!at) return true
      if (c.needs) return asked.current.has(c.id) && !at.lists.asking.has(c.agent)
      const s = at.host.store.getState()
      return c.kept && s.synced && !news(s).some((i) => i.seq === c.seq)
    })
    app.api.shell.retract((agent) => {
      const at = all.find((h) => h.host.store.getState().agents[agent])
      if (!at) return false
      const s = at.host.store.getState()
      return s.synced && !!s.unread && !at.lists.asking.has(agent) && !s.unread.some((i) => i.notice.agentId === agent)
    })
  }, [state, asking])
}
