import { AppWindow, Archive, Briefcase, Bug, Clapperboard, Compass, Feather, Flame, FlaskConical, Footprints, Hammer, Laptop, Leaf, ListChecks, MapPinned, MessageCircleQuestionMark, MessageSquare, Puzzle, Rocket, ScanEye, Scissors, Search, Shield, ShoppingBag, Smartphone, Sparkles, Sprout, SquareKanban, Terminal, Truck, Waypoints, type LucideIcon } from 'lucide-react'
import type { CSSProperties } from 'react'
import { repoName } from '@/derive'
import { AgentPhase, AgentRole, AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import type { Lead, Project, View } from './lists'
import { COLOURS } from './theme'

/** How the host's records look: the colour and icon each project and lead keeps, and an agent's badge (`app/crates/app/src/look.rs`). */

const PROJECT_ICONS: LucideIcon[] = [Waypoints, Clapperboard, ShoppingBag, MapPinned, Sprout, Briefcase, Flame, Truck, SquareKanban, MessageSquare, Shield, Leaf, Footprints, Archive, FlaskConical, Feather]
const LEAD_ICONS: LucideIcon[] = [AppWindow, Rocket, Scissors, Search, Laptop, Smartphone, Bug, Sparkles, Compass, Puzzle]

/** FNV-1a, 64 bits: the desktop app's, so that a project starts from the same colour and icon there. */
function place(key: string, of: number): number {
  let h = 0xcbf29ce484222325n
  for (const b of new TextEncoder().encode(key)) h = BigInt.asUintN(64, (h ^ BigInt(b)) * 0x100000001b3n)
  return Number(h % BigInt(of))
}

/**
 * What each key was given on this device, so that it stays and no two share one while another is free.
 * A key without one takes the place it prefers or, going round from there, the least used.
 */
class Given {
  private readonly held: Record<string, number>
  constructor(private readonly store: string, private readonly of: number) {
    let kept: unknown
    try {
      kept = JSON.parse(localStorage.getItem(store) ?? '{}')
    } catch {
      kept = undefined
    }
    this.held = kept && typeof kept === 'object' && !Array.isArray(kept) ? (kept as Record<string, number>) : {}
  }
  /** `used`: the places of what is on the screen beside it. */
  take(key: string, prefer: string, beside: string[]): number {
    const has = this.held[key]
    const used = Array<number>(this.of).fill(0)
    for (const k of beside) if (k !== key && this.held[k] !== undefined) used[this.held[k]! % this.of]!++
    // Two can have been given the same before they stood side by side: the later one then moves, once.
    const clash = () => used.includes(0) && beside.slice(0, beside.indexOf(key)).some((k) => this.held[k] !== undefined && this.held[k]! % this.of === has)
    if (typeof has === 'number' && !clash()) return has % this.of
    const from = place(prefer, this.of)
    const round = Array.from({ length: this.of }, (_, i) => (from + i) % this.of)
    const at = round.reduce((best, i) => (used[i]! < used[best]! ? i : best), from)
    this.held[key] = at
    try {
      localStorage.setItem(this.store, JSON.stringify(this.held))
    } catch {
      // No storage: it holds until the page is left.
    }
    return at
  }
}
const colours = new Given('agent-mesh.rail.colours', COLOURS.length)
const icons = new Given('agent-mesh.rail.icons', PROJECT_ICONS.length)
const leadIcons = new Given('agent-mesh.rail.lead-icons', LEAD_ICONS.length)

/** Nothing runs in it, nothing waits and the user did not ask to keep it in sight. */
export const isQuiet = (p: Project) => p.leads.length === 0 && p.also.length === 0 && p.needs === 0 && !p.shown

const tone = (n: number | 'quiet') => ({ '--rail-tone': `var(--tone-${n})`, '--rail-tint': `var(--tint-${n})` }) as CSSProperties

/** The project's colours, for the element everything of it is in: `tone` and `tint` classes read them. */
export function toneStyle(p: Project | undefined, all: Project[]): CSSProperties {
  if (!p) return tone('quiet')
  const chosen = COLOURS.indexOf(p.colour as (typeof COLOURS)[number])
  if (chosen >= 0) return tone(chosen)
  return isQuiet(p) ? tone('quiet') : tone(colours.take(p.key, p.key, all.filter((o) => !isQuiet(o)).map((o) => o.key).sort()))
}

export const projectIcon = (p: Project, all: Project[]): LucideIcon => PROJECT_ICONS[icons.take(p.key, p.repo ? repoName(p.repo) : p.name, all.map((o) => o.key).sort())]!

/** A lead's icon, given per project, the oldest lead's first. */
export function leadIcon(l: Lead, p: Project | undefined): LucideIcon {
  if (l.run.setup) return Waypoints
  const beside = [...(p?.leads ?? [])].sort((a, b) => a.created - b.created).map((x) => x.run.id)
  for (const id of beside) leadIcons.take(id, id, beside)
  return LEAD_ICONS[leadIcons.take(l.run.id, l.run.id, beside)]!
}

export function roleIcon(a: Agent): LucideIcon {
  switch (a.role) {
    case AgentRole.RESEARCHER: return Search
    case AgentRole.REVIEWER: return ScanEye
    case AgentRole.ASKER: return MessageCircleQuestionMark
    case AgentRole.ROOT: return Terminal
    default: return a.phase === AgentPhase.PLANNING ? ListChecks : Hammer
  }
}

export type Badge = 'need' | 'done' | 'pause' | 'failed' | 'stopped' | 'later' | 'idle'
export const BADGE_WORD: Record<Badge, string> = { need: 'Needs you', done: 'Finished', pause: 'At a limit', failed: 'Failed', stopped: 'Stopped', later: 'Waiting', idle: 'Idle' }

export interface Status {
  badge?: Badge
  /** Its ring turns. How activity shows is being redesigned: only this and `parts/disc.tsx` know of it. */
  working: boolean
}

export function statusOf(a: Agent, v: View | undefined, lead: boolean): Status {
  // A ring would claim work of an agent nothing was heard from.
  const working = v?.bucket === 'working' && a.state !== AgentState.UNKNOWN
  const badge = ((): Badge | undefined => {
    if (v?.stage === 'needs' || v?.bucket === 'needs') return 'need'
    if (v?.cutShort) return 'stopped'
    if (a.state === AgentState.LIMITED) return 'pause'
    switch (v?.bucket) {
      case 'failed': return 'failed'
      case 'done': return 'done'
      case 'later': return 'later'
      case 'idle': return lead ? 'idle' : undefined
      default: return undefined
    }
  })()
  return { badge, working }
}

/** The order of a project's leads: what needs the user, what is idle, what goes on, then the rest. */
export function rank(l: Lead, v: View | undefined): number {
  if (l.needs > 0 || v?.stage === 'needs') return 0
  if (v?.bucket === 'idle') return 1
  return v?.bucket === 'working' || v?.bucket === 'later' || v?.bucket === 'review' ? 2 : 3
}
