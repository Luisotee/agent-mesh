import { create } from 'zustand'
import { markSeen } from '@/actions'
import { tr } from '@/lang'
import type { HostRuntime } from '@/model'
import { isFailure } from './bell'
import { chime } from './chime'
import { routeNow } from './router'

/** The page's own notification of what a host told: one a lead, at most three, the rest in the bell (`app/crates/app/src/toast.rs`). */
export interface Card {
  /** The lead's run, or the notice's tag for one about no agent: a later one takes its place. */
  id: string
  host: HostRuntime
  agent: string
  run: string
  seq: bigint
  kind: string
  title: string
  body: string
  needs: boolean
  failed: boolean
  /** The host keeps it unread: read anywhere, it leaves this screen too. */
  kept: boolean
  count: number
  /** Counts its replacements: its time starts again. */
  turn: number
}

export type Sign = 'news' | 'failed' | 'asks'

/** `more`: news that came while the cards were full; the bell has it. */
export const cards = create<{ list: Card[]; more: number }>(() => ({ list: [], more: 0 }))
export const bellOpen = create<{ open: boolean }>(() => ({ open: false }))

export const MOST = 3

export const dismiss = (gone: (c: Card) => boolean): void =>
  cards.setState((s) => {
    const list = s.list.filter((c) => !gone(c))
    return list.length === s.list.length ? s : { list, more: list.length === 0 ? 0 : s.more }
  })

/** The sign of the most urgent card up for these runs of a host. */
export function signOf(list: Card[], host: string, runs: string[]): Sign | undefined {
  const up = list.filter((c) => c.host.info.id === host && c.run && runs.includes(c.run))
  return up.some((c) => c.needs) ? 'asks' : up.some((c) => c.failed) ? 'failed' : up.length > 0 ? 'news' : undefined
}

/** The page is in front of the user. */
export const inFront = (): boolean => document.visibilityState === 'visible' && document.hasFocus()

// When the user last did something here: a card shown to an empty chair was not seen.
let touched = -1e9
/** How long after their last move the user still counts as at the page. */
const HERE = 30_000
if (typeof window !== 'undefined')
  for (const event of ['pointermove', 'pointerdown', 'keydown', 'wheel'])
    window.addEventListener(event, () => ((touched = performance.now()), seeCards()), { capture: true, passive: true })

// When each was told: told again later, as a question comes back to the phone when the user leaves it unanswered.
const seen = new Map<string, number>() // lang:ok: generic type
const AGAIN = 60_000
/** Tells the hosts which of these notices the user has seen; 0 is none. */
export function see(host: HostRuntime, seqs: bigint[]): void {
  // A host that keeps no unread list knows nothing of seeing.
  if (!host.store.getState().unread) return
  const now = performance.now()
  const fresh = [...new Set(seqs)].filter((q) => q > 0n && now - (seen.get(`${host.info.id}/${q}`) ?? -AGAIN) >= AGAIN)
  if (fresh.length === 0) return
  fresh.forEach((q) => seen.set(`${host.info.id}/${q}`, now))
  markSeen(host.client, fresh).catch(() => fresh.forEach((q) => seen.delete(`${host.info.id}/${q}`)))
}
function seeCards(): void {
  const { list } = cards.getState()
  if (list.length === 0 || !inFront() || performance.now() - touched > HERE) return
  for (const c of list.slice(0, MOST)) see(c.host, [c.seq])
}

export interface Told {
  agent: string
  kind: string
  tag: string
  title: string
  body: string
  /** It is about something neither the chat nor the terminal shows, so it is said even on that agent. */
  elsewhere: boolean
  seq: bigint
  kept: boolean
  sound: boolean
}

/** Shows what a host told while the page is in front; false leaves it to the system's notification. */
export function show(host: HostRuntime, n: Told, head: { title: string; body: string; told: string }): boolean {
  if (!inFront()) return false
  const route = routeNow()
  if (!n.elsewhere && route.at === 'agent' && route.host === host.info.id && route.agent === n.agent) return true
  const s = host.store.getState()
  const run = s.agents[n.agent]?.runId ?? ''
  const needs = n.kind === 'input' || n.kind === 'plan' || n.kind === 'question' || (n.kind === 'ready' && s.waiting.some((w) => w.agentId === n.agent))
  const failed = isFailure(n.kind)
  if (n.sound) chime(needs ? 'needs' : failed ? 'failed' : 'news')
  // The open panel lists it.
  if (bellOpen.getState().open) return true
  const id = `${host.info.id}/${run || n.tag}`
  const card: Card = { id, host, agent: n.agent, run, seq: n.seq, kind: n.kind, title: head.title, body: head.body || tr(head.told), needs, failed, kept: n.kept, count: 1, turn: 0 }
  cards.setState((state) => {
    const had = state.list.find((c) => c.id === id)
    if (had) {
      // News never takes a question's place: the bell has it.
      if (had.needs && !needs) return state
      return { list: state.list.map((c) => (c === had ? { ...card, count: had.count + 1, turn: had.turn + 1 } : c)) }
    }
    if (!needs && state.list.length >= MOST) return { more: state.more + 1 }
    // Those that need the user are first; within each kind the older stay where they are.
    const at = needs ? state.list.findIndex((c) => !c.needs) : -1
    return { list: at < 0 ? [...state.list, card] : [...state.list.slice(0, at), card, ...state.list.slice(at)] }
  })
  seeCards()
  return true
}

bellOpen.subscribe((s) => {
  if (s.open) cards.setState({ list: [], more: 0 })
})
