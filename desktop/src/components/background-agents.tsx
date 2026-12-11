import { memo, useEffect, useState } from 'react'
import { useApp } from '@/context'
import { backgroundLabel, backgroundSubject, statusSentence } from '@/derive'
import type { Tile } from '@/dock'
import { modelLine, shownModel } from '@/models'
import { modelVendor } from '@/vendor'
import { cn } from '@/lib/utils'
import { Popover } from '@/components/ui/popover'
import { Tip } from '@/components/ui/tooltip'
import { AgentStateIcon } from './state-icon'
import { VendorIcon } from './vendor-icon'

/** The fewest rows the bar shows before "+N more" (the user's floor: 10 on their screen). */
const FLOOR = 10
/** The rows in each of the two columns of a wide dock: five, and more where the window is tall enough that the dock keeps its share. */
const MAX_PER_COLUMN = 8
const ROW_PX = 28 // a 24 px row and its gap

/** How many rows go in a column: a fifth of the window's height, between 5 and `MAX_PER_COLUMN`. */
function useRowsPerColumn(): number {
  const read = () => Math.max(FLOOR / 2, Math.min(MAX_PER_COLUMN, Math.floor((window.innerHeight * 0.2) / ROW_PX)))
  const [rows, setRows] = useState(read)
  useEffect(() => {
    const on = () => setRows(read())
    window.addEventListener('resize', on)
    return () => window.removeEventListener('resize', on)
  }, [])
  return rows
}

/**
 * One background agent (an asker, a reviewer, a security review, a relay step) as one line of the bar: its state, the mark of its
 * model's family, its role and what it works on. The model, its effort, what it does now and the full subject are on hover. A
 * click opens it.
 */
const BackgroundRow = memo(function BackgroundRow({ tile, selected }: { tile: Tile; selected: boolean }) {
  const app = useApp()
  const a = tile.agent
  const label = backgroundLabel(a)
  const subject = backgroundSubject(a)
  const state = tile.activity || statusSentence(a, tile.wait, 0)
  const model = shownModel(a)
  return (
    <Tip
      side="left"
      label={
        <div className="flex max-w-72 flex-col gap-0.5">
          <span className="font-medium">{label}{subject ? `: ${subject}` : ''}</span>
          <span className="text-muted-foreground">{modelLine(a)}</span>
          <span>{state}</span>
        </div>
      }
    >
      <button
        type="button"
        aria-label={`Open ${label}${subject ? `: ${subject}` : ''}, ${modelLine(a)}, ${state}`}
        onClick={() => app.selectAgent(tile.hostId, a.id)}
        className={cn(
          'flex h-6 min-w-0 items-center gap-1.5 rounded-md border bg-card px-1.5 text-left text-xs outline-none hover:bg-accent/60 focus-visible:ring-2 focus-visible:ring-ring coarse:h-11',
          selected && 'bg-popover shadow-lg',
        )}
      >
        <AgentStateIcon hostId={tile.hostId} agent={a} />
        <VendorIcon kind={a.kind} vendor={modelVendor(a.kind, model)} decorative />
        <span className="shrink-0 font-medium">{label}</span>
        {subject && <span className="min-w-0 truncate text-muted-foreground">{subject}</span>}
      </button>
    </Tip>
  )
}, (x, y) => x.selected === y.selected && x.tile.agent === y.tile.agent && x.tile.wait === y.tile.wait && x.tile.activity === y.tile.activity)

/**
 * The run's background agents at the right of the Live tray: only this run's, only the ones live, one line each. A wide dock puts
 * them in two columns beside the worker cards (a container query on the dock, so a side panel counts), filled column by column
 * (a dock that is not wide but not narrow either lists them in two columns, row by row):
 * ten at least, more where the window is tall, then a count that opens the rest. A narrow dock lists them in one column under the
 * workers.
 */
export function BackgroundAgents({ tiles, isSelected, compact }: { tiles: Tile[]; isSelected: (t: Tile) => boolean; compact: boolean }) {
  const perColumn = useRowsPerColumn()
  if (tiles.length === 0) return null
  const shown = tiles.slice(0, compact ? FLOOR : perColumn * 2)
  const more = tiles.slice(shown.length)
  // A short list is split evenly over the two columns, a long one fills a column to the window's row count first.
  const rows = compact ? undefined : Math.min(perColumn, Math.max(1, Math.ceil(shown.length / 2)))
  return (
    <section aria-label="Background agents of this run" className={cn('flex min-w-0 flex-col gap-1', !compact && '@3xl:w-[25rem] @3xl:shrink-0')}>
      <h3 className="sr-only">Background · {tiles.length}</h3>
      <div
        className={cn('grid gap-1', compact ? 'grid-cols-1' : 'grid-cols-2 @3xl:auto-cols-[minmax(0,1fr)] @3xl:grid-flow-col @3xl:grid-cols-none @3xl:[grid-template-rows:repeat(var(--rows),auto)]')}
        style={rows ? ({ '--rows': rows } as React.CSSProperties) : undefined}
      >
        {shown.map((t) => <BackgroundRow key={t.key} tile={t} selected={isSelected(t)} />)}
      </div>
      {more.length > 0 && (
        <Popover
          side="top"
          align="end"
          className="flex w-72 flex-col gap-1"
          trigger={<button type="button" className="shrink-0 self-start rounded px-1.5 py-0.5 text-xs text-muted-foreground outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring coarse:min-h-11">+{more.length} more</button>}
        >
          {more.map((t) => <BackgroundRow key={t.key} tile={t} selected={isSelected(t)} />)}
        </Popover>
      )}
    </section>
  )
}
