import { useCallback, useEffect, useState, useSyncExternalStore } from 'react'
import type { Agent } from './gen/agentmesh/v1/types_pb'
import { useAppState } from './context'
import { workersBusy } from './derive'

/** The current time, ticking every `everyMs`, for a label like "12 s ago". */
export function useNow(everyMs = 10_000): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), everyMs)
    return () => clearInterval(t)
  }, [everyMs])
  return now
}

/** How many agents of its run a lead waits on (`workersBusy`); 0 for any other agent, so only a lead's row follows the host's agents and waits. */
export function useWorkersBusy(hostId: string, agent: Pick<Agent, 'id' | 'runId' | 'role' | 'plain' | 'state'> | undefined): number {
  const host = useAppState((s) => s.hosts.find((h) => h.info.id === hostId))
  const subscribe = useCallback((notify: () => void) => host?.store.subscribe(notify) ?? (() => {}), [host])
  return useSyncExternalStore(subscribe, () => {
    const s = host?.store.getState()
    return s && agent ? workersBusy(agent, s.agents, s.agentWaits) : 0
  })
}
