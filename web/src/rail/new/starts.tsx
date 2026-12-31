import { X } from 'lucide-react'
import { useEffect, useState } from 'react'
import { create } from 'zustand'
import { endProjectStart, listProjectStarts, setLanguage, startProject } from '@/actions'
import { useApp, useHostState } from '@/context'
import { choiceKey, saveChoice, type Choice } from '@/drafts'
import { PlaceKind, ProjectStartState, type ProjectStart } from '@/gen/agentmesh/v1/mesh_pb'
import { splitImages } from '@/attachments'
import type { AppModel, HostRuntime } from '@/model'
import { refusal } from '@/models'
import { Action, IconButton } from '../parts/bits'
import { Working } from '../parts/disc'
import { go, routeNow } from '../router'
import { t } from '@/lang'

/**
 * The projects being cloned or made for a lead, by computer. The host does the work and keeps the message, so a closed page
 * loses nothing: they are read once when a computer is reached, then each second while one is at work.
 */
export const starts = create<{ by: Record<string, ProjectStart[]> }>(() => ({ by: {} }))
/** What was picked for a start that its project takes once it is there: the dictation language, and what its lead runs on. */
interface Picked { language: string; choice?: Choice }
/** Those begun on this page: their lead opens by itself. */
const mine = new Map<string, Picked>()
const NONE: ProjectStart[] = []

/** Whether a project is being cloned or made for a lead now, on any computer. */
export const useStarting = () => starts((s) => Object.values(s.by).some((l) => l.some(atWork)))
export const atWork = (s: ProjectStart) => s.state === ProjectStartState.PREPARING || s.state === ProjectStartState.STARTING
const put = (hostId: string, list: ProjectStart[]) => starts.setState((s) => ({ by: { ...s.by, [hostId]: list } }))
const of = (hostId: string) => starts.getState().by[hostId] ?? NONE

export function followStarts(host: HostRuntime, start: ProjectStart, picked: Picked = { language: '' }) {
  mine.set(start.id, picked)
  put(host.info.id, [...of(host.info.id).filter((s) => s.id !== start.id && s.runId !== start.runId), start])
}

const forget = (host: HostRuntime, id: string) => put(host.info.id, of(host.info.id).filter((s) => s.id !== id))

/** Keeps one computer's starts up to date. */
export function Starts({ host }: { host: HostRuntime }) {
  const app = useApp()
  const can = useHostState(host, (s) => s.conn.kind === 'ready' && !!s.daemon?.capabilities.includes('project_start'))
  const busy = starts((s) => (s.by[host.info.id] ?? NONE).some(atWork))
  useEffect(() => {
    if (!can) return
    let live = true
    const read = async () => {
      const { starts: list } = await listProjectStarts(host.client)
      if (!live) return
      for (const s of list) {
        const picked = mine.get(s.id)
        if (s.state !== ProjectStartState.DONE || !picked) continue
        mine.delete(s.id)
        if (picked.language) void setLanguage(host.client, { agent: s.agentId }, picked.language).catch(() => {})
        if (picked.choice && s.place?.path) saveChoice(choiceKey({ hostId: host.info.id, repo: s.place.path }), picked.choice)
        opened(app, host, s)
      }
      put(host.info.id, list.filter((s) => s.state !== ProjectStartState.DONE))
    }
    void read().catch(() => {})
    const timer = busy ? setInterval(() => void read().catch(() => {}), 1000) : undefined
    return () => {
      live = false
      clearInterval(timer)
    }
  }, [app, host, can, busy])
  return null
}

/** Its lead is there: it opens when the user still looks at where they started it, else a line says so. */
function opened(app: AppModel, host: HostRuntime, s: ProjectStart) {
  if (s.place?.path) app.toggleHidden(host.info.id, s.place.path, false)
  if (routeNow().at === 'new' || routeNow().at === 'new-project') go({ at: 'agent', host: host.info.id, agent: s.agentId })
  else app.notify(t('The lead in {project} has started', { project: s.place?.name ?? t('the new project') }))
}

const doing = (s: ProjectStart) => {
  const name = s.place?.owner ? `${s.place.owner}/${s.place.name}` : (s.place?.name ?? '')
  if (s.state === ProjectStartState.FAILED) return t('{name} didn’t start', { name })
  if (s.state === ProjectStartState.STARTING) return t('Starting the lead in {name}', { name })
  return s.place?.kind === PlaceKind.REMOTE ? t('Cloning {name}', { name }) : s.place?.kind === PlaceKind.NEW ? t('Making {name}', { name }) : t('Making the first commit of {name}', { name })
}

/** A project on its way, on the New lead page. `onBack` takes the message back into the box; `onEdit` puts its place back. */
export function StartCard({ host, start: s, onBack, onEdit }: { host: HostRuntime; start: ProjectStart; onBack: (text: string) => void; onEdit?: () => void }) {
  const app = useApp()
  const [busy, setBusy] = useState(false)
  const failed = s.state === ProjectStartState.FAILED
  const act = (run: () => Promise<unknown>) => {
    setBusy(true)
    void run().catch((e: unknown) => app.notify(refusal(e), 'error')).finally(() => setBusy(false))
  }
  const end = () => act(async () => {
    await endProjectStart(host.client, s.id)
    forget(host, s.id)
    // The files went with the run; the words are the user's to send again.
    if (s.lead?.task) onBack(splitImages(s.lead.task).text)
    onEdit?.()
  })
  const again = () => act(async () => {
    const p = s.place!
    const at = p.kind === PlaceKind.REMOTE ? { url: p.url, name: p.name } : p.kind === PlaceKind.NEW ? { name: p.shownPath || p.name, github: s.github, expectedPath: p.path } : { path: p.path }
    const { start } = await startProject(host.client, { ...at, lead: s.lead! })
    if (start) followStarts(host, start, mine.get(s.id))
  })
  const said = s.lead ? splitImages(s.lead.task).text : ''
  return (
    <section aria-label={doing(s)} className="flex flex-col gap-3 rounded-2xl bg-secondary p-4">
      <div className="flex items-start gap-3">
        {!failed && <span className="relative mt-0.5 size-7 shrink-0"><Working size={28} /></span>}
        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
          <h2 role="status" className="text-[15px] font-bold">{doing(s)}</h2>
          {(failed ? s.error : s.detail) && <p className={failed ? 'text-sm text-destructive' : 'truncate text-[13px] text-muted-foreground tabular-nums'}>{failed ? s.error : s.detail}</p>}
          {said && <p className="truncate text-[13px] text-muted-foreground">{said}</p>}
        </div>
        {!failed && s.percent > 0 && <span className="text-sm font-bold tabular-nums">{s.percent}%</span>}
        {s.state === ProjectStartState.PREPARING && <IconButton icon={X} label={t('Cancel')} disabled={busy} onClick={end} className="-my-1.5" />}
      </div>
      {!failed && s.percent > 0 && (
        <div role="progressbar" aria-label={doing(s)} aria-valuenow={s.percent} className="h-1 overflow-hidden rounded-full bg-disc"><div className="h-full origin-left bg-foreground transition-transform duration-500 ease-out" style={{ transform: `scaleX(${s.percent / 100})` }} /></div>
      )}
      {failed && (
        <div className="flex gap-2">
          <Action fill="accent" disabled={busy || !s.lead || !s.place || s.place.kind === PlaceKind.FOLDER} onClick={again}>{t('Try again')}</Action>
          <Action disabled={busy} onClick={end}>{t('Edit')}</Action>
        </div>
      )}
    </section>
  )
}
