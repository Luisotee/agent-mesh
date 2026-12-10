import { useEffect, useRef } from 'react'
import { useHostState } from '@/context'
import type { HostRuntime } from '@/model'

const RELOADED = 'agent-mesh.web.reloaded-for'

/**
 * The page and its daemon ship together, so a daemon that comes back with another version means this page is an old
 * build (a tab left open over an update). The page reloads once to take the new one; it never loops (the version it
 * reloaded for is kept for the tab's session) and a reload that finds the same version again leaves it be.
 */
export function useReloadOnNewDaemon(host: HostRuntime): void {
  const version = useHostState(host, (s) => s.daemon?.version)
  const first = useRef<string>(undefined)
  useEffect(() => {
    if (!version) return
    first.current ??= version
    if (version !== first.current && sessionStorage.getItem(RELOADED) !== version) {
      sessionStorage.setItem(RELOADED, version)
      location.reload()
    }
  }, [version])
}
