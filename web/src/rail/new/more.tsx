import { SlidersHorizontal } from 'lucide-react'
import { useEffect, useState } from 'react'
import { listHosts, listProjects } from '@/actions'
import { RUN_LEVEL_LABEL, askBeforeOf, type RunLevel } from '@/autonomy'
import { cliName } from '@/cli'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input, Select, Textarea } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { useHostState } from '@/context'
import { repoName } from '@/derive'
import type { Project } from '@/gen/agentmesh/v1/mesh_pb'
import { LANGUAGES, dictationDefault, languageName } from '@/language'
import { LAUNCH_FLAGS, joinArgs, projectLaunch, splitArgs } from '@/launch-flags'
import type { HostRuntime } from '@/model'
import { refusal } from '@/models'
import { jsonOf } from '@/prefs'
import { Action } from '../parts/bits'
import { SwitchRow } from '../parts/form'
import { NO_MORE, moreCount, type More } from './start'
import { t, tr } from '@/lang'

const strings = (v: unknown): string[] => (Array.isArray(v) ? v.filter((a): a is string => typeof a === 'string') : [])
/** A row of the menu holds this much of a pull request's title. */
const TITLE = 60

/** What a new agent starts with beyond its message: where its branch starts, its CLI's arguments, and what a lead may do alone. */
export function MoreButton({ host, more, onMore, kind, repo, general, worker }: { /** It starts in General, which has no branches. */ general?: boolean; host: HostRuntime; more: More; onMore: (m: More) => void; /** The CLI it starts on. */ kind: string; /** The folder it works in; empty for one that is not there yet. */ repo: string; worker?: boolean }) {
  const [open, setOpen] = useState(false)
  const n = moreCount(more, kind)
  return (
    <>
      <button type="button" title={t('Start from, launch options and autonomy')} onClick={() => setOpen(true)} className={`flex h-8 shrink-0 cursor-pointer items-center gap-1.5 rounded-[9px] px-2 text-[13.5px] font-medium transition-colors hover:bg-soft coarse:h-11 ${n > 0 ? 'bg-soft' : ''}`}>
        <SlidersHorizontal aria-hidden className="size-4 text-muted-foreground" />
        <span className="max-md:sr-only">{t('More')}</span>{n > 0 && <span className="tabular-nums">{n}</span>}
      </button>
      <Dialog open={open} onOpenChange={setOpen}>
        {open && <Form {...{ host, more, kind, repo, general, worker }} onMore={(m) => (onMore(m), setOpen(false))} />}
      </Dialog>
    </>
  )
}

function Form({ host, more, onMore, kind, repo, general, worker }: { general?: boolean; host: HostRuntime; more: More; onMore: (m: More) => void; kind: string; repo: string; worker?: boolean }) {
  const settings = useHostState(host, (s) => s.settings)
  const flags = LAUNCH_FLAGS[kind] ?? []
  const inForce = projectLaunch(jsonOf(settings['launch.projects']), repo, kind) ?? strings(jsonOf(settings[`launch.args.${kind}`]))
  const args = more.launch?.kind === kind ? more.launch.args : inForce
  const [now, setNow] = useState(more)
  const [on, setOn] = useState(() => flags.filter((f) => args.includes(f.flag)).map((f) => f.flag))
  const [typed, setTyped] = useState(() => joinArgs(args.filter((a) => !flags.some((f) => f.flag === a))))
  const [error, setError] = useState('')
  const [project, setProject] = useState<Project>()
  const [hosts, setHosts] = useState<{ name: string; unreachable: boolean }[]>([])
  useEffect(() => {
    let live = true
    if (repo && !general) listProjects(host.client, repo).then((r) => live && setProject(r.projects[0]), (e: unknown) => live && setError(refusal(e)))
    if (worker) listHosts(host.client).then((r) => live && setHosts(r.hosts.filter((h) => h.name)), () => {})
    return () => void (live = false)
  }, [host, repo, general, worker])
  const set = (part: Partial<More>) => setNow((cur) => ({ ...cur, ...part }))
  const always = askBeforeOf(settings)
  const refs = [...(project?.pullRequests ?? []).filter((p) => p.headRef).map((p) => p.headRef), ...(project?.branches ?? [])]
  const done = () => {
    const rest = splitArgs(typed)
    if (!rest) return setError(t('A quote is not closed.'))
    const list = [...on, ...rest]
    // The arguments in force are not a choice: they would stay when the setting changes.
    onMore({ ...now, base: now.base.trim(), launch: joinArgs(list) === joinArgs(inForce) ? undefined : { kind, args: list } })
  }
  return (
    <DialogContent title={kind ? t('More options for {cli}', { cli: cliName(kind) }) : t('More options')} className="rounded-2xl">
      <form className="flex flex-col gap-4" onSubmit={(e) => (e.preventDefault(), done())}>
        {repo && !general && (
          <>
            <Field label={t('Start from')}>
              <Select value={refs.includes(now.base) ? now.base : ''} onChange={(e) => set({ base: e.target.value })}>
                <option value="">{t('The default branch')}</option>
                {project && project.pullRequests.some((p) => p.headRef) && <optgroup label={t('Pull requests')}>{project.pullRequests.filter((p) => p.headRef).map((p) => <option key={p.number} value={p.headRef}>{p.crossRepository ? t('{pr} (fork)', { pr: `#${p.number} ${p.title.slice(0, TITLE)}` }) : `#${p.number} ${p.title.slice(0, TITLE)}`}</option>)}</optgroup>}
                {project && project.branches.length > 0 && <optgroup label={t('Branches')}>{project.branches.map((b) => <option key={b} value={b}>{b}</option>)}</optgroup>}
              </Select>
            </Field>
            <Field label={t('Or another ref')}><Input value={refs.includes(now.base) ? '' : now.base} onChange={(e) => set({ base: e.target.value })} placeholder="origin/feature-x" spellCheck={false} autoCapitalize="none" /></Field>
          </>
        )}
        {worker && hosts.length > 0 && (
          <Field label={t('Runs on')}>
            <Select value={now.host} onChange={(e) => set({ host: e.target.value })}>
              <option value="">{host.info.name}</option>
              {hosts.map((h) => <option key={h.name} value={h.name} disabled={h.unreachable}>{h.unreachable ? t('{name} (unreachable)', { name: h.name }) : h.name}</option>)}
            </Select>
          </Field>
        )}
        {kind && (
          <>
            {flags.map((f) => <SwitchRow key={f.flag} label={tr(f.label)} note={f.flag} on={on.includes(f.flag)} onChange={(v) => setOn((cur) => (v ? [...cur, f.flag] : cur.filter((x) => x !== f.flag)))} />)}
            <Field label={t('Other launch arguments')} hint={t('Quote an argument that has a space.')}><Input value={typed} onChange={(e) => setTyped(e.target.value)} placeholder="--add-dir /path" spellCheck={false} autoCapitalize="none" className="font-mono" /></Field>
            {repo && <SwitchRow label={t('Use these for every {cli} agent in {repo}', { cli: cliName(kind), repo: general ? t('General') : repoName(repo) })} on={now.remember} onChange={(remember) => set({ remember })} />}
          </>
        )}
        {!worker && !now.plain && (
          <>
            <Field label={t('What the lead may do on its own')} hint={t('For this run only.')}>
              <Select value={now.level} onChange={(e) => set({ level: e.target.value as RunLevel })}>{(Object.keys(RUN_LEVEL_LABEL) as RunLevel[]).map((l) => <option key={l} value={l}>{tr(RUN_LEVEL_LABEL[l])}</option>)}</Select>
            </Field>
            <Field label={t('Ask me before (one on each line)')} hint={always.length > 0 ? t('Always asked: {list}.', { list: always.join('; ') }) : undefined}><Textarea value={now.ask} onChange={(e) => set({ ask: e.target.value })} placeholder={t('deploys')} className="min-h-14" /></Field>
          </>
        )}
        <Field label={t('Dictation language')}>
          <Select value={now.language} onChange={(e) => set({ language: e.target.value })}>
            <option value="">{t('Default ({language})', { language: languageName(dictationDefault(settings)) })}</option>
            {LANGUAGES.map((l) => <option key={l.code} value={l.code}>{tr(l.label)}</option>)}
          </Select>
        </Field>
        {!worker && repo && kind && <SwitchRow label={t('Only a chat with {cli}', { cli: cliName(kind) })} note={t('Your own conversation, as in a terminal. It leads no agents.')} on={now.plain} onChange={(plain) => set({ plain })} />}
        {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        <div className="flex justify-between gap-2">
          <Action onClick={() => onMore(NO_MORE)}>{t('Reset')}</Action>
          <Action type="submit" fill="accent">{t('Done')}</Action>
        </div>
      </form>
    </DialogContent>
  )
}
