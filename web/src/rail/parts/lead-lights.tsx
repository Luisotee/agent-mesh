import { useEffect, useRef, type RefObject } from 'react'
import { create } from 'zustand'
import { useShallow } from 'zustand/react/shallow'
import { t } from '@/lang'
import { cn } from '@/lib/utils'
import { onFold } from '../groups'
import type { Project } from '../lists'
import { toneStyle } from '../look'
import type { HostLists } from '../use'
import { leadTitle } from '../words'
import { AT_ONCE, OLD_MS, comet, travel, type Leg, type Point } from './activity'

/**
 * The light that runs from one lead to another as it writes to it, over the rail (or the phone's tabs) and the list beside
 * it, with the trace it leaves for a few seconds (`app/crates/app/src/lead_lights.rs`). It draws into its own box, so a
 * message draws nothing again but the two rows' words. The rows say who they are with `data-lead`, the tiles with
 * `data-project`; nothing listens, moves or is measured while there is no trace.
 */

/** The `data-project` of the way to the projects that have no tile. */
export const MORE = 'more'
/** Traces at once, those with no light of their own among them. */
const TRACES = 6
/** How long a trace stays, from the start of its light, and what it takes to come, to settle and to go. */
const LASTS = 6000
const COMES = 250
const SETTLES = 400
const GOES = 600
/** How strong a trace is while its light runs, after it, with no light at all, and as one of too many. */
const FRESH = 0.82
const RESTS = 0.36
const STILL = 0.46
const EXTRA = 0.28

/** One end of a message: a lead, and the project it is in. */
interface End { agent: string; title: string; project: string; color: string; /** The tiles that can stand for it, the closest first. */ tiles: string[] }
/** Where an end is drawn, and which way it is scrolled off: it is then on that edge of its list. */
interface Spot { at: Point; row: boolean; list: Element; cut: Point; /** The top of its tile, when another stands on its right. */ over?: number }
interface Way { points: Point[]; cuts: [Point, Point]; lists: Element[] }
interface Flight { from: End; to: End; start: number; /** When its light arrives, in milliseconds; 0 has none. */ lands: number; /** One of too many: its trace is dashed. */ extra: boolean; path: string; way: Way; svg: SVGSVGElement; /** Ends its light, while it flies. */ light?: () => void; ends: number }

/** What a lead's row says of the last message to or from another. */
interface Told { with: string; color: string; out: boolean }
const told = create<Record<string, Told | undefined>>(() => ({}))

/** The word in a lead's row: with whom it just wrote. */
export function LeadSaid({ agent, className }: { agent: string; className?: string }) {
  const said = told((s) => s[agent])
  if (!said) return null
  return (
    <span className={cn('ml-auto flex max-w-[118px] shrink-0 items-center gap-1 rounded-full bg-soft px-1.5 text-[10.5px] leading-[15px] font-[650] text-foreground transition-opacity duration-200 ease-out motion-safe:starting:opacity-0', className)}>
      <span aria-hidden className="size-1.5 shrink-0 rounded-full" style={{ background: said.color }} />
      <span aria-hidden className="truncate">{said.out ? '→' : '←'} {said.with}</span>
      <span className="sr-only">{said.out ? t('Wrote to {name}', { name: said.with }) : t('Heard from {name}', { name: said.with })}</span>
    </span>
  )
}

function endOf(at: HostLists | undefined, projects: Project[], agent: string): End | undefined {
  for (const p of at?.lists.projects ?? []) {
    const lead = p.leads.find((l) => l.agent?.id === agent)
    if (lead) return { agent, title: leadTitle(lead, at!.lists), project: p.name, color: (toneStyle(p, projects) as Record<string, string>)['--rail-tone']!, tiles: [p.key, ...(p.within ? [p.within.key] : []), MORE] }
  }
  return undefined
}

/** Whether what stands in the grid beside a tile is in its way to the right. */
const walled = (tile: Element) => {
  const [li, next] = [tile.closest('li'), tile.closest('li')?.nextElementSibling]
  return !!li && !!next && Math.abs(li.getBoundingClientRect().top - next.getBoundingClientRect().top) < 1
}

const clamp = (v: number, low: number, high: number) => Math.max(low, Math.min(v, Math.max(low, high)))

function spotOf(root: HTMLElement, end: End, phone: boolean): Spot | undefined {
  const row = root.querySelector(`[data-lead="${CSS.escape(end.agent)}"]`)
  const disc = row?.querySelector('[data-disc]')?.getBoundingClientRect()
  const list = row?.closest('.overflow-y-auto')
  if (disc && list) {
    const [box, y] = [list.getBoundingClientRect(), disc.top + disc.height / 2]
    return { at: [disc.left, clamp(y, box.top + 2, box.bottom - 2)], row: true, list, cut: [0, y < box.top ? -1 : y > box.bottom ? 1 : 0] }
  }
  const tile = end.tiles.map((key) => root.querySelector(`[data-project="${CSS.escape(key)}"]`)).find((el) => el)
  const nav = tile?.closest('nav')
  if (!tile || !nav) return undefined
  const box = nav.getBoundingClientRect()
  if (phone) {
    const tab = tile.getBoundingClientRect()
    const x = tab.left + tab.width / 2
    return { at: [clamp(x, box.left + 8, box.right - 8), tab.bottom - 8], row: false, list: nav, cut: [x < box.left ? -1 : x > box.right ? 1 : 0, 0] }
  }
  const mark = tile.firstElementChild!.getBoundingClientRect()
  const over = walled(tile) ? tile.getBoundingClientRect().top : undefined
  const y = over === undefined ? mark.top + mark.height / 2 : mark.top
  const cut = y < box.top ? -1 : y > box.bottom ? 1 : 0
  return { at: [over === undefined ? mark.right : mark.left + mark.width / 2, clamp(y, box.top + 2, box.bottom - 2)], row: false, list: nav, cut: [0, cut], over: cut ? undefined : over }
}

/** Two leads of the open project along their list's edge; else by the seam at the rail's edge, or under the phone's tabs. */
function wayOf(root: HTMLElement, from: End, to: End, phone: boolean): Way | undefined {
  const [a, b] = [spotOf(root, from, phone), spotOf(root, to, phone)]
  const nav = root.querySelector('nav')?.getBoundingClientRect()
  if (!a || !b || !nav) return undefined
  const same = a.at[0] === b.at[0] && a.at[1] === b.at[1]
  // Both past the same edge: there is nothing between them to see.
  if (same || (a.list === b.list && (a.cut[0] || a.cut[1]) && a.cut[0] === b.cut[0] && a.cut[1] === b.cut[1])) return undefined
  const both = a.row && b.row
  const out = (s: Spot): Point[] => {
    if (phone) {
      const seam = nav.bottom - 2
      if (!s.row) return s.cut[0] ? [[s.at[0], seam]] : [s.at, [s.at[0], seam]]
      const gutter = root.getBoundingClientRect().left + Math.min(10, s.at[0] - root.getBoundingClientRect().left - 8)
      return [...(s.cut[1] ? [] : [s.at]), [gutter, s.at[1]], ...(both ? [] : [[gutter, seam] as Point])]
    }
    const bus = both ? nav.right + 7 : nav.right - 4
    if (s.cut[1]) return [[bus, s.at[1]]]
    return s.over === undefined ? [s.at, [bus, s.at[1]]] : [s.at, [s.at[0], s.over], [bus, s.over]]
  }
  const origin = root.getBoundingClientRect()
  const points = [...out(a), ...out(b).reverse()].map(([x, y]): Point => [Math.round((x - origin.left) * 2) / 2, Math.round((y - origin.top) * 2) / 2])
  return { points: points.filter((p, i) => i === 0 || p[0] !== points[i - 1]![0] || p[1] !== points[i - 1]![1]), cuts: [a.cut, b.cut], lists: [...new Set([a.list, b.list])] }
}

const legsOf = (points: Point[]) => points.slice(1).map((p, i): Leg => [points[i]!, p])
const drawn = (points: Point[]) => `M ${points.map((p) => p.join(' ')).join(' L ')}`

let made = 0
/** The trace: the sender's colour going over into the receiver's, with a dot at the receiver once the light is there. */
function trace(f: Pick<Flight, 'from' | 'to' | 'extra' | 'way'>): string {
  const { points, cuts } = f.way
  const [first, last] = [points[0]!, points.at(-1)!]
  const id = `lead-light-${++made}`
  // An end past the edge of its list is an arrow over that edge.
  const end = ([x, y]: Point, [cx, cy]: Point, r: number, color: string) => {
    if (!cx && !cy) return `<circle cx="${x}" cy="${y}" r="${r}" style="fill:${color}"/>`
    const wing = (side: number) => `${x - 5 * cx + 4 * side * Math.abs(cy)} ${y - 5 * cy + 4 * side * Math.abs(cx)}`
    // lang:ok a drawing
    return `<path d="M ${wing(-1)} L ${x} ${y} L ${wing(1)}" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" style="stroke:${color}"/>`
  }
  return `<defs><linearGradient id="${id}" gradientUnits="userSpaceOnUse" x1="${first[0]}" y1="${first[1]}" x2="${last[0]}" y2="${last[1]}"><stop style="stop-color:${f.from.color}"/><stop offset="1" style="stop-color:${f.to.color}"/></linearGradient></defs>
    <g><path d="${drawn(points)}" fill="none" stroke="url(#${id})" stroke-width="${f.extra ? 1.5 : 2}" stroke-linecap="round" stroke-linejoin="round"${f.extra ? ' stroke-dasharray="3 3"' : ''}/>${end(first, cuts[0], 2.2, f.from.color)}</g>
    <g>${end(last, cuts[1], 3.5, f.to.color)}</g>`
}

/** Draws the lights of one page; `view` is what is open on it, and a change of it ends them. */
export function LeadLights({ all, projects, view, phone = false }: { all: HostLists[]; projects: Project[]; view: string; phone?: boolean }) {
  const box = useRef<HTMLDivElement>(null)
  const now = useRef({ all, projects })
  useEffect(() => void (now.current = { all, projects }))
  // The same list while the hosts are the same.
  const hosts = useShallow((of: HostLists[]) => of.map((h) => h.host))(all)
  // lang:ok code
  useEffect(() => run(box as RefObject<HTMLDivElement>, now, phone), [hosts, view, phone])
  return <div ref={box} aria-hidden className="pointer-events-none absolute inset-0 z-30 overflow-hidden" />
}

function run(box: RefObject<HTMLDivElement>, now: RefObject<{ all: HostLists[]; projects: Project[] }>, phone: boolean): () => void {
  const root = box.current.parentElement!
  const flights = new Set<Flight>()
  const flying = () => [...flights].filter((f) => f.light)

  const end = (f: Flight) => {
    f.light?.()
    f.svg.remove()
    clearTimeout(f.ends)
    flights.delete(f)
    if (flights.size === 0) watch.disconnect()
  }
  const clear = () => flights.forEach(end)
  // A host that puts the rows in another order (a lead that is written to often goes to work, and changes its place), or one
  // more agent under a lead: the light and its trace go on, on the new way.
  const watch = new MutationObserver(() => {
    for (const f of flights) {
      const way = wayOf(root, f.from, f.to, phone)
      if (!way) end(f)
      else if (drawn(way.points) !== f.path) {
        f.light?.()
        f.way = way
        draw(f)
      }
    }
  })

  /** Draws a trace, and its light while that is under way, as they are at this moment. */
  const draw = (f: Flight) => {
    f.path = drawn(f.way.points)
    f.svg.innerHTML = trace(f)
    const [line, dot] = f.svg.querySelectorAll('g') as unknown as [SVGGElement, SVGGElement]
    if (still()) return void (line.style.opacity = `${STILL}`)
    const gone = performance.now() - f.start
    const rest = f.extra ? EXTRA : RESTS
    line.style.opacity = `${rest}`
    const fade = (el: Element, to: Keyframe[], timing: KeyframeAnimationOptions) => (el.animate(to, timing).currentTime = gone)
    if (f.lands > 0) {
      fade(line, [{ opacity: 0 }, { opacity: FRESH, offset: COMES / f.lands }, { opacity: FRESH }], { duration: f.lands })
      fade(line, [{ opacity: FRESH }, { opacity: rest }], { delay: f.lands, duration: SETTLES })
      fade(dot, [{ opacity: 0 }, { opacity: 0 }], { duration: f.lands })
    } else fade(line, [{ opacity: 0 }, { opacity: rest }], { duration: COMES })
    fade(line, [{ opacity: rest }, { opacity: 0 }], { delay: LASTS - GOES, duration: GOES, fill: 'forwards' })
    fade(dot, [{ opacity: 1 }, { opacity: 0 }], { delay: LASTS - GOES, duration: GOES, fill: 'forwards' })
    if (gone < f.lands) f.light = comet(box.current, legsOf(f.way.points), () => (f.light = undefined), { tail: f.from.color, glow: f.to.color, over: f.lands, gone })
  }

  const start = (from: End, to: End) => {
    const pair = (f: Flight) => f.from.agent === from.agent && f.to.agent === to.agent
    if (flying().some(pair)) return
    const way = wayOf(root, from, to, phone)
    const extra = !still() && flying().length >= AT_ONCE
    const lands = way && !still() && !extra ? travel(legsOf(way.points)) : 0
    say(from, to, lands)
    if (!way) return
    // The line is one for both directions.
    for (const f of flights) if (pair(f) || (f.from.agent === to.agent && f.to.agent === from.agent)) end(f)
    if (flights.size >= TRACES) return
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
    svg.setAttribute('class', 'absolute inset-0 size-full')
    const f: Flight = { from, to, extra, way, lands, path: '', svg, start: performance.now(), ends: 0 }
    box.current.append(svg)
    draw(f)
    f.ends = window.setTimeout(() => end(f), LASTS)
    flights.add(f)
    for (const list of way.lists) watch.observe(list, { childList: true, subtree: true, characterData: true })
  }

  const offs = now.current.all.map(({ host }) =>
    host.store.subscribe((s, was) => {
      const m = s.sent
      if (m === was.sent || !m?.from || !m.createdAt || was.messages[m.id] || m.from.id === m.toId || document.hidden) return
      if (Date.now() + s.clockSkewMs - Number(m.createdAt.seconds) * 1000 > OLD_MS) return
      const { all, projects } = now.current
      // One from a lead of another computer is told by the computer it went to; the sender's own copy names a lead that is not there.
      const sender = m.fromHostId ? all.find((h) => h.host.store.getState().daemon?.daemonId === m.fromHostId) : all.find((h) => h.host === host)
      const [from, to] = [endOf(sender, projects, m.from.id), endOf(all.find((h) => h.host === host), projects, m.toId)]
      if (from && to) start(from, to)
    }),
  )
  // What the user moves ends the lights: they would lie beside what they run between.
  const scrolled = (e: Event) => [...flights].some((f) => f.way.lists.includes(e.target as Element)) && clear()
  const hidden = () => document.hidden && clear()
  root.addEventListener('scroll', scrolled, true)
  window.addEventListener('resize', clear)
  document.addEventListener('visibilitychange', hidden)
  offs.push(onFold(clear))
  return () => {
    offs.forEach((off) => off())
    root.removeEventListener('scroll', scrolled, true)
    window.removeEventListener('resize', clear)
    document.removeEventListener('visibilitychange', hidden)
    clear()
  }
}

const still = () => matchMedia('(prefers-reduced-motion: reduce)').matches

/** The words come as the light arrives, and go with the trace. */
function say(from: End, to: End, lands: number) {
  // Two leads of one project are told apart by their titles; one end says it, or both rows would say the same.
  const near = from.tiles[0] === to.tiles[0]
  const word = (end: End, out: boolean): Told => ({ with: near ? end.title : end.project, color: end.color, out })
  const words: Record<string, Told> = { ...(!near && { [from.agent]: word(to, true) }), [to.agent]: word(from, false) }
  setTimeout(() => told.setState(words), lands)
  setTimeout(() => {
    const s = told.getState()
    told.setState(Object.fromEntries(Object.entries(words).filter(([id, w]) => s[id] === w).map(([id]) => [id, undefined])))
  }, LASTS)
}
