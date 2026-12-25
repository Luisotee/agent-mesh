import { Bot, FileDiff, ListChecks, SquareTerminal, type LucideIcon } from 'lucide-react'
import { create } from 'zustand'
import { en } from '@/lang'

/** The right side: a strip of icons at the page's edge, and beside the chat the one panel that is open (`app/crates/app/src/right/mod.rs`). */
export type Panel = 'overview' | 'agents' | 'changes' | 'terminal'
export const PANELS: { id: Panel; name: string; icon: LucideIcon; width: number }[] = [
  { id: 'overview', name: en('Overview'), icon: ListChecks, width: 380 },
  { id: 'agents', name: en('Agents'), icon: Bot, width: 430 },
  { id: 'changes', name: en('Changes'), icon: FileDiff, width: 580 },
  { id: 'terminal', name: en('Terminal'), icon: SquareTerminal, width: 580 },
]
const KEY = 'agent-mesh.rail.panel'
const kept = (() => {
  try {
    return PANELS.find((p) => p.id === localStorage.getItem(KEY))?.id
  } catch {
    return undefined
  }
})()
export const right = create<{ panel?: Panel }>(() => ({ panel: kept }))

export function showRight(panel: Panel | undefined): void {
  right.setState({ panel })
  try {
    if (panel) localStorage.setItem(KEY, panel)
    else localStorage.removeItem(KEY)
  } catch {
    // A browser that keeps nothing: the panel is open until the page is loaded again.
  }
}

/** Beside a panel the chat keeps CHAT while the panel can give way to it; then the chat gives way down to NARROW; only then the panel lies over it. */
const [CHAT, NARROW, SMALLEST] = [560, 360, 340]
export function panelWidth(panel: Panel, room: number): { width: number; over: boolean } {
  const full = PANELS.find((p) => p.id === panel)!.width
  const width = Math.min(full, Math.max(room - CHAT, SMALLEST))
  const over = room - width < NARROW
  return { width: over ? Math.min(full, room - 12) : width, over }
}
