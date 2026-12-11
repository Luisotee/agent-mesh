import { ChevronDown, ChevronUp, Columns2, X } from 'lucide-react'
import { AnimatePresence, m } from 'motion/react'
import { memo, useMemo, useState } from 'react'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { useApp, useAppState } from '@/context'
import { isActive } from '@/active'
import { backgroundTiles, doneLong, dockTiles, sameTile, treeTiles, type Tile } from '@/dock'
import { useHostViews, useNow, useScrollFade, useWorkersBusy } from '@/hooks'
import type { HostRuntime } from '@/model'
import { cn } from '@/lib/utils'
import { hueStyle } from '@/hue'
import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import { CardFoot, CardProgress, CardStage, CardTitle, StageTint } from './agent-card'
import { ModelBadge } from './model-badge'
import { shownEffort, shownModel } from '@/models'
import { Tip } from '@/components/ui/tooltip'
import { BackgroundAgents } from './background-agents'

/**
 * The live dock: a tile per live agent of the open agent's tree (with no agent open, the live leads of every host), with
 * what it is doing now, in two lines. The run's helpers (askers, reviewers, security and relay steps) are small chips in a zone of
 * their own at its right (under the tiles on a narrow dock), behind a divider that is there whether or not a helper is live.
 * A worker that starts pops in marked new, and nothing here takes focus; a click opens the agent as a tab. Watch all shows
 * every live agent.
 */
export function Dock() {
  const app = useApp()
  const hosts = useAppState((s) => s.hosts)
  const open = useAppState((s) => s.dockOpen)
  const badge = useAppState((s) => s.dockBadge)
  const newTiles = useAppState((s) => s.newTiles)
  const dismissed = useAppState((s) => s.dismissed)
  const hostId = useAppState((s) => s.hostId)
  const agentId = useAppState((s) => s.agentId)
  const views = useHostViews(hosts)
  // On a phone the tiles are one line each in a column (a row of cards would need a sideways scroll to see what runs).
  const compact = useAppState((s) => s.layout === 'phone')
  const now = useNow()
  const fadeRef = useScrollFade()
  const runId = useMemo(() => views.find((v) => v.hostId === hostId)?.agents[agentId ?? '']?.runId, [views, hostId, agentId])
  // A card that reported done leaves after about a minute instead of taking a slot (the open agent stays); Watch all still lists it.
  const all = useMemo(() => dockTiles(views, { newTiles, dismissed }, now).filter((t) => !doneLong(t, now) || (t.hostId === hostId && t.agent.id === agentId)), [views, newTiles, dismissed, now, hostId, agentId])
  const shown = useMemo(() => treeTiles(all, hostId && runId ? { hostId, runId } : undefined), [all, hostId, runId])
  // Only what is live shows; the idle ones rest behind a count (a lead and the open agent always show). A tile whose
  // agent is idle stays while a reviewer or asker folded into it works. Asking for the resting ones holds for this run
  // only: another run or host starts folded again.
  const scope = `${hostId ?? ''}/${runId ?? ''}`
  const [asked, setAsked] = useState({ scope: '', on: false })
  const showResting = asked.on && asked.scope === scope
  // A folded helper counts as it would on its own tile: working, or waiting on an answer, or the open agent.
  const waits = new Set(all.filter((t) => t.waiting).map((t) => t.agent.id))
  const ownWaits = new Map(all.map((t) => [t.agent.id, t.wait]))
  const live = shown.filter(({ tile: t, helpers }) => isActive(t.agent, { waiting: t.waiting, wait: t.wait, keep: t.isNew || (t.hostId === hostId && t.agent.id === agentId) }) || helpers.some((h) => isActive(h, { waiting: waits.has(h.id), wait: ownWaits.get(h.id), keep: t.hostId === hostId && h.id === agentId })))
  const restingTiles = shown.reduce((n, t) => n + (live.includes(t) ? 0 : 1), 0)
  const listed = showResting ? shown : live
  const tiles = listed.map((t) => t.tile)
  // This run's helpers: the live ones always, the idle ones when the resting are asked for (greyed), so the zone and the
  // sidebar's "1 review, 1 asker" agree. A lead's own tray with no run open shows none.
  const bgAll = useMemo(() => (hostId && runId ? backgroundTiles(all, { hostId, runId }) : []), [all, hostId, runId])
  const liveHelpers = bgAll.filter((t) => isActive(t.agent, { waiting: t.waiting, wait: t.wait, keep: t.hostId === hostId && t.agent.id === agentId }))
  const restingHelpers = bgAll.length - liveHelpers.length
  const resting = restingTiles + restingHelpers
  const background = showResting ? bgAll : liveHelpers
  const liveKeys = new Set(liveHelpers.map((t) => t.key))
  const fresh = tiles.filter((t) => t.isNew).length
  const needs = tiles.filter((t) => t.agent.needsInput > 0).length
  return (
    <section aria-label="Live dock" className="@container shrink-0 border-t bg-surface">
      {/* The worker column (header and tiles) and the helpers' zone: side by side on a wide dock, stacked on a narrow one. On a phone the whole dock scrolls and the header stays. */}
      <div className={cn('flex flex-col', compact ? 'max-h-60 overflow-y-auto' : '@3xl:flex-row')}>
        <div className={cn(compact ? 'contents' : 'flex min-w-0 flex-col @3xl:flex-1')}>
          <header className={cn('flex items-center gap-2 px-3 py-0.5', compact && 'sticky top-0 z-10 bg-surface')}>
            <Button size="sm" variant="ghost" className="h-6 gap-1 px-1.5" aria-expanded={open} aria-label={open ? 'Hide the live dock' : 'Show the live dock'} onClick={() => app.setDock(!open)}>
              {open ? <ChevronDown /> : <ChevronUp />}
              <span className="text-[13px] font-semibold">Live</span>
            </Button>
            <span className="text-xs text-muted-foreground">{runId ? `${tiles.length + background.length} in this run` : `${tiles.length} ${tiles.length === 1 ? 'lead' : 'leads'}`}</span>
            {(resting > 0 || showResting) && (
              <Button size="sm" variant="ghost" className="h-6 px-1.5 text-xs text-muted-foreground" aria-pressed={showResting} onClick={() => setAsked({ scope, on: !showResting })}>
                {showResting ? 'Hide resting' : `Show ${resting} resting`}
              </Button>
            )}
            {needs > 0 && <Badge className="border-state-needs text-state-needs">{needs} need you</Badge>}
            {fresh > 0 && <Badge className="border-primary text-primary">{fresh} new</Badge>}
            {!open && badge > 0 && <Badge role="status" className="border-primary text-primary">{badge} started</Badge>}
          </header>
          {open && (
            <ul ref={compact ? undefined : fadeRef} aria-label="Agents in the dock" className={cn('flex min-w-0 gap-2 px-3 pt-0.5 pb-2', compact ? 'flex-col gap-1' : 'overflow-x-auto [mask-image:linear-gradient(to_right,transparent,black_var(--fade-l,0px),black_calc(100%_-_var(--fade-r,0px)),transparent)]')}>
              {tiles.length === 0 && <li className="list-none py-3 text-xs text-muted-foreground">{runId ? 'Nothing in this run is live.' : 'No live leads.'}</li>}
              <AnimatePresence initial={false}>
                {listed.map(({ tile: t, helpers }) => (
                  <DockTile key={t.key} tile={t} helpers={helpers} host={hosts.find((h) => h.info.id === t.hostId)} many={hosts.length > 1} compact={compact} selected={t.hostId === hostId && t.agent.id === agentId} />
                ))}
              </AnimatePresence>
            </ul>
          )}
        </div>
        {open && <BackgroundAgents tiles={background} isSelected={(t) => t.hostId === hostId && t.agent.id === agentId} isResting={(t) => !liveKeys.has(t.key)} resting={showResting ? 0 : restingHelpers} compact={compact} runOpen={!!runId} />}
      </div>
    </section>
  )
}

const DockTile = memo(function DockTile({ tile, host, many, selected, compact }: { tile: Tile; helpers: Agent[]; host?: HostRuntime; many: boolean; selected: boolean; compact: boolean }) {
  const app = useApp()
  const a = tile.agent
  const workers = useWorkersBusy(tile.hostId, a)
  return (
    <m.li
      initial={{ opacity: 0, scale: 0.96 }}
      animate={{ opacity: 1, scale: 1 }}
      exit={{ opacity: 0, scale: 0.96 }}
      transition={{ duration: 0.16 }}
      aria-label={`${a.name} in the dock`}
      style={hueStyle(a.repo)}
      className={cn(
        'group relative isolate flex shrink-0 flex-col overflow-hidden rounded-lg border bg-card text-left',
        compact ? 'w-full' : 'w-60 coarse:w-72',
        // Selected is raised (a lighter surface and a shadow); new is its badge and waiting on the user is the "Needs you" pill: no coloured border or ring.
        selected && 'bg-popover shadow-lg [--tint:var(--tint-raised)]',
      )}
    >
      <StageTint tile={tile} />
      {/* The whole card opens the agent: a stretched button under the lines, so the stage word on top can be a link of its own. */}
      <button
        type="button"
        aria-label={`Open ${a.name}`}
        onClick={() => app.selectAgent(tile.hostId, a.id)}
        className="absolute inset-0 rounded-lg outline-none hover:bg-accent/60 focus-visible:ring-2 focus-visible:ring-ring"
      />
      <span className={cn('pointer-events-none flex min-w-0 flex-1 [&_button]:pointer-events-auto', compact ? 'items-center gap-2 py-1.5 pr-8 pl-2.5 coarse:min-h-11 coarse:pr-12' : 'flex-col gap-0.5 p-2')}>
        <CardTitle tile={tile} reserve={compact ? 'min-w-24 flex-1' : 'pr-10 coarse:pr-24'} onOpen={() => app.selectAgent(tile.hostId, a.id)} />
        {compact ? (
          // In the one-line tile the stage is cut to what is left of the line.
          <span className="min-w-0 max-w-[45%]"><CardStage tile={tile} workers={workers} /></span>
        ) : (
          // The second line: the stage and what it does (cut first), the todo count, then the model's short label (cut next) and its effort.
          <span className="flex min-w-0 items-center">
            <span className="min-w-0 flex-1"><CardStage tile={tile} workers={workers} /></span>
            <CardProgress dense tile={tile} host={host} />
            <ModelBadge dense kind={a.kind} model={shownModel(a)} effort={shownEffort(a)} atis={a.atis} className="ml-2 max-w-[55%] shrink-0" iconClassName="size-3" />
          </span>
        )}
        {!compact && <CardFoot dense tile={tile} many={many} />}
      </span>
      {tile.isNew && <Badge className="absolute top-1.5 right-1.5 border-primary text-primary group-hover:hidden group-focus-within:hidden coarse:hidden">new</Badge>}
      {/* A phone shows one pane, so there is no beside to pin to. */}
      {!compact && <Tip label="Show beside the open agent">
        <button
          type="button"
          aria-label={`Pin ${a.name} as a split`}
          onClick={() => app.pinSplit(tile.hostId, a.id)}
          className="absolute top-1 right-7 hidden size-5 place-items-center rounded hover:bg-muted group-hover:grid group-focus-within:grid coarse:right-11 coarse:grid coarse:size-10"
        >
          <Columns2 className="size-3" />
        </button>
      </Tip>}
      <Tip label="Hide until its state changes">
        <button
          type="button"
          aria-label={`Dismiss ${a.name} from the dock`}
          onClick={() => app.dismissTile(tile.hostId, a.id)}
          className={cn('absolute right-1 hidden size-5 place-items-center rounded hover:bg-muted group-hover:grid group-focus-within:grid coarse:grid coarse:size-10', compact ? 'top-1/2 -translate-y-1/2' : 'top-1')}
        >
          <X className="size-3" />
        </button>
      </Tip>
    </m.li>
  )
}, (a, b) => a.host === b.host && a.many === b.many && a.selected === b.selected && a.compact === b.compact && a.helpers.length === b.helpers.length && a.helpers.every((h, i) => h === b.helpers[i]) && sameTile(a.tile, b.tile))
