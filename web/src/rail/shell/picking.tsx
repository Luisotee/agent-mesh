import { Dialog as Base } from '@base-ui/react/dialog'
import { Folder, Search } from 'lucide-react'
import { useState } from 'react'
import { listProjects } from '@/actions'
import { Checkbox } from '@/components/ui/choice'
import { useApp, useAppState } from '@/context'
import { cn } from '@/lib/utils'
import { refusal } from '@/models'
import { usePolled } from '@/polled'
import { addToGroup, groupAndName, shelf } from '../groups'
import type { Project } from '../lists'
import { isQuiet, projectIcon, toneStyle } from '../look'
import { isGroupFolder } from '@/derive'
import { hiddenKey } from '../menus'
import { Action } from '../parts/bits'
import { Tile } from '../parts/disc'
import { useLists, type HostLists } from '../use'
import { t, tn } from '@/lang'

/** "Group with…" and "Add projects…": what to put together, ticked in a list. Beside the rail on a wide window, a sheet on a phone. */
export function Picking() {
  const pick = shelf((s) => s.picking)
  const all = useLists()
  const at = all.find((h) => h.host.info.id === pick?.hostId)
  return (
    <Base.Root open={!!pick && !!at} onOpenChange={(o) => !o && shelf.setState({ picking: undefined })}>
      {pick && at && <Pick key={pick.project.key} at={at} project={pick.project} />}
    </Base.Root>
  )
}

interface Row { repo: string; name: string; project?: Project; note: string }

function Pick({ at, project: p }: { at: HostLists; project: Project }) {
  const app = useApp()
  const { host } = at
  const hidden = useAppState((s) => s.hidden[p.hostId])
  const [picked, setPicked] = useState<string[]>([])
  const [query, setQuery] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const onDisk = usePolled(async () => (await listProjects(host.client, '', true)).projects, `projects/${host.info.id}`, 60_000)
  const close = () => shelf.setState({ picking: undefined })

  const here = p.group ? p.parts.map((x) => x.repo) : [p.repo]
  const known = at.lists.projects.filter((x) => x.repo && !x.general && !here.includes(x.repo) && !isGroupFolder(x.repo, x.name))
  const note = (x: Project) => (x.within ? t('in {project}', { project: x.within.name }) : hidden?.includes(hiddenKey(x)) ? t('hidden') : x.leads.length > 0 ? tn('{n} lead', '{n} leads', x.leads.length) : isQuiet(x) ? t('nothing running') : t('idle'))
  const rows: Row[] = [
    ...known.map((x) => ({ repo: x.repo, name: x.name, project: x, note: note(x) })),
    ...(onDisk.value ?? []).filter((x) => !here.includes(x.path) && !known.some((k) => k.repo === x.path)).map((x) => ({ repo: x.path, name: x.name, note: t('no lead yet') })),
  ]
  const words = query.toLowerCase().split(/\s+/).filter(Boolean)
  const shown = rows.filter((r) => picked.includes(r.repo) || words.every((w) => `${r.name} ${r.repo}`.toLowerCase().includes(w)))
  const n = picked.length

  async function done() {
    if (busy || n === 0) return
    setBusy(true)
    try {
      if (p.group) await addToGroup(host, p.group, picked)
      else await groupAndName(host, [p, ...rows.filter((r) => picked.includes(r.repo))])
      close()
    } catch (e) {
      setError(refusal(e))
      setBusy(false)
    }
  }
  return (
    <Base.Portal>
      <Base.Backdrop className="fixed inset-0 z-40 bg-black/60 transition-opacity duration-150 data-ending-style:opacity-0 data-starting-style:opacity-0 motion-reduce:transition-none md:bg-black/30" />
      <Base.Popup
        initialFocus={(by) => by !== 'touch'}
        className={cn(
          'fixed z-50 flex flex-col gap-2 border bg-popover shadow-2xl outline-none',
          'max-md:inset-x-0 max-md:bottom-[var(--keyboard-inset,0px)] max-md:max-h-[75dvh] max-md:rounded-t-3xl max-md:border-x-0 max-md:border-b-0 max-md:px-4 max-md:pt-5 max-md:pb-[max(1rem,env(safe-area-inset-bottom))] max-md:transition-transform max-md:duration-250 max-md:ease-drawer max-md:data-ending-style:translate-y-full max-md:data-starting-style:translate-y-full',
          'md:top-[210px] md:left-[126px] md:max-h-[min(30rem,calc(100dvh-14rem))] md:w-[360px] md:rounded-2xl md:p-2 md:transition-opacity md:duration-150 md:data-ending-style:opacity-0 md:data-starting-style:opacity-0 motion-reduce:transition-none',
        )}
      >
        <Base.Title className="text-lg font-bold max-md:pb-1 md:sr-only">{p.group ? t('Add to {name}', { name: p.name }) : t('Group {name} with', { name: p.name })}</Base.Title>
        <label className="flex h-11 shrink-0 items-center gap-2.5 rounded-[10px] bg-background px-3">
          <Search aria-hidden className="size-4 text-muted-foreground" />
          <input type="search" aria-label={t("Search projects")} placeholder={t("Search projects")} value={query} onChange={(e) => setQuery(e.target.value)} className="min-w-0 flex-1 bg-transparent text-[15px] outline-none placeholder:text-muted-foreground" />
        </label>
        <ul className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
          {shown.map((r) => (
            <li key={r.repo} style={toneStyle(r.project, at.lists.projects)}>
              <label className="flex min-h-12 cursor-pointer items-center gap-3 rounded-[10px] px-2.5 py-1.5 hover:bg-soft">
                <Checkbox checked={picked.includes(r.repo)} onCheckedChange={(on) => (setError(''), setPicked((cur) => (on ? [...cur, r.repo] : cur.filter((x) => x !== r.repo))))} />
                {r.project ? <Tile icon={projectIcon(r.project, at.lists.projects)} size={34} /> : <span className="grid size-[34px] shrink-0 place-items-center rounded-[10px] bg-disc"><Folder aria-hidden className="size-4" /></span>}
                <span className="min-w-0 flex-1 truncate text-[15px] font-semibold" title={r.repo}>{r.name}</span>
                <span className="max-w-32 shrink-0 truncate text-[13px] text-muted-foreground">{r.note}</span>
              </label>
            </li>
          ))}
          {shown.length === 0 && <li className="px-3 py-4 text-sm text-muted-foreground">{onDisk.loading ? t('Reading the projects…') : query ? t('No project matches “{query}”.', { query }) : t('There is no other project on this computer.')}</li>}
        </ul>
        {n > 0 && ((p.group && p.leads.length > 0) || (!p.group && p.leads.length > 0)) && <p className="px-2 text-[13px] text-muted-foreground">{p.group ? t('Leads that already run keep the projects they started with.') : t('The leads of {name} stay where they are.', { name: p.name })}</p>}
        {error && <p role="alert" className="px-2 text-sm text-destructive">{error}</p>}
        <Action fill="accent" disabled={busy || n === 0} onClick={() => void done()} className="max-md:h-13 max-md:rounded-2xl max-md:text-base md:self-end">{p.group ? (n > 1 ? tn('Add {n} project', 'Add {n} projects', n) : t('Add')) : n > 0 ? tn('Group {n} project', 'Group {n} projects', n + 1) : t('Group')}</Action>
      </Base.Popup>
    </Base.Portal>
  )
}
