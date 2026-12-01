import type { OverviewSince, RunOverview } from './gen/agentmesh/v1/mesh_pb'

/**
 * The run overview's few counts and sentences, pure over the host's `RunOverview`. The host derives the overview
 * (`GetRunOverview`); nothing here asks it for anything.
 */
export interface OverviewCounts {
  /** Things that wait on the user: what the lead can do itself (its workers' plans, questions and tool prompts) is left out. */
  needs: number
  /** Agents starting or working. */
  working: number
  /** Agents failed, lost, limited or in error. */
  trouble: number
  /** Pull requests merged (a closed one is done too, in the section, but not merged). */
  merged: number
}

export function overviewCounts(o: Pick<RunOverview, 'needsYou' | 'working' | 'trouble' | 'donePrs'>): OverviewCounts {
  return { needs: o.needsYou.filter((w) => w.forUser).length, working: o.working.length, trouble: o.trouble.length, merged: o.donePrs.filter((p) => p.pullRequest?.state === 'merged').length }
}

/** "2 working · 3 merged · 1 needs you", for a card or a header; empty when nothing of it is non-zero. */
export function countsLine(c: OverviewCounts): string {
  return [
    c.working > 0 ? `${c.working} working` : '',
    c.merged > 0 ? `${c.merged} merged` : '',
    c.trouble > 0 ? `${c.trouble} in trouble` : '',
    c.needs > 0 ? `${c.needs} ${c.needs === 1 ? 'needs' : 'need'} you` : '',
  ]
    .filter(Boolean)
    .join(' · ')
}

/**
 * What happened since the device last looked, as one line: "Since 14:02: 2 merged, 1 failed, 1 waits on you". Empty
 * when nothing happened, or the host gave no `since` (the device named no cursor).
 */
export function sinceText(since: OverviewSince | undefined, at: number | undefined): string {
  if (!since || !at) return ''
  const parts: Array<[number, string]> = [
    [since.merged, 'merged'],
    [since.closed, 'closed'],
    [since.started, 'started'],
    [since.done, 'done'],
    [since.failed, 'failed'],
  ]
  const said = parts.filter(([n]) => n > 0).map(([n, word]) => `${n} ${word}`)
  if (said.length === 0) return ''
  const time = new Date(at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  return `Since ${time}: ${said.join(', ')}`
}

/** How stale the headline may be: "3 events since the headline"; empty when the lead is up to date. */
export function staleText(events: number): string {
  if (events <= 0) return ''
  return `${events} ${events === 1 ? 'event' : 'events'} since the headline`
}
