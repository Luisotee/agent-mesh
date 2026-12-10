import { useMemo } from 'react'
import { useApp, useAppState } from '@/context'
import { AgentRole, AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { roleLabel, statusSentence } from '@/derive'
import { useAgentWait, useHostViews, useNow } from '@/hooks'
import { cn } from '@/lib/utils'
import { modelLine, shownEffort, shownModel } from '@/models'
import { modelVendor } from '@/vendor'
import { Tip } from '@/components/ui/tooltip'
import { VendorIcon } from './vendor-icon'

/** How many icons a row or the strip draws before it says how many more there are. */
const MAX_ROW = 4
const MAX_STRIP = 8

/** The dot on a helper's icon: its state by colour (working pulses), the one thing the small form shows of it. */
function dotClass(a: Agent): string {
  switch (a.state) {
    case AgentState.WORKING:
    case AgentState.STARTING:
      return 'bg-state-working animate-working motion-reduce:animate-none'
    case AgentState.NEEDS_INPUT:
    case AgentState.LIMITED:
      return 'bg-state-needs'
    case AgentState.ERROR:
      return 'bg-state-failed'
    case AgentState.EXITED:
      return 'bg-state-done'
    case AgentState.IDLE:
      return 'bg-state-idle'
    default:
      return 'bg-state-unknown'
  }
}

/** "4 min" of running time, from when the agent was created (the host's clock, corrected by its skew). */
function ran(a: Agent, now: number, skew: number): string {
  if (!a.createdAt) return ''
  const s = Math.max(0, Math.round((now + skew - (Number(a.createdAt.seconds) * 1000 + a.createdAt.nanos / 1e6)) / 1000))
  if (s < 60) return `${s} s`
  if (s < 3600) return `${Math.floor(s / 60)} min`
  return `${Math.floor(s / 3600)} h ${Math.floor((s % 3600) / 60)} min`
}

/**
 * A background agent (an asker or a reviewer) in its smallest form: its model's provider mark with a dot for its state.
 * Hovering says what it is (role, model and effort), what it is doing in one line (its about) and how long it has run;
 * a click opens it. The row it hangs on, or the Background strip, holds a few of these in place of a count.
 */
export function HelperIcon({ hostId, agent: a, now, skew, side = 'right' }: { hostId: string; agent: Agent; now: number; skew: number; side?: 'top' | 'right' }) {
  const app = useApp()
  const model = modelLine({ kind: a.kind, model: shownModel(a), effort: shownEffort(a) })
  const time = ran(a, now, skew)
  const about = a.about.trim()
  // What an idle one waits on (a job, a declared wait, a question), as its row says it.
  const wait = useAgentWait(useAppState((s) => s.hosts), hostId, a.id)
  const state = statusSentence(a, wait, 0)
  return (
    <Tip
      side={side}
      label={
        <span className="flex max-w-64 flex-col gap-0.5">
          <span className="font-medium">{roleLabel(a)} · {model}</span>
          {about && <span className="line-clamp-2 text-muted-foreground">{about}</span>}
          <span className="text-muted-foreground">{[state, time && `running ${time}`].filter(Boolean).join(' · ')}</span>
        </span>
      }
    >
      <button
        type="button"
        aria-label={`${roleLabel(a)} ${a.name}: ${about || state}`}
        onClick={() => app.selectAgent(hostId, a.id)}
        className="relative grid size-6 shrink-0 place-items-center rounded outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring coarse:size-9"
      >
        <VendorIcon decorative kind={a.kind} vendor={modelVendor(a.kind, shownModel(a))} className="size-3.5" />
        <span aria-hidden className={cn('absolute right-0.5 bottom-0.5 size-2 rounded-full ring-1 ring-surface', dotClass(a))} />
      </button>
    </Tip>
  )
}

/** A row's helpers: one icon each, at the row's end. */
export function HelperIcons({ hostId, helpers }: { hostId: string; helpers: Agent[] }) {
  // Most rows have none: they keep no timer.
  return helpers.length === 0 ? null : <HelperRow hostId={hostId} helpers={helpers} />
}

function HelperRow({ hostId, helpers }: { hostId: string; helpers: Agent[] }) {
  const now = useNow(15_000)
  const skew = useAppState((s) => s.hosts.find((h) => h.info.id === hostId)?.store.getState().clockSkewMs ?? 0)
  const shown = helpers.slice(0, MAX_ROW)
  return (
    <span role="group" aria-label="Reviewers and askers" className="mt-1 flex shrink-0 items-center">
      {shown.map((a) => <HelperIcon key={a.id} hostId={hostId} agent={a} now={now} skew={skew} />)}
      {helpers.length > shown.length && <span className="px-0.5 text-xs text-muted-foreground tabular-nums">+{helpers.length - shown.length}</span>}
    </span>
  )
}

const working = (a: Agent) => a.state === AgentState.WORKING || a.state === AgentState.STARTING

/**
 * The sidebar's Background strip: every asker and reviewer working now, across the runs and hosts, in the same small
 * form as on a row, so the helpers are not lost when their row is folded away. It is not there when none works.
 */
export function BackgroundStrip() {
  const hosts = useAppState((s) => s.hosts)
  const views = useHostViews(hosts)
  const now = useNow(15_000)
  const list = useMemo(
    () =>
      views
        .flatMap((v) =>
          Object.values(v.agents)
            .filter((a) => (a.role === AgentRole.ASKER || a.role === AgentRole.REVIEWER) && working(a))
            .map((a) => ({ hostId: v.hostId, skew: v.clockSkewMs, a })),
        )
        .sort((x, y) => Number(y.a.createdAt?.seconds ?? 0) - Number(x.a.createdAt?.seconds ?? 0)),
    [views],
  )
  if (list.length === 0) return null
  const shown = list.slice(0, MAX_STRIP)
  return (
    <section aria-label="Background" className="flex items-center gap-1 border-t px-3 py-1">
      <h2 className="text-xs font-medium text-muted-foreground">Background</h2>
      <span className="flex min-w-0 flex-1 flex-wrap items-center">
        {shown.map(({ hostId, skew, a }) => <HelperIcon key={`${hostId}/${a.id}`} hostId={hostId} agent={a} now={now} skew={skew} side="top" />)}
        {list.length > shown.length && <span className="px-0.5 text-xs text-muted-foreground tabular-nums">+{list.length - shown.length}</span>}
      </span>
    </section>
  )
}
