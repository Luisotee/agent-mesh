import { useEffect, useMemo, useRef, useState } from 'react'
import { kindsOff, setupOf } from '@/setup'
import { setMode, setPace } from '@/actions'
import { cliChoices, cliName, cliUnavailable, firstUsableCli } from '@/cli'
import { accountName } from '@/accounts'
import { ActionMenu } from '@/components/ui/menu'
import { choiceLabel, effortsOf, keptEffort, modelMenuEntries, useModelChoices } from '@/components/model-menu'
import { VendorIcon } from '@/components/vendor-icon'
import { useApp, useHostState } from '@/context'
import { PlaceKind, type ProjectStart } from '@/gen/agentmesh/v1/mesh_pb'
import { routeModel } from '@/actions'
import { choiceKey, loadChoice } from '@/drafts'
import type { HostRuntime } from '@/model'
import { effortLabel, refusal } from '@/models'
import { jsonOf } from '@/prefs'
import { cn } from '@/lib/utils'
import { modelVendor } from '@/vendor'
import { ask } from '../ask'
import type { Project } from '../lists'
import { Action, Empty } from '../parts/bits'
import { Chip, EffortChip, RuleChip, normalizePace } from '../parts/chips'
import { go, newRoute } from '../router'
import { SetupCard, useSetupCard } from '../setup'
import { TrustCard } from '../trust'
import type { HostLists, Place } from '../use'
import { leadTitle } from '../words'
import { MessageBox, useBox, type Box } from './box'
import { shownName, splitImages } from '@/attachments'
import { MoreButton } from './more'
import { AUTOMATIC, NO_MORE, startLead, startWorker, type Pick } from './start'
import { StartCard, isWorker, starts } from './starts'
import { PlaceNotes, Where, canStartProject, useChecked, type Picked } from './where'
import { t, tr } from '@/lang'
import { FirstChips, FirstSteps, useAskOperator } from '../operator'

/** What the host would start on, and the menus to choose something else. */
function useStartOn(host: HostRuntime, role: 'lead' | 'worker', repo: string, pick: Pick, setPick: (p: Pick) => void, mode = '', pace = '', routeRepo = '') {
  // What the start would run on, asked with the start's own inputs (the picked repo, its mode and pace): the
  // automatic chip shows this pick, not the first usable CLI, which is only the fallback before it loads or
  // on an older host. Asked again when an input changes; a late answer never overwrites a newer one.
  const routedRepo = routeRepo || repo
  const up0 = useHostState(host, (s) => s.conn.kind === 'ready')
  const [routed, setRouted] = useState<{ kind: string; model: string; effort: string }>()
  useEffect(() => {
    setRouted(undefined)
    if (!up0) return
    let live = true
    routeModel(host.client, role === 'lead' ? 'lead' : 'worker', routedRepo, mode, pace).then(
      (r) => { if (live && r.pick) setRouted({ ...routePickOf(r.pick), effort: r.effort ?? '' }) },
      () => {},
    )
    return () => void (live = false)
  }, [up0, host, role, routedRepo, mode, pace])
  const settings = useHostState(host, (s) => s.settings)
  const daemon = useHostState(host, (s) => s.daemon)
  const accounts = useHostState(host, (s) => s.accounts)
  const askOperator = useAskOperator(host)
  const { clis, loading, load } = useModelChoices(host, { role, repo: repo || undefined })
  const up = useHostState(host, (s) => s.conn.kind === 'ready')
  useEffect(() => void (up && load()), [up, load])
  const choices = useMemo(() => cliChoices(settings, daemon), [settings, daemon])
  const auto = (routed?.kind || firstUsableCli(choices, kindsOff(settings))) ?? ''
  const kind = pick.kind || auto
  const cli = clis.find((c) => c.kind === kind)
  const why = choices.find((c) => c.kind === kind)
  const model = pick.model || (!pick.kind ? routed?.model : undefined) || cli?.default?.model || ''
  const account = accountName(accounts, kind, pick.account)
  const chips = (
    <>
      <ActionMenu
        side="top"
        onOpenChange={(o) => o && load()}
        entries={modelMenuEntries({
          clis, loading, kind, model: pick.model, effort: pick.effort, automatic: true, accounts, account: pick.account, onOperator: askOperator,
          onModel: (k, m) => setPick({ ...(k === kind ? pick : AUTOMATIC), kind: k, model: m, effort: keptEffort(clis.find((c) => c.kind === k), m, pick.effort) }),
          onEffort: (effort) => setPick({ ...pick, effort }),
          onAccount: (a) => setPick({ ...pick, kind, account: a }),
          onOther: () => ask({ title: t('Other model'), text: t('A model id of {cli} that is not in the list.', { cli: cliName(kind) }), action: t('Use'), line: { label: t('Model id'), value: pick.model }, run: async (m) => setPick({ ...pick, kind, model: m }) }),
        })}
        trigger={
          <Chip label={pick.model ? t('Model: {model}', { model: choiceLabel(pick.model) }) : model ? t('Model: Automatic, {model}', { model: choiceLabel(model) }) : t('Model: Automatic')} onPointerEnter={load} icon={<VendorIcon decorative kind={kind} vendor={modelVendor(kind, model)} className="size-4" />}>
            {pick.model ? choiceLabel(pick.model) : model ? <><span className="max-md:hidden">{t('Automatic:')} </span>{choiceLabel(model)}</> : kind ? cliName(kind) : t('Automatic')}{account && t(', {account}', { account })}
          </Chip>
        }
      />
      <EffortChip value={pick.effort} shown={pick.effort || (!pick.kind ? routed?.effort : undefined) || cli?.default?.effort} efforts={effortsOf(cli, model)} onOpen={load} onPick={(effort) => setPick({ ...pick, effort })} />
    </>
  )
  return { kind, chips, problem: !kind ? (up ? t('No agent CLI can start on this computer yet. Install one and sign in to it.') : '') : why ? cliUnavailable(why) ?? '' : '' }
}

/** The CLI and model of a route's pick: "claude/opus", a CLI alone, or an OpenCode model ("provider/model") alone. */
function routePickOf(pick: string): { kind: string; model: string } {
  const slash = pick.indexOf('/')
  if (slash < 0) return { kind: pick, model: '' }
  const head = pick.slice(0, slash)
  return ['claude', 'agy', 'copilot', 'codex', 'cursor'].includes(head) ? { kind: head, model: pick.slice(slash + 1) } : { kind: 'opencode', model: pick }
}

/** The mode and pace a new lead gets: its project's or the host's, unless others are picked. */
function useRules(host: HostRuntime, repo: string) {
  const own = useHostState(host, (s) => [jsonOf(s.settings['mode']), jsonOf(s.settings['pace'])].map((v) => (typeof v === 'string' ? v : '')).join(' '))
  const epoch = useHostState(host, (s) => s.modeEpoch)
  const [here, setHere] = useState<{ mode: string; pace: string }>()
  const [picked, setPicked] = useState({ mode: '', pace: '' })
  useEffect(() => {
    let live = true
    setHere(undefined)
    if (repo) setMode(host.client, { repo }).then((r) => live && setHere({ mode: r.mode, pace: r.pace }), () => {})
    return () => void (live = false)
  }, [host, repo, epoch])
  useEffect(() => setPicked({ mode: '', pace: '' }), [host, repo])
  const [mode, pace] = own.split(' ') as [string, string]
  const now = { mode: picked.mode || here?.mode || mode || 'balanced', pace: picked.pace || here?.pace || pace || 'normal' }
  return { picked, chips: (['mode', 'pace'] as const).map((of) => <RuleChip key={of} of={of} value={now[of]} urgent={normalizePace(now.pace) === 'urgent'} onPick={(v) => setPicked((cur) => ({ ...cur, [of]: v }))} />) }
}

/** Puts a start's message back in the box, after what was written since; its files are on the host already. */
function takeBack(box: Box, message: string) {
  const { paths, text } = splitImages(message)
  box.setText((cur) => (cur.trim() ? `${cur.trimEnd()}\n\n${text}` : text))
  box.setFiles((cur) => [...paths.filter((path) => !cur.some((f) => f.path === path)).map((path) => ({ key: path, path, name: shownName(path), url: '' })), ...cur])
}

const TITLE = 'text-[28px] leading-tight font-[740] tracking-tight md:text-[32px]'

/** "New lead": where it works, what it takes on, and what it runs on. */
export function NewLead({ all, projects, place, phone, newProject = false }: { all: HostLists[]; projects: Project[]; place: Place; phone: boolean; /** The New project page: a new folder is picked already. */ newProject?: boolean }) {
  const app = useApp()
  // A project is in the address; a place that is no project yet is only here.
  const startHosts = all.filter((h) => h.up && canStartProject(h.host))
  const [other, setOther] = useState<Picked | undefined>(() => (newProject ? { at: startHosts[0] ?? all.find((h) => h.up) ?? all[0]!, ask: {} } : undefined))
  const picked: Picked | undefined = place.at && place.project ? { at: place.at, project: place.project } : other
  const at = picked?.at ?? startHosts[0] ?? all.find((h) => h.up) ?? all[0]!
  const { host } = at
  const project = picked && 'project' in picked ? picked.project : undefined
  const asked = picked && 'ask' in picked ? picked.ask : undefined
  // Another project keeps what was written: only its place changes.
  const box = useBox('lead')
  const checked = useChecked(host, asked, box.text)
  const [pick, setPick] = useState(AUTOMATIC)
  const [more, setMore] = useState(NO_MORE)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const field = useRef<HTMLTextAreaElement>(null)
  /** The run of a start taken back to be edited, where its files are. */
  const [edited, setEdited] = useState<{ host: string; run: string }>()
  const key = project && choiceKey(project)
  useEffect(() => {
    setPick({ ...AUTOMATIC, ...(key ? loadChoice(key) : {}) })
    setMore(NO_MORE)
    setError('')
  }, [key])
  useEffect(() => void (matchMedia('(pointer: fine)').matches && field.current?.focus()), [key, asked]) // lang:ok: CSS media query
  const repo = project?.repo ?? ''
  const rules = useRules(host, repo)
  const routeRepo = repo || project?.folder || (checked.place && (checked.place.kind === PlaceKind.REPO || checked.place.kind === PlaceKind.FOLDER) ? checked.place.path : '')
  const on = useStartOn(host, 'lead', repo, pick, setPick, rules.picked.mode, rules.picked.pace, routeRepo)
  const list = starts((s) => s.by)
  const daemon = useHostState(host, (s) => s.daemon)
  const off = useHostState(host, (s) => JSON.stringify(kindsOff(s.settings)))
  const setup = useMemo(() => setupOf(daemon, JSON.parse(off) as string[]), [daemon, off])
  const blocked = !!setup?.blocked
  // General is where someone new starts: what this computer lacks is said there.
  const card = useSetupCard(host)
  const first = !!project?.general && project.leads.length + project.earlier.length === 0

  const written = !!box.text.trim() || box.files.length > 0
  const ready = written && !busy && at.up && !on.problem && !blocked && (project || (asked && checked.place && !checked.problem && !checked.loading))
  async function start() {
    if (!written || busy || blocked) return
    if (!picked) return setError(t('Pick where it works first.'))
    if (!ready) return
    setBusy(true)
    setError('')
    try {
      const where = project ? { project } : { place: checked.place!, firstCommit: checked.firstCommit, name: asked!.name, github: !!asked!.github }
      const sent = box.text
      const run = edited?.host === host.info.id ? edited.run : undefined
      const agent = await startLead(app, host, where, { text: box.text.trim(), files: box.files, kind: on.kind, pick, more, ...rules.picked, run })
      setEdited(undefined)
      box.setText((cur) => (cur === sent ? '' : cur))
      box.setFiles([])
      setOther(undefined)
      setMore(NO_MORE)
      if (agent) go({ at: 'agent', host: host.info.id, agent: agent.id })
      else if (project) go({ at: 'new' }, true)
    } catch (e) {
      setError(refusal(e))
      // The run taken up again may be what was refused: the next try makes its own.
      setEdited(undefined)
      // Its files may have changed since the list was shown: it is read again.
      if (asked) checked.again()
    } finally {
      setBusy(false)
    }
  }
  const pickWhere = (p: Picked) => {
    setError('')
    setOther('ask' in p ? p : undefined)
    if ('project' in p) go(newRoute(p.project), true)
    else if (!newProject) go(newRoute(undefined), true)
  }
  const asNewProject = checked.place?.kind === PlaceKind.NEW || (!!asked && !asked.path && !asked.url)
  const message = (
    <MessageBox
      box={box} host={host} kind={on.kind} field={field} language={more.language || undefined}
      label={t('Task')} placeholder={asNewProject ? t('Describe the project') : t('Describe the task')}
      onSend={() => void start()}
      chips={<>{on.chips}{!more.plain && rules.chips}<MoreButton host={host} more={more} onMore={setMore} kind={on.kind} repo={repo} general={project?.general} /></>}
      send={<Action type="button" fill={project ? 'tone' : 'accent'} disabled={!ready} onClick={() => void start()} title={t('Enter starts it')} className="ml-1 h-[38px] rounded-[11px] px-[18px] text-[15px] max-md:rounded-full">{busy ? t('Starting…') : t('Start')}</Action>}
    />
  )
  const said = [error || (written ? on.problem : '')].filter(Boolean).map((e) => <p key={e} role="alert" className="text-sm text-destructive">{e}</p>)
  const restore = (h: HostLists, s: ProjectStart) => {
    const p = s.place
    if (!p) return
    setError('')
    const known = projects.find((x) => x.hostId === h.host.info.id && (p.path ? x.repo === p.path : x.group === p.name))
    if (known) return pickWhere({ at: h, project: known })
    setOther(p.kind === PlaceKind.REMOTE ? { at: h, ask: { url: p.url, name: p.name } } : p.kind === PlaceKind.NEW ? { at: h, ask: { name: p.shownPath || p.name, github: s.github } } : { at: h, ask: { path: p.path } })
  }
  const cards = all.flatMap((h) => (list[h.host.info.id] ?? []).filter((s) => !isWorker(s)).map((s) => (
    <StartCard key={s.id} host={h.host} start={s} onBack={(message) => { takeBack(box, message); setEdited({ host: h.host.info.id, run: s.runId }) }} onEdit={() => restore(h, s)} />
  )))
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <div className="mx-auto flex w-full max-w-[860px] flex-col gap-4.5 px-4 pt-5 pb-4 md:min-h-full md:justify-center md:px-7 md:py-10">
          <h1 className={cn(TITLE, phone && 'sr-only')}>{asNewProject ? t('New project') : t('New lead')}</h1>
          {cards}
          <div className="flex flex-col gap-2.5">
            <h2 className="text-[15px] font-bold">{t('Where?')}</h2>
            <Where all={all} projects={projects} picked={picked} checked={checked} onPick={pickWhere} phone={phone} />
          </div>
          {asNewProject && startHosts.length > 1 && (
            <div role="radiogroup" aria-label={t('Computer')} className="flex flex-wrap gap-1.5">
              {startHosts.map((h) => <button key={h.host.info.id} type="button" role="radio" aria-checked={h === at} onClick={() => { setError(''); setOther({ at: h, ask: { ...asked, github: false } }) }} className={cn('h-9 cursor-pointer rounded-full border-[1.5px] px-3.5 text-sm font-semibold coarse:h-11', h === at ? 'border-tone bg-secondary' : 'border-transparent bg-soft')}>{h.host.info.name}</button>)}
            </div>
          )}
          {asked && <PlaceNotes ask={asked} checked={checked} onAsk={(a) => setOther({ at, ask: a })} />}
          {blocked && setup && <SetupCard host={host} setup={setup} hideSkip className="bg-card" />}
          {!blocked && first && card && <SetupCard host={host} setup={card} className="bg-card" />}
          {!phone && message}
          {!phone && said}
          {!blocked && first && <><FirstChips onWrite={(text) => (box.setText(text), field.current?.focus())} /><FirstSteps at={at} /></>}
          {!phone && !blocked && host && <TrustCard host={host} />}
        </div>
      </div>
      {phone && <div className="flex shrink-0 flex-col gap-2 px-3 pb-3">{said}{message}</div>}
    </div>
  )
}

/** One more agent for a run that is there. */
export function AddAgent({ place, phone }: { place: Place; phone: boolean }) {
  const { at, lead } = place
  if (!at || !lead) return <Empty title={t('This run is gone')} action={<Action onClick={() => go({ at: 'all' })}>{t('All projects')}</Action>}>{t('It was deleted.')}</Empty>
  return <Add key={lead.run.id} at={at} lead={lead} project={place.project} phone={phone} />
}

function Add({ at, lead, project, phone }: { at: HostLists; lead: NonNullable<Place['lead']>; project?: Project; phone: boolean }) {
  const { host } = at
  const box = useBox(`add:${lead.run.id}`)
  const [pick, setPick] = useState(AUTOMATIC)
  const [more, setMore] = useState(NO_MORE)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  // A super project's agent works in one of its repos.
  const repos = project?.parts ?? []
  const [repo, setRepo] = useState(repos[0]?.repo ?? lead.agent?.repo ?? '')
  const field = useRef<HTMLTextAreaElement>(null)
  useEffect(() => void (matchMedia('(pointer: fine)').matches && field.current?.focus()), []) // lang:ok: CSS media query
  const on = useStartOn(host, 'worker', repo, pick, setPick, lead.run.mode, lead.run.pace)
  const list = starts((s) => s.by[host.info.id])
  const cards = (list ?? []).filter((s) => isWorker(s) && s.runId === lead.run.id).map((s) => <StartCard key={s.id} host={host} start={s} onBack={(message) => takeBack(box, message)} />)
  const ready = (!!box.text.trim() || box.files.length > 0) && !busy && at.up && !on.problem
  async function start() {
    if (!ready) return
    setBusy(true)
    setError('')
    try {
      const sent = box.text
      const agent = await startWorker(host, lead.run.id, repo, { text: box.text.trim(), files: box.files, kind: on.kind, pick, more, mode: '', pace: '' })
      box.setText((cur) => (cur === sent ? '' : cur))
      if (agent) go({ at: 'agent', host: host.info.id, agent: agent.id })
      else {
        box.setFiles([])
        setBusy(false)
      }
    } catch (e) {
      setError(refusal(e))
      setBusy(false)
    }
  }
  const message = (
    <MessageBox box={box} host={host} kind={on.kind} field={field} runId={lead.run.id} language={more.language || undefined} label={t('Task')} placeholder={t('Describe its task')} onSend={() => void start()} chips={<>{on.chips}<MoreButton host={host} more={more} onMore={setMore} kind={on.kind} repo={repo} worker /></>} send={<Action fill="tone" disabled={!ready} onClick={() => void start()} className="ml-1 h-[38px] rounded-[11px] px-[18px] text-[15px] max-md:rounded-full">{busy ? t('Starting…') : t('Start')}</Action>} />
  )
  const said = (error || (box.text.trim() && on.problem)) && <p role="alert" className="text-sm text-destructive">{error || on.problem}</p>
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex w-full max-w-[860px] flex-col gap-4.5 px-4 pt-5 pb-4 md:min-h-full md:justify-center md:px-7 md:py-10">
          <h1 className={cn(TITLE, 'text-balance')}>{t('Add an agent to {title}', { title: leadTitle(lead, at.lists) })}</h1>
          {cards}
          {repos.length > 0 && (
            <div role="radiogroup" aria-label={t('Repo')} className="flex flex-wrap gap-2">
              {repos.map((r) => <button key={r.key} type="button" role="radio" aria-checked={r.repo === repo} onClick={() => setRepo(r.repo)} className={cn('h-9 cursor-pointer rounded-full border-[1.5px] px-3.5 text-sm font-semibold coarse:h-11', r.repo === repo ? 'border-tone bg-secondary' : 'border-transparent bg-soft')}>{r.name}</button>)}
            </div>
          )}
          {!phone && message}
          {!phone && said}
        </div>
      </div>
      {phone && <div className="flex shrink-0 flex-col gap-2 px-3 pb-3">{said}{message}</div>}
    </div>
  )
}
