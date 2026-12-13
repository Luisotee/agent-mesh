import { Maximize2, X } from 'lucide-react'
import { useEffect, useState } from 'react'
import { Button } from '@/components/ui/button'
import { Tip } from '@/components/ui/tooltip'
import { useApp, useAppState, useHostState } from '@/context'
import { cn } from '@/lib/utils'
import type { AgentTab, HostRuntime } from '@/model'
import { tabKey, type Edge } from '@/workspace'
import { AgentPanel } from './agent-panel'
import { AgentStateIcon } from './state-icon'
import { ModelBadge } from './model-badge'
import { shownEffort, shownModel } from '../models'
import { accountName } from '@/accounts'
import { ViewSwitch } from './view-switch'
import { isDraftTab } from '@/drafts'
import { isShellTab } from '@/shells'

/**
 * The main pane split: the open agent and the panes the user pinned beside it, next to each other or stacked. Each
 * pane has its own view of its agent; a pane's header makes it the main one or closes it (its tab stays open).
 */
export function Panes({ host, agentId }: { host: HostRuntime; agentId?: string }) {
  const app = useApp()
  const hosts = useAppState((s) => s.hosts)
  const side = useAppState((s) => s.side)
  const dir = useAppState((s) => s.splitDir)
  return (
    <div role="group" aria-label="Panes" className={cn('flex min-h-0 flex-1 gap-px bg-border', dir === 'row' ? 'flex-row' : 'flex-col')}>
      <section aria-label="Main pane" className="flex min-h-0 min-w-0 flex-1 basis-0 flex-col bg-background">
        {agentId ? (
          <AgentPanel key={agentId} host={host} agentId={agentId} />
        ) : (
          <div className="flex flex-1 items-center justify-center p-8 text-sm text-muted-foreground">Pick an agent to show here.</div>
        )}
      </section>
      {side.map((p) => {
        const h = hosts.find((x) => x.info.id === p.hostId)
        return (
          <section key={tabKey(p)} aria-label="Split pane" className="flex min-h-0 min-w-0 flex-1 basis-0 flex-col bg-background">
            {h && <PaneTitle host={h} agentId={p.agentId} tab={p.tab} setTab={(t) => app.setPaneTab(p, t)} onMain={() => app.focusPane(p)} onClose={() => app.unsplit(p)} />}
            {h ? <AgentPanel key={p.agentId} host={h} agentId={p.agentId} view={{ tab: p.tab, setTab: (t) => app.setPaneTab(p, t) }} /> : <p className="p-6 text-sm text-muted-foreground">That host is gone.</p>}
          </section>
        )
      })}
    </div>
  )
}

/**
 * A split pane's title row: its agent's state and name, its Chat | CLI switch, and the buttons that make it the main pane or
 * close it. The tab bar's switch acts on the main pane only, so each pane beside it carries its own.
 */
function PaneTitle({ host, agentId, tab, setTab, onMain, onClose }: { host: HostRuntime; agentId: string; tab: AgentTab; setTab: (t: AgentTab) => void; onMain: () => void; onClose: () => void }) {
  const agent = useHostState(host, (s) => s.agents[agentId])
  const accounts = useHostState(host, (s) => s.accounts)
  const shell = isShellTab(agentId)
  const draft = isDraftTab(agentId)
  return (
    <header className="flex min-w-0 items-center gap-1.5 border-b px-2 py-0.5">
      {agent && <AgentStateIcon hostId={host.info.id} agent={agent} className="size-3.5 shrink-0" />}
      <h2 className="min-w-0 flex-1 truncate text-[13px] font-medium">{shell ? 'Terminal' : draft ? 'New chat' : (agent?.name ?? agentId)}</h2>
      {agent && !shell && !draft && <ModelBadge kind={agent.kind} model={shownModel(agent)} effort={shownEffort(agent)} atis={agent.atis} account={accountName(accounts, agent.kind, agent.account)} className="max-w-[45%] shrink" />}
      {!shell && !draft && <ViewSwitch host={host} agentId={agentId} tab={tab} setTab={setTab} />}
      <Tip label="Make this the main pane">
        <Button size="icon" variant="ghost" className="size-6" aria-label="Make this the main pane" onClick={onMain}>
          <Maximize2 className="size-3.5" />
        </Button>
      </Tip>
      <Tip label="Close this pane (its tab stays open)">
        <Button size="icon" variant="ghost" className="size-6" aria-label="Close this pane" onClick={onClose}>
          <X className="size-3.5" />
        </Button>
      </Tip>
    </header>
  )
}

const EDGES: Array<{ edge: Edge; label: string; at: string }> = [
  { edge: 'left', label: 'left', at: 'inset-y-0 left-0 w-1/4' },
  { edge: 'right', label: 'right', at: 'inset-y-0 right-0 w-1/4' },
  { edge: 'top', label: 'top', at: 'inset-x-0 top-0 h-1/4' },
  { edge: 'bottom', label: 'bottom', at: 'inset-x-0 bottom-0 h-1/4' },
]

/**
 * While a tab is dragged, the four edges of the main pane are drop targets: a tab dropped on one opens beside (or above, or
 * before) the open agent as a split. They exist only during a drag, so they never get in the way of the pane.
 */
export function DropEdges() {
  const app = useApp()
  const dragging = useAppState((s) => s.dragTab)
  const [over, setOver] = useState<Edge | undefined>()
  // A drag that ended without a drop leaves no edge lit for the next one.
  useEffect(() => {
    if (!dragging) setOver(undefined)
  }, [dragging])
  if (!dragging) return null
  return (
    <div aria-label="Drop the tab on an edge to split" className="pointer-events-none absolute inset-0 z-30">
      {EDGES.map((e) => (
        <div
          key={e.edge}
          data-edge={e.edge}
          role="presentation"
          className={cn('pointer-events-auto absolute border-2 border-dashed transition-colors', e.at, over === e.edge ? 'border-primary bg-primary/20' : 'border-transparent')}
          onDragEnter={() => setOver(e.edge)}
          onDragLeave={() => setOver((o) => (o === e.edge ? undefined : o))}
          onDragOver={(ev) => {
            ev.preventDefault()
            ev.dataTransfer.dropEffect = 'move'
          }}
          onDrop={(ev) => {
            ev.preventDefault()
            setOver(undefined)
            app.splitAtEdge(dragging, e.edge)
          }}
        >
          {over === e.edge && <span className="pointer-events-none absolute top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 rounded bg-popover px-2 py-1 text-xs shadow">Split {e.label}</span>}
        </div>
      ))}
    </div>
  )
}
