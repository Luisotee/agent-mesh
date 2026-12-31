import { X } from 'lucide-react'
import { useEffect, useState } from 'react'
import { create } from 'zustand'
import { endProjectStart, listProjectStarts, setLanguage, startProject } from '@/actions'
import { useApp, useHostState } from '@/context'
import { choiceKey, saveChoice, type Choice } from '@/drafts'
import { PlaceKind, ProjectStartState, type ProjectStart } from '@/gen/agentmesh/v1/mesh_pb'
import { AgentRole } from '@/gen/agentmesh/v1/types_pb'
import { splitImages } from '@/attachments'
import type { AppModel, HostRuntime } from '@/model'
import { refusal } from '@/models'
import { Action, IconButton } from '../parts/bits'
import { Working } from '../parts/disc'
import { go, routeNow } from '../router'
import { waitWords } from '../words'
import { t } from '@/lang'

/**
 * The starts the host goes on with by itself, by computer: a project being cloned or made for a lead, and an agent that waits
 * for room. The host keeps the message, so a closed page loses nothing: they are read once when a computer is reached, then
 * each second while one is at work (every four while all of them wait).
 */
export const starts = create<{ by: Record<string, ProjectStart[]> }>(() => ({ by: {} }))
/** What was picked for a start that its project takes once it is there: the dictation language, and what its lead runs on. */
interface Picked { language: string; choice?: Choice }
/** Those begun on this page: their lead opens by itself. */
const mine = new Map<string, Picked>()
const NONE: ProjectStart[] = []

/** Whether the host is at a start now, on any computer. */
export const useStarting = () => starts((s) => Object.values(s.by).some((l) => l.some(atWork)))
export const atWork = (s: ProjectStart) => s.state === ProjectStartState.PREPARING || s.state === ProjectStartState.STARTING || s.state === ProjectStartState.WAITING
/** One more agent for a run, rather than a lead or a chat. */
export const isWorker = (s: ProjectStart) => s.lead?.role === AgentRole.WORKER
const put = (hostId: string, list: ProjectStart[]) => starts.setState((s) => ({ by: { ...s.by, [hostId]: list } }))
const of = (hostId: string) => starts.getState().by[hostId] ?? NONE

export function followStarts(host: HostRuntime, start: ProjectStart, picked: Picked = { language: '' }) {
  mine.set(start.id, picked)
  put(host.info.id, [...of(host.info.id).filter((s) => s.id !== start.id && (isWorker(start) || s.runId !== start.runId)), start])
}

const forget = (host: HostRuntime, id: string) => put(host.info.id, of(host.info.id).filter((s) => s.id !== id))

/** Keeps one computer's starts up to date. */
export function Starts({ host }: { host: HostRuntime }) {
  const app = useApp()
  const can = useHostState(host, (s) => s.conn.kind === 'ready' && !!s.daemon?.capabilities.includes('project_start'))
  // How often to look: each second while the host works at one, seldom while all of them only wait.
  const every = starts((s) => {
    const busy = (s.by[host.info.id] ?? NONE).filter(atWork)
    return busy.length === 0 ? 0 : busy.every((b) => b.state === ProjectStartState.WAITING) ? 4000 : 1000
  })
  useEffect(() => {
    if (!can) return
    let live = true
    const read = async () => {
      const { starts: list } = await listProjectStarts(host.client)
      if (!live) return
      for (const s of list) {
        const picked = mine.get(s.id)
        if (s.state !== ProjectStartState.DONE || !picked) continue
        // Once it is done the row no longer says what was asked: the one seen before does.
        const before = of(host.info.id).find((o) => o.id === s.id)
        mine.delete(s.id)
        if (picked.language) void setLanguage(host.client, { agent: s.agentId }, picked.language).catch(() => {})
        if (picked.choice && s.place?.path) saveChoice(choiceKey({ hostId: host.info.id, repo: s.place.path }), picked.choice)
        opened(app, host, s, !!before && isWorker(before))
      }
      put(host.info.id, list.filter((s) => s.state !== ProjectStartState.DONE))
    }
    void read().catch(() => {})
    const timer = every ? setInterval(() => void read().catch(() => {}), every) : undefined
    return () => {
      live = false
      clearInterval(timer)
    }
  }, [app, host, can, every])
  return null
}

/** Its agent is there: it opens when the user still looks at where they started it, else a line says so. */
function opened(app: AppModel, host: HostRuntime, s: ProjectStart, worker: boolean) {
  const group = !s.place?.path
  if (s.place) app.toggleHidden(host.info.id, group ? `group:${s.place.name}` : s.place.path, false)
  const route = routeNow()
  const there = worker ? route.at === 'new' && route.run === s.runId : route.at === 'new-project' || (route.at === 'new' && !route.run)
  if (there) go({ at: 'agent', host: host.info.id, agent: s.agentId })
  else if (worker) app.notify(t('The agent has started'))
  else app.notify(t('The lead in {project} has started', { project: s.place?.name ?? t('the new project') }))
}

const doing = (s: ProjectStart) => {
  const name = s.place?.owner ? `${s.place.owner}/${s.place.name}` : (s.place?.name ?? '')
  if (s.state === ProjectStartState.FAILED) return t('{name} didn’t start', { name })
  if (s.state === ProjectStartState.WAITING) return s.lead?.role === AgentRole.ROOT && !s.lead.plain ? t('Waiting to start the lead in {name}', { name }) : t('Waiting to start an agent in {name}', { name })
  if (s.state === ProjectStartState.STARTING) return t('Starting the lead in {name}', { name })
  return s.place?.kind === PlaceKind.REMOTE ? t('Cloning {name}', { name }) : s.place?.kind === PlaceKind.NEW ? t('Making {name}', { name }) : t('Making the first commit of {name}', { name })
}

/** A start on its way, on the page it was begun from. `onBack` takes the message and its files back into the box; `onEdit` puts its place back. */
export function StartCard({ host, start: s, onBack, onEdit }: { host: HostRuntime; start: ProjectStart; onBack: (message: string) => void; onEdit?: () => void }) {
  const app = useApp()
  const [busy, setBusy] = useState(false)
  const failed = s.state === ProjectStartState.FAILED
  const waiting = s.state === ProjectStartState.WAITING
  const message = s.lead ? s.lead.task || s.lead.prompt : ''
  const act = (run: () => Promise<unknown>) => {
    setBusy(true)
    void run().catch((e: unknown) => app.notify(refusal(e), 'error')).finally(() => setBusy(false))
  }
  // Taken back to be edited, its run stays: the files are there.
  const end = (edit: boolean) => act(async () => {
    await endProjectStart(host.client, s.id, edit)
    forget(host, s.id)
    if (!edit) return
    if (message) onBack(message)
    onEdit?.()
  })
  const again = () => act(async () => {
    const p = s.place!
    const at = p.kind === PlaceKind.REMOTE ? { url: p.url, name: p.name } : p.kind === PlaceKind.NEW ? { name: p.shownPath || p.name, github: s.github, expectedPath: p.path } : { path: p.path }
    const { start } = await startProject(host.client, { ...at, lead: s.lead! })
    if (start) followStarts(host, start, mine.get(s.id))
  })
  const said = splitImages(message).text
  const [why, numbers] = waiting && s.wait ? waitWords(s.wait) : ['', '']
  const then = s.lead?.role === AgentRole.ROOT && !s.lead.plain ? t('The lead starts by itself once there is room.') : t('The agent starts by itself once there is room.')
  return (
    <section aria-label={doing(s)} className="flex flex-col gap-3 rounded-2xl bg-secondary p-4">
      <div className="flex items-start gap-3">
        {!failed && <span className="relative mt-0.5 size-7 shrink-0"><Working size={28} /></span>}
        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
          <h2 role="status" className="text-[15px] font-bold">{doing(s)}</h2>
          {waiting && <p className="text-[13px] text-muted-foreground">{why} {then}</p>}
          {numbers && <p className="text-[13px] text-muted-foreground tabular-nums">{numbers}</p>}
          {!waiting && (failed ? s.error : s.detail) && <p className={failed ? 'text-sm text-destructive' : 'truncate text-[13px] text-muted-foreground tabular-nums'}>{failed ? s.error : s.detail}</p>}
          {said && <p className="truncate text-[13px] text-muted-foreground">{said}</p>}
        </div>
        {!failed && s.percent > 0 && <span className="text-sm font-bold tabular-nums">{s.percent}%</span>}
        {waiting && <Action disabled={busy} onClick={() => end(true)}>{t('Edit')}</Action>}
        {(waiting || s.state === ProjectStartState.PREPARING) && <IconButton icon={X} label={t('Cancel')} disabled={busy} onClick={() => end(false)} className="-my-1.5" />}
      </div>
      {!failed && s.percent > 0 && (
        <div role="progressbar" aria-label={doing(s)} aria-valuenow={s.percent} className="h-1 overflow-hidden rounded-full bg-disc"><div className="h-full origin-left bg-foreground transition-transform duration-500 ease-out" style={{ transform: `scaleX(${s.percent / 100})` }} /></div>
      )}
      {failed && (
        <div className="flex gap-2">
          <Action fill="accent" disabled={busy || !s.lead || !s.place || s.place.kind === PlaceKind.FOLDER} onClick={again}>{t('Try again')}</Action>
          <Action disabled={busy} onClick={() => end(true)}>{t('Edit')}</Action>
          <IconButton icon={X} label={t('Forget it, with its message')} disabled={busy} onClick={() => end(false)} className="ml-auto" />
        </div>
      )}
    </section>
  )
}
