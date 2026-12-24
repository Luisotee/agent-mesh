import { Columns2, Eye } from 'lucide-react'
import { memo, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { readTranscript } from '@/actions'
import { Button } from '@/components/ui/button'
import { SkeletonLines } from '@/components/ui/skeleton'
import { Tip } from '@/components/ui/tooltip'
import { bucketOf, waitingIds } from '@/buckets'
import { useApp, useAppState, useHostState } from '@/context'
import { dockTiles, sameTile, type Tile } from '@/dock'
import { joinWaiting } from '@/derive'
import { AgentWaitKind } from '@/gen/agentmesh/v1/mesh_pb'
import { AgentState } from '@/gen/agentmesh/v1/types_pb'
import { useHostViews, useNow, useWorkersBusy } from '@/hooks'
import { cn } from '@/lib/utils'
import { hueStyle } from '@/hue'
import type { HostRuntime } from '@/model'
import type { HostState } from '@/store'
import { fromTail } from '@/transcript'
import { TAIL_EVERY_MS, onTailTick, tailLines, type TailLine } from '@/watch'
import { AnswerForm } from './messages-panel'
import { CardFoot, CardProgress, CardStage, CardTitle, StageTint, useOnScreen } from './agent-card'

/**
 * "Watch all": every live agent of the open runs on every host as a tile with its recent conversation, the ones that
 * need the user first (herdr's grid, `docs/apps.md`, "A live dock"). A click opens the agent as a tab.
 */
export function WatchAll() {
  const app = useApp()
  const hosts = useAppState((s) => s.hosts)
  const views = useHostViews(hosts)
  const now = useNow(5_000)
  // Every tile, a dismissed one included: here the user asked to see everything.
  const tiles = useMemo(() => dockTiles(views, { newTiles: {}, dismissed: {} }, now), [views, now])
  // Esc closes it, unless it is typed in a field (an answer form) or something else already took the key.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const t = e.target instanceof HTMLElement ? e.target : undefined
      if (e.key !== 'Escape' || e.defaultPrevented || t?.closest('input, textarea, select, [contenteditable=true], [role=dialog], [role=menu]')) return
      app.openWatch(false)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [app])
  return (
    <section aria-label="Watch all" className="flex min-h-0 flex-1 flex-col">
      <header className="flex items-center gap-2 border-b px-4 py-2.5">
        <Eye className="size-4 text-muted-foreground" />
        <h1 className="flex-1 text-sm font-semibold">Watch all <span className="font-normal text-muted-foreground">{tiles.length} {tiles.length === 1 ? 'agent' : 'agents'}</span></h1>
        <Button size="sm" variant="ghost" onClick={() => app.openWatch(false)}>Close</Button>
      </header>
      {tiles.length === 0 ? (
        <p className="p-8 text-center text-sm text-muted-foreground">No live agents in the open runs.</p>
      ) : (
        <ul aria-label="Agents" className="grid min-h-0 flex-1 auto-rows-min grid-cols-[repeat(auto-fill,minmax(20rem,1fr))] gap-3 overflow-y-auto p-4">
          {tiles.map((t) => (
            <GridTile key={t.key} tile={t} host={hosts.find((h) => h.info.id === t.hostId)} many={hosts.length > 1} />
          ))}
        </ul>
      )}
    </section>
  )
}

/**
 * The recent lines of an agent's conversation, read only while its tile is on screen: when it comes into view (unless just
 * read), and on the shared clock while the agent works or needs the user.
 */
function useTail(host: HostRuntime | undefined, agentId: string, state: AgentState, seen: boolean): { lines: TailLine[]; error: string; loaded: boolean } {
  const [res, setRes] = useState<{ lines: TailLine[]; error: string; loaded: boolean }>({ lines: [], error: '', loaded: false })
  const busy = state === AgentState.WORKING || state === AgentState.NEEDS_INPUT || state === AgentState.STARTING
  // The last read that reached the tile: for which agent and state, and when.
  const last = useRef({ key: '', at: 0 })
  useEffect(() => {
    if (!host || !seen) return
    let alive = true
    const key = `${host.info.id}/${agentId}/${busy}`
    const show = (next: (s: typeof res) => typeof res) => {
      if (!alive) return
      last.current = { key, at: Date.now() }
      setRes(next)
    }
    const load = () =>
      readTranscript(host.client, agentId, -1n, true).then(
        (r) => show(() => ({ lines: tailLines(fromTail(r).entries), error: r.supported ? '' : 'No conversation record for this CLI.', loaded: true })),
        (e: unknown) => show((s) => ({ ...s, error: e instanceof Error ? e.message : String(e), loaded: true })),
      )
    if (last.current.key !== key || Date.now() - last.current.at >= TAIL_EVERY_MS) void load()
    const stop = busy ? onTailTick(() => void load()) : undefined
    return () => {
      alive = false
      stop?.()
    }
  }, [host, agentId, busy, seen])
  return res
}

const WHO: Record<TailLine['who'], string> = { you: 'you', mesh: 'mesh', agent: '', tools: '' }

/** A value of a host's store, or undefined while the host is not there. */
function useStoreOf<T>(host: HostRuntime | undefined, select: (s: HostState) => T): T | undefined {
  return useSyncExternalStore(
    (notify) => host?.store.subscribe(notify) ?? (() => {}),
    () => (host ? select(host.store.getState()) : undefined),
  )
}

const GridTile = memo(function GridTile({ tile, host, many }: { tile: Tile; host?: HostRuntime; many: boolean }) {
  const app = useApp()
  const a = tile.agent
  const workers = useWorkersBusy(tile.hostId, a)
  const [tileRef, seen] = useOnScreen<HTMLLIElement>()
  const tail = useTail(host, a.id, a.state, seen)
  // Read from the host's store, so a plan that arrives or a PR that merges moves the tile at once.
  const rows = useStoreOf(host, (s) => s.waiting)
  const runs = useStoreOf(host, (s) => s.runs)
  const agents = useStoreOf(host, (s) => s.agents[a.id])
  const pullRequests = useStoreOf(host, (s) => s.pullRequests)
  const joined = useMemo(() => joinWaiting(rows ?? [], runs ?? {}, agents ? { [a.id]: agents } : {}), [rows, runs, agents, a.id])
  const waiting = useMemo(() => waitingIds(joined), [joined])
  // The plans and questions of this agent that nobody has answered: answered here, in the tile.
  const asks = useMemo(() => joined.filter((w) => w.agent.id === a.id && w.message), [joined, a.id])
  const bucket = bucketOf(a, { waiting, pullRequests: pullRequests ?? {} })
  return (
    <li ref={tileRef} aria-label={`${a.name} in the grid`} style={hueStyle(a.repo)} className="relative isolate flex min-h-48 flex-col overflow-hidden rounded-lg border bg-card">
      <StageTint tile={tile} />
      <header className="flex items-center gap-1.5 border-b px-3 py-2">
        <div className="min-w-0 flex-1"><CardTitle tile={tile} /></div>
        <Tip label="Show beside the open agent">
          <Button size="icon" variant="ghost" className="size-6" aria-label={`Pin ${a.name} as a split`} onClick={() => app.pinSplit(tile.hostId, a.id)}>
            <Columns2 className="size-3.5" />
          </Button>
        </Tip>
      </header>
      {/* The whole body opens the agent: a stretched button under the lines, so the stage word on top can be a link of its own. */}
      <div className="relative flex min-h-0 flex-1 flex-col">
        <button
          type="button"
          aria-label={`Open ${a.name}`}
          onClick={() => app.selectAgent(tile.hostId, a.id, tile.wait?.kind === AgentWaitKind.DIALOG || (a.state === AgentState.NEEDS_INPUT && a.needsInput > 0 && !waiting.has(a.id)) ? 'terminal' : bucket === 'needs' && waiting.has(a.id) ? 'chat' : undefined)}
          className="absolute inset-0 outline-none hover:bg-accent/40 focus-visible:ring-2 focus-visible:ring-ring"
        />
        <div className="pointer-events-none flex min-h-0 flex-1 flex-col gap-1 p-3 [&_button]:pointer-events-auto">
          <CardStage tile={tile} workers={workers} />
          <CardProgress tile={tile} host={host} />
          <ul aria-label="Recent" className="mt-1 flex flex-col gap-1 text-xs leading-snug">
            {tail.lines.map((l) => (
              <li key={l.id} className={cn('line-clamp-2', l.who === 'tools' && 'text-muted-foreground', l.who === 'you' && 'text-primary', l.who === 'mesh' && 'text-muted-foreground italic')}>
                {WHO[l.who] && <span className="mr-1 font-semibold">{WHO[l.who]}:</span>}
                {l.text}
              </li>
            ))}
            {!tail.loaded && <li aria-label="Reading the conversation" role="status"><SkeletonLines lines={2} /></li>}
            {tail.loaded && tail.lines.length === 0 && !tail.error && <li className="text-muted-foreground">Nothing said yet.</li>}
            {tail.error && <li className="text-muted-foreground">{tail.error}</li>}
          </ul>
          <div className="mt-auto pt-1"><CardFoot tile={tile} many={many} /></div>
        </div>
      </div>
      {host && asks.map((w) => (
        <section key={w.message!.id} aria-label={`${w.kind === 'plan' ? 'Plan' : 'Question'} from ${a.name}`} className="flex flex-col gap-2 border-t border-state-needs p-3">
          <p className="line-clamp-6 text-xs leading-snug whitespace-pre-line">{w.message!.body}</p>
          <AnswerForm host={host} message={w.message!} />
        </section>
      ))}
    </li>
  )
}, (a, b) => a.host === b.host && a.many === b.many && sameTile(a.tile, b.tile))
