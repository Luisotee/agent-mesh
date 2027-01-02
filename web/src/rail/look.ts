import { AppWindow, Archive, Briefcase, Bug, Clapperboard, Compass, Feather, Flame, FlaskConical, Footprints, Hammer, Laptop, Leaf, ListChecks, MapPinned, MessageCircleQuestionMark, MessageSquare, Puzzle, Rocket, ScanEye, Scissors, Search, Shield, ShoppingBag, Smartphone, Sparkles, Sprout, SquareKanban, Terminal, Truck, Waypoints, type LucideIcon } from 'lucide-react'
import type { CSSProperties } from 'react'
import { exitKind, oneKey, repoName } from '@/derive'
import { AgentPhase, AgentRole, AgentState, AgentStep, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { leadAgents, type Lead, type Lists, type Project, type View } from './lists'
import { COLOURS } from './theme'
import { en } from '@/lang'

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
    const all = Object.entries(kept && typeof kept === 'object' && !Array.isArray(kept) ? (kept as Record<string, number>) : {})
    // What the leads' `C:/x` had stands over what its double `C:\x` was given.
    const slashed = ([k]: [string, number]) => oneKey(k) !== k
    this.held = Object.fromEntries([...all.filter((e) => !slashed(e)), ...all.filter(slashed)].map(([k, at]) => [oneKey(k), at]))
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

/** Nothing runs in it, nothing waits and the user did not ask to keep it in sight. One in a super project is in sight with it. */
export const isQuiet = (p: Project) => !p.general && !p.group && !p.within && p.leads.length === 0 && p.also.length === 0 && p.needs === 0 && !p.shown

/** Which of the colours a project wears; a super project its first repo's, unless the user gave it one. */
function colourOf(p: Project, all: Project[]): number | 'quiet' {
  const chosen = COLOURS.indexOf(p.colour as (typeof COLOURS)[number])
  if (chosen >= 0) return chosen
  if (p.parts[0]) return colourOf(p.parts[0], all)
  return isQuiet(p) ? 'quiet' : colours.take(p.key, p.key, all.filter((o) => !isQuiet(o) && !o.group).map((o) => o.key).sort())
}

/** A lead across repos is filled with the colours of them all, a slice each. */
function slices(p: Project, all: Project[]): string {
  const step = 360 / p.parts.length
  // lang:ok: CSS conic-gradient
  return `conic-gradient(${p.parts.map((x, i) => `var(--tone-${colourOf(x, all)}) ${i * step}deg ${(i + 1) * step}deg`).join(', ')})`
}

/** The project's colours, for the element everything of it is in: `tone` and `tint` classes read them. */
export function toneStyle(p: Project | undefined, all: Project[]): CSSProperties {
  const n = p ? colourOf(p, all) : 'quiet'
  return { '--rail-tone': `var(--tone-${n})`, '--rail-tint': `var(--tint-${n})`, '--rail-lead': p?.parts.length ? slices(p, all) : `var(--tone-${n})` } as CSSProperties
}

export const projectIcon = (p: Project, all: Project[]): LucideIcon => p.general ? Waypoints : PROJECT_ICONS[icons.take(p.key, p.repo ? repoName(p.repo) : p.name, all.map((o) => o.key).sort())]!

/** A lead's icon, given per project, the oldest lead's first. */
export function leadIcon(l: Lead, p: Project | undefined): LucideIcon {
  // The Operator of an older host is in no project.
  if (l.run.setup && !p) return Waypoints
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

export type Badge = 'need' | 'working' | 'done' | 'pause' | 'failed' | 'stopped' | 'later' | 'idle'
export const BADGE_WORD: Record<Badge, string> = { need: en('Needs you'), working: en('Working'), done: en('Finished'), pause: en('At a limit'), failed: en('Failed'), stopped: en('Stopped'), later: en('Waiting'), idle: en('Idle') }

export interface Status {
  badge?: Badge
  /** Something of it runs, so its disc is lit. */
  working: boolean
}

export function statusOf(a: Agent, v: View | undefined, lead: boolean): Status {
  // A lit disc would claim work of an agent nothing was heard from.
  const working = v?.bucket === 'working' && a.state !== AgentState.UNKNOWN
  const badge = ((): Badge | undefined => {
    if (v?.stage === 'needs' || v?.bucket === 'needs') return 'need'
    if (v?.cutShort) return 'stopped'
    if (a.state === AgentState.LIMITED) return 'pause'
    switch (v?.bucket) {
      case 'failed': return 'failed'
      // An ended agent's bucket is Done however it ended: the word beside it says which (`lastWord`).
      case 'done': {
        const exit = a.state === AgentState.EXITED ? exitKind(a) : undefined
        return v.stage === 'failed' || exit === 'failed' ? 'failed' : exit === 'stopped' ? 'stopped' : 'done'
      }
      case 'later': return 'later'
      case 'idle': return lead ? 'idle' : undefined
      default: return undefined
    }
  })()
  return { badge, working }
}

/** Whether a lead or anyone of its team works; what an agent left running after its report doesn't count. */
export const teamWorks = (l: Lead, lists: Lists): boolean => leadAgents(l).some((a) => !lists.views[a.id]?.leftover && statusOf(a, lists.views[a.id], a === l.agent).working)

/** What a lead is at, as its badge says it; its team's work counts as its own. */
export type LeadAt = 'asks' | 'failed' | 'working' | 'held' | 'waiting' | 'idle'

export function leadAt(l: Lead, lists: Lists): LeadAt {
  const v = l.agent && lists.views[l.agent.id]
  // The lists put a lead at a limit with the failed ones; it goes on by itself.
  const held = l.agent?.state === AgentState.LIMITED
  if (l.needs > 0 || v?.stage === 'needs') return 'asks'
  if (v?.bucket === 'failed' && !held) return 'failed'
  if (teamWorks(l, lists)) return 'working'
  if (held) return 'held'
  return v?.bucket === 'later' ? 'waiting' : 'idle'
}

/** The part of its task a worker is at; only a worker's task has parts. The host says it from the review on, the phase before. */
export const stepOf = (a: Agent): AgentStep | undefined => (a.role === AgentRole.WORKER ? Math.max(a.step, a.phase === AgentPhase.PLANNING ? AgentStep.PLAN : AgentStep.BUILD) : undefined)

/** What a lead is at (0: needs the user), for the counts and the needs test: the list order is by when the user last wrote to the lead (`ranked`). */
export function rank(l: Lead, v: View | undefined): number {
  if (l.needs > 0 || v?.stage === 'needs') return 0
  if (v?.bucket === 'idle') return 1
  return v?.bucket === 'working' || v?.bucket === 'later' || v?.bucket === 'review' ? 2 : 3
}
