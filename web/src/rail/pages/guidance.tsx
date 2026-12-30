import { Clock, Compass, Folder, Folders, Plus, Tag as TagIcon, type LucideIcon } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { guidanceLog, listGuidance, listProjects, projectGuidance, revertGuidance, setGuidance } from '@/actions'
import { ActionMenu } from '@/components/ui/menu'
import { useApp, useHostState } from '@/context'
import type { HostRuntime } from '@/model'
import { go, href, up } from '../router'
import { useLists } from '../use'
import { openForm } from './form'
import { HistoryDialog } from './history'
import { storeName } from './knowledge'
import { ago, Beside, Btn, DetailHead, Entries, Entry, Page, Problem, RowsSkeleton, tell, usePageHost, useRead, useReadOnly, useUnreached } from './kit'
import { t } from '@/lang'

const ALL = 'all'
/** A scope as the list names it. */
const nameOf = (scope: string) => (scope === ALL ? t('All projects') : scope.startsWith('repo:') ? scope.slice(5).split(/[/\\]/).filter(Boolean).pop()! : scope.slice(scope.indexOf(':') + 1))
const ICONS: Record<string, LucideIcon> = { topic: TagIcon, group: Folders, repo: Folder }
const iconOf = (scope: string) => ICONS[scope.split(':')[0]!] ?? Compass
const isScope = (s: string) => s === ALL || /^(topic|group|repo):/.test(s)
const draftKey = (host: HostRuntime, scope: string) => `agent-mesh.rail.guidance:${host.info.id}:${scope}`
const open = (scope: string) => go({ at: 'page', page: 'guidance', sub: scope })

/** `sub` is a scope, or a project's folder, whose own scope the host names. */
export function GuidancePage({ sub }: { sub?: string }) {
  const app = useApp()
  const host = usePageHost()
  const unreached = useUnreached(host)
  const locked = useReadOnly(host)
  const epoch = useHostState(host, (s) => s.storeEpoch)
  const notes = useRead(host, 'guidance', () => listGuidance(host.client).then((r) => r.notes), epoch)
  const groups = useLists().find((h) => h.host === host)?.lists.projects.flatMap((p) => (p.group ? [p.group] : [])) ?? []
  const scope = sub && isScope(sub) ? sub : ALL
  const dir = sub && !isScope(sub) ? sub : ''

  const openDir = (folder: string) => tell(app, async () => {
    const own = (await projectGuidance(host.client, folder)).scopes.findLast((s) => s.startsWith('repo:'))
    if (!own) throw new Error(t('That folder has no guidance of its own.'))
    go({ at: 'page', page: 'guidance', sub: own }, true)
  })
  useEffect(() => {
    if (dir && !unreached) void openDir(dir)
    // Once per folder asked for.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [dir, !unreached])

  // What is open stays listed when its text was cleared.
  const scopes = [...new Set([...(notes.value ?? []).filter((n) => n.body.trim()).map((n) => n.scope), scope])].sort()
  const entries = (kind: string) => scopes.filter((s) => s.startsWith(kind))
  const add = () => [
    { label: t('For a project'), onSelect: () => void tell(app, async () => {
      const projects = (await listProjects(host.client)).projects
      openForm({ title: t('Guidance for a project'), verb: t('Add'), fields: [{ key: 'dir', label: t('Project'), kind: 'pick', options: [['', t('Choose a project')], ...projects.map((p) => [p.path, p.name] as const)] }], run: async (v) => {
        if (!v.raw('dir')) throw new Error(t('Choose a project.'))
        await openDir(v.raw('dir'))
      } })
    }) },
    { label: t('For a kind of job'), onSelect: () => openForm({ title: t('Guidance for a kind of job'), about: t('Agents see its first line, and read the rest when such a job comes up.'), verb: t('Add'), fields: [{ key: 'name', label: t('Name'), kind: 'line', placeholder: 'database-changes' }], run: async (v) => open(`topic:${storeName(v.text('name'))}`) }) },
    ...groups.map((g) => ({ label: t('For {name}', { name: g }), onSelect: () => open(`group:${g}`) })),
  ]
  return (
    <Page id="guidance" hosts actions={!locked && !unreached && <ActionMenu align="end" entries={add()} trigger={<Btn icon={Plus}>{t('Add')}</Btn>} />} within={sub ? { name: nameOf(scope), up: () => up({ at: 'page', page: 'guidance' }) } : undefined}>
      {unreached ?? (
        <Beside
          open={!!sub}
          list={<>
            {(['', 'topic:', 'group:', 'repo:'] as const).map((kind) => {
              const of = kind ? entries(kind) : [ALL]
              return of.length > 0 && <Entries key={kind} name={{ '': undefined, 'topic:': t('Kinds of job'), 'group:': t('Super projects'), 'repo:': t('Projects') }[kind]}>{of.map((s) => <Entry key={s} icon={iconOf(s)} name={nameOf(s)} on={s === scope} href={href({ at: 'page', page: 'guidance', sub: s })} />)}</Entries>
            })}
            {!notes.value && (notes.error ? <p className="px-2.5 text-sm text-needtx">{notes.error}</p> : <RowsSkeleton rows={2} />)}
          </>}
        >
          <Editor key={`${host.info.id}/${scope}`} host={host} scope={scope} locked={locked} titled={!!sub} />
        </Beside>
      )}
    </Page>
  )
}

/** One scope's text: editing it, saving it, and what it was before. What was typed and not saved is there the next time. */
function Editor({ host, scope, locked, titled }: { host: HostRuntime; scope: string; locked: boolean; titled: boolean }) {
  const app = useApp()
  const epoch = useHostState(host, (s) => s.storeEpoch)
  // Until the host's text is read, nothing can be saved over it.
  const saved = useRead(host, `guidance/${scope}`, () => guidanceLog(host.client, scope, '', 1).then((r) => r.versions[0]?.body ?? ''), epoch)
  const [draft, setDraft] = useState<string | undefined>(() => localStorage.getItem(draftKey(host, scope)) ?? undefined)
  const [history, setHistory] = useState(false)
  const [busy, setBusy] = useState(false)
  const body = saved.value
  const changed = draft !== undefined && body !== undefined && draft.trim() !== body.trim()
  // What the text was when the typing began: the host's moving away from it means someone else changed it.
  const from = useRef(body)
  if (!changed) from.current = body
  const newer = changed && from.current !== undefined && from.current !== body
  useEffect(() => {
    const key = draftKey(host, scope)
    if (changed) localStorage.setItem(key, draft)
    else if (body !== undefined) localStorage.removeItem(key)
  }, [host, scope, draft, body, changed])
  const save = () => {
    if (busy || !changed) return
    setBusy(true)
    const text = draft.trim()
    void tell(app, () => setGuidance(host.client, scope, text).then(() => (saved.set(text), setDraft(undefined)))).finally(() => setBusy(false))
  }
  const readOnly = locked || body === undefined
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3 px-6 pt-2 pb-6 max-md:px-4 max-md:pb-[max(1rem,env(safe-area-inset-bottom))]">
      <DetailHead name={nameOf(scope)} titled={titled}>
        <Btn icon={Clock} aria-label={t("History")} onClick={() => setHistory(true)} />
        {!readOnly && <Btn main disabled={!changed || busy} onClick={save}>{t('Save')}</Btn>}
      </DetailHead>
      {saved.error && <Problem why={saved.error} onRetry={saved.again} />}
      {newer && (
        <p role="status" className="flex flex-wrap items-center gap-3 rounded-[14px] bg-needbg px-4 py-2 text-[15px]">
          <span className="min-w-0 flex-1">{t('Changed elsewhere while you were editing')}</span>
          <Btn onClick={() => setDraft(undefined)}>{t('Use the new text')}</Btn>
        </p>
      )}
      {body === undefined ? !saved.error && <RowsSkeleton label={t("Reading the guidance")} /> : (
        <textarea
          aria-label={t('Guidance: {name}', { name: nameOf(scope) })} value={draft ?? body} readOnly={readOnly} placeholder={t("Nothing yet")} spellCheck={false}
          onChange={(e) => setDraft(e.target.value)} onKeyDown={(e) => (e.ctrlKey || e.metaKey) && e.key === 's' && (e.preventDefault(), save())}
          className="min-h-0 w-full flex-1 resize-none rounded-[14px] bg-card p-4 font-mono text-[13.5px] leading-[21px] coarse:text-base focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
        />
      )}
      {history && (
        <HistoryDialog
          name={nameOf(scope)} onClose={() => setHistory(false)} onRestored={() => (setDraft(undefined), saved.again())}
          read={() => guidanceLog(host.client, scope, '', 50).then((r) => r.versions.map((v) => ({ id: String(v.id), by: v.by, at: ago(host, Number(v.at?.seconds ?? 0n) * 1000), diff: v.diff, restore: locked ? undefined : () => revertGuidance(host.client, scope, v.id) })))}
        />
      )}
    </div>
  )
}
