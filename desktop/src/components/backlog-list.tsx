import { Trash2 } from 'lucide-react'
import { useEffect, useState } from 'react'
import { listBacklog, removeBacklogItem, requestBacklogStart } from '@/actions'
import { Button } from '@/components/ui/button'
import { Chip, Chips } from '@/components/ui/chip'
import { ConfirmDialog } from '@/components/ui/confirm'
import { Tip } from '@/components/ui/tooltip'
import { useHostState } from '@/context'
import { jsonOf } from '@/prefs'
import { repoName } from '@/derive'
import { ago } from '@/dock'
import type { BacklogItem } from '@/gen/agentmesh/v1/mesh_pb'
import { useNow } from '@/hooks'
import type { HostRuntime } from '@/model'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))

/** The run's held work, read again when the run's events move it (the host has no event for the backlog) and after each action. */
export function useBacklog(host: HostRuntime, runId: string) {
  const epoch = useHostState(host, (s) => s.runEpoch[runId] ?? 0)
  const [state, setState] = useState<{ items?: BacklogItem[]; error?: string }>({})
  const [again, setAgain] = useState(0)
  useEffect(() => {
    let alive = true
    void (async () => {
      try {
        const res = await listBacklog(host.client, runId)
        if (alive) setState({ items: res.items })
      } catch (e) {
        if (alive) setState((s) => ({ ...s, error: say(e) }))
      }
    })()
    return () => {
      alive = false
    }
  }, [host, runId, epoch, again])
  return { ...state, reload: () => setAgain((n) => n + 1) }
}

/** The areas (a repo and its group) that hold at least `backlog.group_at` items: a worker's worth, as the host hints the lead. */
export function workersWorth(items: BacklogItem[], groupAt: number): { repo: string; area: string; count: number }[] {
  if (groupAt <= 0) return []
  const by = new Map<string, { repo: string; area: string; count: number }>()
  for (const it of items) {
    const k = `${it.repo}\0${it.area}`
    const g = by.get(k) ?? { repo: it.repo, area: it.area, count: 0 }
    g.count++
    by.set(k, g)
  }
  return [...by.values()].filter((g) => g.count >= groupAt)
}

/**
 * What the lead holds for later, with a way to ask for a piece now (the lead is told and starts it or not) or to drop it.
 * Nothing shows while nothing is held.
 */
export function BacklogList({ host, runId, readOnly = false }: { host: HostRuntime; runId: string; readOnly?: boolean }) {
  const { items, error, reload } = useBacklog(host, runId)
  const now = useNow(60_000)
  const groupAtSetting = jsonOf(useHostState(host, (s) => s.settings['backlog.group_at']))
  const groupAt = typeof groupAtSetting === 'number' ? groupAtSetting : 3
  const [failed, setFailed] = useState('')
  const [dropping, setDropping] = useState<BacklogItem>()
  if (!items?.length && !error) return null
  async function start(id: string) {
    setFailed('')
    try {
      await requestBacklogStart(host.client, id)
      reload()
    } catch (e) {
      setFailed(say(e))
    }
  }
  return (
    <section aria-label="Held work" className="border-b px-3 py-2.5">
      <h3 className="mb-1.5 text-xs font-semibold text-muted-foreground">Held for later</h3>
      {error && !items?.length && <p role="alert" className="text-xs text-destructive">Couldn't read the held work: {error}</p>}
      {workersWorth(items ?? [], groupAt).map((g) => (
        <p key={`${g.repo}\0${g.area}`} className="mb-1.5 text-xs text-primary">
          {g.count} held in {g.area ? `${repoName(g.repo)} · ${g.area}` : repoName(g.repo)}: a worker's worth. The lead is told.
        </p>
      ))}
      <ul className="space-y-2">
        {items?.map((it) => {
          const asked = it.requestedAt ? Number(it.requestedAt.seconds) * 1000 : 0
          return (
            <li key={it.id} className="text-xs" data-testid={`backlog-${it.id}`}>
              <p className="line-clamp-3 whitespace-pre-line">{it.body}</p>
              <Chips className="mt-1">
                <Chip>{it.area ? `${repoName(it.repo)} · ${it.area}` : repoName(it.repo)}</Chip>
                {asked > 0 && <Chip className="text-primary">Asked to start {ago(asked, now)} ago</Chip>}
              </Chips>
              {it.why && <p className="mt-1 text-muted-foreground">{it.why}</p>}
              {!readOnly && <div className="mt-1 flex items-center gap-1">
                <Button size="sm" variant="outline" disabled={asked > 0} onClick={() => void start(it.id)}>Start now</Button>
                <Tip label="Remove from the backlog">
                  <Button size="icon" variant="ghost" className="size-7" aria-label={`Remove: ${it.body.slice(0, 40)}`} onClick={() => setDropping(it)}>
                    <Trash2 />
                  </Button>
                </Tip>
              </div>}
            </li>
          )
        })}
      </ul>
      {failed && <p role="alert" className="mt-1 text-xs text-destructive">{failed}</p>}
      <ConfirmDialog
        open={!!dropping}
        onOpenChange={(o) => !o && setDropping(undefined)}
        title="Remove held work?"
        description="The lead won't start it. It can't be brought back from here."
        action="Remove"
        run={async () => {
          if (dropping) await removeBacklogItem(host.client, dropping.id)
          reload()
        }}
      />
    </section>
  )
}
