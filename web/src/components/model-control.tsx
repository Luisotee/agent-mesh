import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import { pendingText, runsOn } from '@/models'
import { cn } from '@/lib/utils'
import { VendorIcon } from './vendor-icon'

/**
 * The CLI, model and effort an agent runs on, with the vendor's mark and a reopen under way. Read-only: the model is
 * changed from the composer's picker (`model-picker.tsx`), the one place for it. `account` is an added account's name;
 * the implicit default stays silent.
 */
export function ModelControl({ agent, account, className }: { agent: Agent; account?: string; className?: string }) {
  const pending = pendingText(agent)
  return (
    <div className={cn('flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground', className)}>
      <VendorIcon kind={agent.kind} model={agent.model} />
      <span data-testid="runs-on">{runsOn(agent) || agent.kind}</span>
      {account && <span data-testid="agent-account" className="text-foreground">· {account}</span>}
      {(agent.profile || agent.execProfile) && <span data-testid="agent-profile" className="text-foreground">· {agent.profile || agent.execProfile}</span>}
      {pending && <span role="status" className="text-state-needs">{pending}</span>}
    </div>
  )
}
