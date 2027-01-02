import { Dialog } from '@base-ui/react/dialog'
import { Popover } from '@base-ui/react/popover'
import { Command } from 'cmdk'
import { ChevronDown, FileWarning, Folder, FolderGit2, FolderSearch, Plus, Search, ShieldAlert } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { checkPlace, listPlaces } from '@/actions'
import { Input } from '@/components/ui/input'
import { useAppState } from '@/context'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import { PlaceKind, PlaceSource, type FirstCommit, type Place } from '@/gen/agentmesh/v1/mesh_pb'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { refusal } from '@/models'
import type { Project } from '../lists'
import { projectIcon, toneStyle } from '../look'
import { hiddenKey } from '../menus'
import { GroupTile, Tile } from '../parts/disc'
import { SwitchRow } from '../parts/form'
import type { HostLists } from '../use'
import { en, t, tn, tr } from '@/lang'

/** What is picked for a new lead: a project the host has, or a place it checked. */
export type Picked = { at: HostLists; project: Project } | { at: HostLists; ask: Asked }
/** A place to check: a folder, a git URL, or a new project (neither); `github`: a private GitHub repo for a new one. */
export interface Asked { path?: string; url?: string; name?: string; github?: boolean }

/** `unwritten`: a new project with no name and no message yet, so what the host would call it says nothing. `login`: the account a new project could go to on GitHub; empty hides the switch. */
export interface Checked { place?: Place; firstCommit?: FirstCommit; problem: string; loading: boolean; unwritten?: boolean; login: string }

/** A connected computer can make a new project for this device. */
export function canStartProject(host: HostRuntime): boolean {
  const s = host.store.getState()
  return s.conn.kind === 'ready' && !!s.daemon?.capabilities.includes('project_start') && s.daemon.actor?.class !== ActorClass.READ_ONLY_DEVICE
}

/** What the host says of a place, asked again when its name or, for a new project without one, the message changes. */
export function useChecked(host: HostRuntime | undefined, ask: Asked | undefined, task: string): Checked & { again: () => void } {
  const [said, setSaid] = useState<Checked & { key?: string }>({ problem: '', loading: false, login: '' })
  const [n, setN] = useState(0)
  const named = ask && (ask.path || ask.url || ask.name)
  const of = ask && host ? JSON.stringify([host.info.id, ask, named ? '' : task.trim().slice(0, 300)]) : undefined
  const typed = !named || !!ask?.name
  useEffect(() => {
    if (!of || !ask || !host) return
    let live = true
    setSaid((cur) => ({ ...cur, loading: true }))
    const timer = setTimeout(() => {
      checkPlace(host.client, { ...ask, task: named ? undefined : task }).then(
        (r) => live && setSaid({ key: of, place: r.place, firstCommit: r.firstCommit, problem: r.problem, loading: false, login: r.githubLogin }),
        (e: unknown) => live && setSaid({ key: of, problem: refusal(e), loading: false, login: '' }),
      )
    }, typed ? 350 : 0)
    return () => {
      live = false
      clearTimeout(timer)
    }
  }, [of, n])
  const unwritten = !!ask && !named && !task.trim()
  return { ...said, unwritten, loading: said.loading || said.key !== of, again: () => setN((x) => x + 1) }
}

const GITHUB = <svg aria-hidden viewBox="0 0 16 16" className="size-[18px] fill-current"><path d="M8 0c4.42 0 8 3.58 8 8a8.013 8.013 0 0 1-5.45 7.59c-.4.08-.55-.17-.55-.38 0-.27.01-1.13.01-2.2 0-.75-.25-1.23-.54-1.48 1.78-.2 3.65-.88 3.65-3.95 0-.88-.31-1.59-.82-2.15.08-.2.36-1.02-.08-2.12 0 0-.67-.22-2.2.82-.64-.18-1.32-.27-2-.27-.68 0-1.36.09-2 .27-1.53-1.03-2.2-.82-2.2-.82-.44 1.1-.16 1.92-.08 2.12-.51.56-.82 1.28-.82 2.15 0 3.06 1.86 3.75 3.64 3.95-.23.2-.44.55-.51 1.07-.46.21-1.61.55-2.33-.66-.15-.24-.6-.83-1.23-.82-.67.01-.27.38.01.53.34.19.73.9.82 1.13.16.45.68 1.31 2.69.94 0 .67.01 1.3.01 1.49 0 .21-.15.45-.55.38A7.995 7.995 0 0 1 0 8c0-4.42 3.58-8 8-8Z" /></svg>
const Mark = ({ children, fill = false }: { children: ReactNode; fill?: boolean }) => <span className={cn('grid size-8 shrink-0 place-items-center rounded-[9px] [&_svg]:size-[18px]', fill ? 'bg-primary text-primary-foreground' : 'bg-disc')}>{children}</span>
const placeMark = (kind: PlaceKind) => (kind === PlaceKind.REMOTE ? GITHUB : kind === PlaceKind.NEW ? <Plus strokeWidth={2.4} /> : kind === PlaceKind.REPO ? <FolderGit2 /> : <Folder />)
const isGithub = (url: string) => /github\.com[/:]/.test(url) || /^[\w.-]+\/[\w.-]+$/.test(url)

const ProjectMark = ({ project: p, projects, size }: { project: Project; projects: Project[]; size: number }) => <span style={toneStyle(p, projects)} className="shrink-0">{p.group ? <GroupTile project={p} projects={projects} size={size} /> : <Tile icon={projectIcon(p, projects)} size={size} />}</span>

/** What a picked place will do before the lead starts. */
function willDo(p: Place): string {
  const size = p.size > 0n ? ` (${bytes(Number(p.size))})` : ''
  switch (p.kind) {
    case PlaceKind.REMOTE: return t('Clones it to {path}{size}, then starts', { path: p.shownPath, size })
    case PlaceKind.NEW: return t('Creates {path} with a Git repo, then starts', { path: p.shownPath })
    case PlaceKind.FOLDER: return t('Not a git repo yet: makes its first commit, then starts')
    default: return ''
  }
}
export function bytes(n: number): string {
  // lang:ok: units
  const unit = ['B', 'KB', 'MB', 'GB']
  let i = 0
  while (n >= 1000 && i < unit.length - 1) (n /= 1000, i++)
  return `${i === 0 || n >= 100 ? Math.round(n) : n.toFixed(1)} ${unit[i]}`
}

/** The field of a new lead that says where it works: a project, any folder, a repo on GitHub, or a new project. */
export function Where({ all, projects, picked, checked, onPick, phone }: { all: HostLists[]; projects: Project[]; picked?: Picked; checked: Checked; onPick: (p: Picked) => void; phone: boolean }) {
  const [open, setOpen] = useState(false)
  const pick = (p: Picked) => (setOpen(false), onPick(p))
  const project = picked && 'project' in picked ? picked.project : undefined
  const asked = picked && 'ask' in picked ? picked.ask : undefined
  const place = asked && checked.place
  const name = project?.name ?? (place ? (place.kind === PlaceKind.REMOTE && place.owner ? `${place.owner}/${place.name}` : place.kind === PlaceKind.NEW ? t('New project') : place.shownPath) : asked ? asked.path || asked.url || t('New project') : '')
  const under = project ? (project.group ? project.parts.map((x) => x.name).join(', ') : '') : asked && checked.loading && !place ? t('Looking…') : place ? (checked.unwritten && place.kind === PlaceKind.NEW ? t('A new folder, named from your first message') : willDo(place)) : ''
  const where = picked && all.length > 1 ? picked.at.host.info.name : ''
  const trigger = (
    <button type="button" aria-label={name ? t('Where: {name}', { name }) : t('Where: pick or add a project')} className="flex min-h-15 w-full cursor-pointer items-center gap-3 rounded-[16px] border-[1.5px] border-input bg-card px-3.5 py-2.5 text-left transition-colors hover:bg-secondary data-popup-open:border-muted-foreground/60">
      {project ? <ProjectMark project={project} projects={projects} size={36} /> : <span className="grid size-9 shrink-0 place-items-center rounded-[10px] bg-disc [&_svg]:size-[19px]">{asked ? placeMark(place?.kind ?? (asked.url ? PlaceKind.REMOTE : asked.path ? PlaceKind.FOLDER : PlaceKind.NEW)) : <FolderSearch />}</span>}
      <span className="flex min-w-0 flex-1 flex-col">
        <span className={cn('truncate text-base', name ? 'font-bold' : 'text-muted-foreground')}>{name || t('Pick or add a project')}</span>
        {(under || where) && <span className="truncate text-[13px] text-muted-foreground">{[under, where && t('on {where}', { where })].filter(Boolean).join(', ')}</span>}
      </span>
      <ChevronDown aria-hidden className="size-4 shrink-0 text-muted-foreground" />
    </button>
  )
  const panel = <Panel all={all} projects={projects} onPick={pick} />
  if (phone)
    return (
      <Dialog.Root open={open} onOpenChange={setOpen}>
        <Dialog.Trigger render={trigger} />
        <Dialog.Portal>
          <Dialog.Backdrop className="fixed inset-0 z-40 bg-black/60 transition-opacity duration-200 data-ending-style:opacity-0 data-starting-style:opacity-0 motion-reduce:transition-none" />
          <Dialog.Popup className="fixed inset-x-0 bottom-[var(--keyboard-inset,0px)] z-50 flex h-[min(82dvh,calc(100dvh-var(--keyboard-inset,0px)-1.5rem))] flex-col rounded-t-3xl bg-popover px-3 pt-4 pb-[env(safe-area-inset-bottom)] outline-none transition-transform duration-250 ease-drawer data-ending-style:translate-y-full data-starting-style:translate-y-full motion-reduce:transition-none">
            <Dialog.Title className="px-1 pb-3 text-lg font-bold">{t('Where?')}</Dialog.Title>
            {panel}
          </Dialog.Popup>
        </Dialog.Portal>
      </Dialog.Root>
    )
  return (
    <Popover.Root open={open} onOpenChange={setOpen}>
      <Popover.Trigger render={trigger} />
      <Popover.Portal>
        <Popover.Positioner side="bottom" align="start" sideOffset={6} collisionAvoidance={{ side: 'shift', align: 'shift' }} className="z-50">
          <Popover.Popup className="flex max-h-[min(34rem,var(--available-height))] w-(--anchor-width) origin-(--transform-origin) flex-col rounded-[16px] border-[1.5px] bg-popover p-2 shadow-2xl shadow-black/40 outline-none transition-[scale,opacity] duration-150 ease-out data-ending-style:scale-[0.98] data-ending-style:opacity-0 data-starting-style:scale-[0.98] data-starting-style:opacity-0 motion-reduce:transition-none">{panel}</Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}

const remoteText = (q: string) => /^(https?:\/\/|ssh:\/\/|[\w.-]+@[\w.-]+:)\S+$/.test(q) || /^[\w-]+\/[\w.-]+$/.test(q)
const pathText = (q: string) => /^[~/]/.test(q)

interface Found { places: Place[]; problem: string; loading: boolean }
const NOTHING: Found = { places: [], problem: '', loading: false }

/** What one source of one computer has for what was typed. The last answer stays while the next one comes. */
function usePlaces(host: HostRuntime | undefined, query: string, source: PlaceSource): Found {
  const [found, setFound] = useState(NOTHING)
  useEffect(() => {
    if (!host) return setFound(NOTHING)
    let live = true
    setFound((cur) => ({ ...cur, loading: true }))
    const timer = setTimeout(() => listPlaces(host.client, query, source).then((r) => live && setFound({ places: r.places, problem: r.problem, loading: false }), (e: unknown) => live && setFound({ places: [], problem: refusal(e), loading: false })), query ? 180 : 0)
    return () => {
      live = false
      clearTimeout(timer)
    }
  }, [host, query, source])
  return found
}

function Panel({ all, projects, onPick }: { all: HostLists[]; projects: Project[]; onPick: (p: Picked) => void }) {
  const [query, setQuery] = useState('')
  const hidden = useAppState((s) => s.hidden)
  const several = all.length > 1
  const up = all.filter((h) => h.up)
  // New places come from one computer at a time: with several, the one named here.
  const [on, setOn] = useState(up[0]?.host.info.id)
  const at = up.find((h) => h.host.info.id === on) ?? up[0]
  const can = at ? canStartProject(at.host) : undefined
  const host = can ? at?.host : undefined
  const q = query.trim()
  const url = remoteText(q)
  const path = pathText(q)
  const here = usePlaces(url ? undefined : host, q, PlaceSource.HOST)
  const github = usePlaces(url || path ? undefined : host, q, PlaceSource.GITHUB)
  const words = q.toLowerCase().split(/\s+/).filter(Boolean)
  const known = all.flatMap((h) => h.lists.projects.filter((p) => (p.repo || p.group) && words.every((w) => `${p.name} ${p.repo}`.toLowerCase().includes(w))).map((project) => ({ at: h, project })))
  const isKnown = (p: Place) => at?.lists.projects.some((x) => x.repo && x.repo === p.path)
  const folders = here.places.filter((p) => !isKnown(p))
  const repos = github.places
  const trimmed = q.replace(/[\\/]+$/, '')
  const exactPath = !!q && here.places.some((p) => p.path === trimmed || p.shownPath === trimmed)
  const note = (h: HostLists, p: Project) => [p.general ? t('no project') : p.group ? tn('{n} repo', '{n} repos', p.parts.length) : p.within ? t('in {project}', { project: p.within.name }) : hidden[p.hostId]?.includes(hiddenKey(p)) ? t('hidden') : p.leads.length > 0 ? tn('{n} lead', '{n} leads', p.leads.length) : '', several && h.host.info.name].filter(Boolean).join(', ')
  const list = useRef<HTMLDivElement>(null)
  useEffect(() => void list.current?.scrollTo(0, 0), [q])
  const place = (ask: Asked) => at && onPick({ at, ask })
  return (
    <Command shouldFilter={false} loop label={t('Where?')} className="flex min-h-0 flex-1 flex-col">
      <label className="flex h-11 shrink-0 items-center gap-3 rounded-[10px] bg-background px-3.5 max-md:h-12">
        <Search aria-hidden className="size-4 shrink-0 text-muted-foreground" />
        <Command.Input value={query} onValueChange={setQuery} autoFocus={matchMedia('(pointer: fine)').matches} /* lang:ok: CSS media query */ placeholder={host ? t('Search, type a path or paste a Git URL') : t('Search projects')} autoCapitalize="none" autoCorrect="off" spellCheck={false} className="min-w-0 flex-1 bg-transparent text-base outline-none placeholder:text-muted-foreground md:text-[15px]" />
      </label>
      {several && can !== undefined && up.length > 1 && (
        <div role="radiogroup" aria-label={t('Computer')} className="flex shrink-0 gap-1 overflow-x-auto px-1 pt-2">
          {up.map((h) => <button key={h.host.info.id} type="button" role="radio" aria-checked={h === at} onClick={() => setOn(h.host.info.id)} className={cn('h-8 shrink-0 cursor-pointer rounded-[9px] px-3 text-[13px] font-semibold coarse:h-10', h === at ? 'bg-soft' : 'text-muted-foreground hover:text-foreground')}>{h.host.info.name}</button>)}
        </div>
      )}
      <Command.List ref={list} className="mt-1.5 min-h-0 flex-1 overflow-y-auto overscroll-contain">
        {url && host && <Row value="url" mark={isGithub(q) ? GITHUB : <FolderGit2 />} name={q.replace(/^https?:\/\/(github\.com\/)?|\.git$/g, '')} note={isGithub(q) ? 'GitHub' : 'Git'} /* lang:ok: product names */ onSelect={() => place({ url: q })} />}
        {known.map(({ at: h, project: p }) => <Row key={p.key} value={p.key} tile={<ProjectMark project={p} projects={projects} size={32} />} name={p.name} note={note(h, p)} onSelect={() => onPick({ at: h, project: p })} />)}
        {known.length > 0 && folders.length + repos.length > 0 && <Command.Separator alwaysRender className="mx-3 my-1.5 h-px bg-border" />}
        {folders.map((p) => <Row key={p.path} value={p.path} mark={placeMark(p.kind)} name={p.shownPath} note={p.kind === PlaceKind.FOLDER ? t('no git') : ''} onSelect={() => place({ path: p.path })} />)}
        {repos.map((p) => <Row key={p.url} value={p.url} mark={GITHUB} name={`${p.owner}/${p.name}`} note={p.private ? t('GitHub, private') : 'GitHub'} /* lang:ok: product name */ onSelect={() => place({ url: p.url })} />)}
        {(here.loading || github.loading) && folders.length + repos.length === 0 && <Command.Loading><p className="px-3 py-3 text-sm text-muted-foreground">{t('Looking…')}</p></Command.Loading>}
        {[here.problem, github.problem].filter((p, i) => !!p && !(i === 0 && path && !exactPath)).map((p) => <p key={p} role="status" className="px-3 py-2 text-[13px] text-muted-foreground">{p.split('`').map((x, i) => (i % 2 ? <code key={i} className="font-mono text-xs">{x}</code> : x))}</p>)}
        {!host && known.length === 0 && <p role="status" className="px-3 py-3 text-sm text-muted-foreground">{q ? t('No project matches “{query}”.', { query: q }) : t('No projects yet.')}</p>}
        {!host && at && path && known.length === 0 && <Row value="typed" mark={<Folder />} name={q} note="" onSelect={() => place({ path: q })} />}
        {host && !url && !path && (
          <div className="sticky bottom-0 mt-1.5 border-t bg-popover pt-1.5 max-md:pb-2">
            <Row value="new" mark={<Plus strokeWidth={2.4} />} fill name={q ? t('New project “{query}”', { query: q }) : t('New project')} note="" onSelect={() => place({ name: q || undefined })} />
          </div>
        )}
        {host && path && !here.loading && !exactPath && (
          <div className="sticky bottom-0 mt-1.5 border-t bg-popover pt-1.5 max-md:pb-2">
            <Row value="new-path" mark={<Plus strokeWidth={2.4} />} fill name={t('New project at {path}', { path: q })} note="" onSelect={() => place({ name: q })} />
          </div>
        )}
      </Command.List>
    </Command>
  )
}

function Row({ value, mark, tile, fill, name, note, onSelect }: { value: string; mark?: ReactNode; tile?: ReactNode; fill?: boolean; name: string; note: string; onSelect: () => void }) {
  return (
    <Command.Item value={value} onSelect={onSelect} className="flex min-h-11 cursor-pointer items-center gap-3 rounded-[10px] px-2.5 py-1.5 data-[selected=true]:bg-soft max-md:min-h-13">
      {tile ?? <Mark fill={fill}>{mark}</Mark>}
      <span title={name} className="min-w-0 flex-1 truncate text-[15px] font-semibold">{name}</span>
      {note && <span className="max-w-[45%] shrink-0 truncate text-[13px] text-muted-foreground">{note}</span>}
    </Command.Item>
  )
}

const WHY: Record<string, string> = { secret: en('looks like a secret'), large: en('too large for GitHub'), repo: en('a repo of its own') }

/** What the user must see of a place before the start: why it can't be, whose it is, or what its first commit holds. */
export function PlaceNotes({ ask, checked, onAsk }: { ask: Asked; checked: Checked; onAsk: (a: Asked) => void }) {
  const { place, problem, firstCommit, unwritten, login } = checked
  const isNew = !ask.path && !ask.url
  const named = place?.kind === PlaceKind.NEW || isNew || (place?.kind === PlaceKind.REMOTE && (!!problem || !!ask.name))
  return (
    <>
      {problem && <p role="alert" className="text-sm text-destructive">{problem}</p>}
      {place?.kind === PlaceKind.REMOTE && !place.yours && !problem && (
        <p className="flex items-start gap-2.5 text-sm"><ShieldAlert aria-hidden className="mt-px size-[18px] shrink-0 text-needtx" /><span>{t('This repo is {owner}’s, not yours. Once the lead starts, its instructions and hooks run on this computer.', { owner: place.owner || t('someone else') })}</span></p>
      )}
      {named && (
        <label className="flex items-center gap-3 text-sm font-semibold">
          {isNew ? t('Name or path') : t('Name')}
          <Input value={ask.name ?? ''} onChange={(e) => onAsk({ ...ask, name: e.target.value || undefined })} placeholder={(!unwritten && place?.name) || t('From the task')} maxLength={isNew ? 1024 : 80} autoCapitalize="none" spellCheck={false} className="h-10 flex-1 rounded-xl text-[15px] font-normal" />
        </label>
      )}
      {isNew && (!!login || !!ask.github) && <SwitchRow label={t('Private GitHub repo')} note={login ? t('Goes to {login} on GitHub', { login }) : t("GitHub's gh is not signed in on this computer")} on={!!ask.github} onChange={(on) => onAsk({ ...ask, github: on })} />}
      {firstCommit && <FirstCommitOf commit={firstCommit} />}
    </>
  )
}

const SHOWN = 8
function FirstCommitOf({ commit: c }: { commit: FirstCommit }) {
  const [open, setOpen] = useState(false)
  const files = open ? c.files : c.files.slice(0, SHOWN)
  return (
    <section aria-label={t('First commit')} className="flex max-h-[42dvh] flex-col gap-2 overflow-y-auto rounded-2xl bg-card p-4 text-[13px]">
      <h2 className="text-[15px] font-bold">{tn('First commit: {n} file, {size}', 'First commit: {n} files, {size}', c.count, { size: bytes(Number(c.size)) })}</h2>
      <ul className="flex flex-col gap-0.5 text-muted-foreground">{files.map((f) => <li key={f.path} className="truncate" title={f.path}>{f.path}</li>)}</ul>
      {!open && c.files.length > SHOWN && <button type="button" onClick={() => setOpen(true)} className="cursor-pointer self-start font-semibold hover:underline coarse:min-h-9">{t('Show all {n}', { n: c.files.length < c.count ? c.files.length : c.count })}</button>}
      {c.leftOut.length > 0 && (
        <>
          <p className="flex items-start gap-2 pt-1 text-foreground"><FileWarning aria-hidden className="size-4 shrink-0 text-needtx" />{t('Left out. They stay in the folder, and the lead does not see them:')}</p>
          <ul className="flex flex-col gap-0.5">{c.leftOut.map((f) => <li key={f.path} className="flex gap-2"><span className="truncate" title={f.path}>{f.path}</span><span className="shrink-0 text-needtx">{tr(WHY[f.why] ?? f.why)}</span></li>)}</ul>
        </>
      )}
    </section>
  )
}
