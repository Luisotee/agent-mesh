import { Boxes, Check, Compass, Cpu, FolderPen, Palette, Pencil, Pin, Plus, Repeat, SlidersHorizontal, Tag as TagIcon, Trash2, Ungroup } from 'lucide-react'
import type { JsonValue } from '@bufbuild/protobuf'
import { timestampMs } from '@bufbuild/protobuf/wkt'
import { deleteSchedule, listSchedules, setMode, setPace, setSetting, switchSchedule } from '@/actions'
import { hasLevels, levelOf, listOf, nameEntries, withLevel, type Level } from '@/autonomy'
import { useApp, useAppState, useHostState } from '@/context'
import { isGroupFolder, repoName, sameRepo } from '@/derive'
import { ScheduleEventKind, ScheduleRunStatus, type Schedule } from '@/gen/agentmesh/v1/schedule_pb'
import type { HostRuntime } from '@/model'
import { jsonOf } from '@/prefs'
import { cn } from '@/lib/utils'
import { groupsOf } from '@/sidebar'
import { ask } from '../ask'
import { setLook, shelf, splitUp } from '../groups'
import { GROUPS, LOOKS, pinsOf, SHOWN, type Project } from '../lists'
import { go } from '../router'
import { COLOURS } from '../theme'
import { shortTime } from '../words'
import { Toggle } from '../parts/form'
import { normalizePace } from '../parts/chips'
import { openForm } from './form'
import { Btn, Column, Group, Problem, Row, RowsSkeleton, Section, Segments, useAct, useRead, useReadOnly, useUnreached } from './kit'
import { ProjectPage, type Of } from './of'
import { en, t, tr } from '@/lang'

const FREE = 'repos.no_free_models'
const WRITE = 'projects.write_dirs'
const NAMES = [en('Violet'), en('Pink'), en('Sky'), en('Teal'), en('Lime'), en('Indigo')]
const base = (path: string) => repoName(path)
/** A settings entry names a repo by its folder or by its folder's name. */
const names = (entry: string, repo: string) => sameRepo(entry, repo) || entry === base(repo)

export const ProjectSettingsPage = ({ sub }: { sub?: string }) => <ProjectPage id="project" sub={sub}>{(of) => <Body key={of.project.key} {...of} />}</ProjectPage>

function Body({ at, project: p }: Of) {
  const { host } = at
  const unreached = useUnreached(host)
  const locked = useReadOnly(host)
  const settings = useHostState(host, (s) => s.settings)
  if (unreached) return <>{unreached}</>
  // A list written before it was read would drop what other projects have in it.
  const read = Object.keys(settings).length > 0
  return (
    <Column>
      {p.repo && <p className="text-[13.5px] break-all text-muted-foreground">{p.repo}</p>}
      {/* A host without the setting would refuse it. */}
      {settings[LOOKS] && <Look host={host} p={p} locked={locked} />}
      {p.repo && <NewRuns host={host} repo={p.repo} locked={locked} />}
      <Repeated host={host} p={p} locked={locked} />
      {!read ? <RowsSkeleton /> : (
        <>
          {p.repo && hasLevels(settings) && <Autonomy host={host} repo={p.repo} locked={locked} />}
          {p.repo && <Reach host={host} repo={p.repo} locked={locked} />}
          <Super host={host} p={p} locked={locked} />
          <Group>
            <Row icon={Compass} name={t('Guidance')} lines={[t('What you told agents about this project')]} actions={<Btn aria-label={t("Open the project’s guidance")} onClick={() => go({ at: 'page', page: 'guidance', sub: p.repo || `group:${p.group}` })}>{t('Open')}</Btn>} />
          </Group>
        </>
      )}
    </Column>
  )
}

/** How every device shows the project. */
function Look({ host, p, locked }: { host: HostRuntime; p: Project; locked: boolean }) {
  const { busy, act } = useAct()
  const off = locked || busy
  const app = useApp()
  const onHost = useHostState(host, (s) => !!p.repo && pinsOf(s).includes(p.repo))
  const shown = useAppState((s) => !!s.pins[p.hostId]?.includes(p.repo)) || onHost
  const rename = () => ask({ title: t('Rename {name}', { name: p.name }), action: t('Rename'), line: { label: t('Name'), value: p.name }, run: (name) => setLook(host, p, { name: name === base(p.repo) ? '' : name }) })
  const keep = (on: boolean) => act(() => {
    const rest = pinsOf(host.store.getState()).filter((r) => r !== p.repo)
    if (!on) app.unpin(p.hostId, [p.repo])
    return setSetting(host.client, SHOWN, (on ? [...rest, p.repo] : rest) as JsonValue)
  })
  return (
    <Section name={t('Look')}>
      <Group>
        {p.repo && <Row icon={TagIcon} name={t('Name')} lines={[p.name]} actions={!locked && <Btn icon={Pencil} onClick={rename}>{t('Rename')}</Btn>} />}
        <Row icon={Palette} name={t('Colour')} actions={
          <div role="group" aria-label={t("Colour")} className="flex flex-wrap gap-1.5">
            {COLOURS.map((c, i) => {
              const on = p.colour === c
              // The one it has is taken off again: each device then picks.
              return (
                <button key={c} type="button" aria-label={tr(NAMES[i]!)} title={tr(NAMES[i]!)} aria-pressed={on} disabled={off} onClick={() => act(() => setLook(host, p, { colour: on ? '' : c }))} style={{ background: `var(--tone-${i})` }} className="grid size-7 cursor-pointer place-items-center rounded-[9px] text-ink disabled:cursor-default disabled:opacity-45 coarse:size-10">
                  {on && <Check aria-hidden className="size-4" />}
                </button>
              )
            })}
          </div>
        } />
        {p.repo && <Row icon={Pin} name={t('Keep in the rail')} lines={[t('Also with nothing running')]} actions={<Toggle aria-label={t("Keep in the rail")} on={shown} disabled={off} onChange={keep} />} />}
      </Group>
    </Section>
  )
}

function NewRuns({ host, repo, locked }: { host: HostRuntime; repo: string; locked: boolean }) {
  const epoch = useHostState(host, (s) => s.modeEpoch)
  // Naming neither a mode nor a pace reads them.
  const mode = useRead(host, `mode/${repo}`, () => setMode(host.client, { repo }), epoch)
  const { busy, act } = useAct()
  const v = mode.value
  if (!v) return mode.error ? <Problem why={mode.error} onRetry={mode.again} /> : <RowsSkeleton rows={2} />
  const off = locked || busy
  return (
    <Section name={t('New runs')}>
      <Group>
        <Row icon={SlidersHorizontal} name={t('Mode')} actions={<Segments label={t("Mode")} disabled={off} value={v.projectMode || 'inherit'} options={[['inherit', t('Host’s')], ['economy', t('Economy')], ['balanced', t('Balanced')], ['quality', t('Quality')]]} onPick={(x) => act(() => setMode(host.client, { repo }, x).then(mode.again))} />} />
        <Row icon={SlidersHorizontal} name={t('Pace')} actions={<Segments label={t("Pace")} disabled={off} value={normalizePace(v.projectPace) || 'inherit'} options={[['inherit', t('Host’s')], ['patient', t('Patient')], ['normal', t('Normal')], ['urgent', t('Urgent')]]} onPick={(x) => act(() => setPace(host.client, { repo }, x).then(mode.again))} />} />
      </Group>
    </Section>
  )
}

const EVENTS: Partial<Record<ScheduleEventKind, string>> = {
  [ScheduleEventKind.PR_OPENED]: en('When a pull request opens'),
  [ScheduleEventKind.CI_FAILED]: en('When checks fail'),
  [ScheduleEventKind.RUN_FINISHED]: en('When a run finishes'),
  [ScheduleEventKind.DEPLOYED]: en('After a deploy'),
}

function scheduleWhen(s: Schedule): string {
  const at = s.trigger?.trigger
  if (at?.case === 'cron') return at.value.timezone ? `${at.value.spec} (${at.value.timezone})` : at.value.spec
  return tr((at?.case === 'event' && EVENTS[at.value.kind]) || '')
}

function scheduleTimes(s: Schedule): string {
  const next = s.nextFireAt ? shortTime(timestampMs(s.nextFireAt)) : ''
  const last = s.lastRun?.at ? shortTime(timestampMs(s.lastRun.at)) : ''
  if (next && last) return t('Next {next}, last {last}', { next, last })
  return next ? t('Next {next}', { next }) : last ? t('Last {last}', { last }) : ''
}

function scheduleOff(s: Schedule): string {
  if (s.enabled) return ''
  if (s.offBy?.name && !s.offReason) return t('Switched off by {name}', { name: s.offBy.name })
  return s.offReason && t('Off: {why}', { why: s.offReason })
}

/** What starts by itself in the project, whoever set it up. Nothing shows while there is none. */
function Repeated({ host, p, locked }: { host: HostRuntime; p: Project; locked: boolean }) {
  const all = useRead(host, 'schedules', () => listSchedules(host.client))
  const { busy, act } = useAct()
  if (all.error) return <Problem why={all.error} onRetry={all.again} />
  const list = (all.value?.schedules ?? []).filter((s) => { const at = s.target?.repo ?? ''; return p.repo ? sameRepo(at, p.repo) : isGroupFolder(at, p.group ?? '') })
  if (list.length === 0) return null
  const remove = (s: Schedule) => ask({ title: t('Delete {name}?', { name: s.name }), text: t('It starts nothing any more, and its history goes. The runs it started stay.'), action: t('Delete'), danger: true, run: () => deleteSchedule(host.client, s.id).then(all.again) })
  return (
    <Section name={t('Repeated runs')}>
      <Group>
        {list.map((s) => {
          const last = s.lastRun
          const failed = last?.status === ScheduleRunStatus.FAILED
          return (
            <Row key={s.id} icon={Repeat} name={s.name} wrong={failed ? t('The last one failed: {why}', { why: last.detail }) : undefined}
              lines={[scheduleWhen(s), scheduleTimes(s), !failed && last?.detail && t('The last one was skipped: {why}', { why: last.detail }), s.createdBy?.name && t('Set up by {name}', { name: s.createdBy.name }), scheduleOff(s)]}
              actions={<>
                <Toggle aria-label={s.name} on={s.enabled} disabled={locked || busy} onChange={(on) => act(() => switchSchedule(host.client, s.id, on).then(all.again))} />
                {!locked && <Btn icon={Trash2} danger aria-label={t('Delete {name}', { name: s.name })} onClick={() => remove(s)}>{t('Delete')}</Btn>}
              </>} />
          )
        })}
      </Group>
    </Section>
  )
}

function Autonomy({ host, repo, locked }: { host: HostRuntime; repo: string; locked: boolean }) {
  const settings = useHostState(host, (s) => s.settings)
  const { busy, act } = useAct()
  const byName = nameEntries(settings, repo)
  const choose = (level: string) => act(async () => {
    // Two settings move together: when the second write fails the first is put back, so the repo is never left in neither list.
    const done: { key: string; value: string[] }[] = []
    try {
      for (const w of withLevel(settings, repo, level as Level)) {
        await setSetting(host.client, w.key, w.value)
        done.push({ key: w.key, value: listOf(settings, w.key) })
      }
    } catch (e) {
      for (const back of done.reverse()) await setSetting(host.client, back.key, back.value).catch(() => {})
      throw e
    }
  })
  return (
    <Section name={t('What you keep')}>
      <Group>
        <Row icon={SlidersHorizontal} name={t('Autonomy')} lines={[byName.length > 0 && t('{names} in the host’s settings names every project of that folder name: edit it there to lower the level.', { names: byName.map((e) => `“${e}”`).join(', ') })]}
          actions={<Segments label={t("Autonomy")} disabled={locked || busy} value={levelOf(settings, repo)} options={[['default', t('Leads decide')], ['merges', t('I merge')], ['plans', t('I approve plans and merge')]]} onPick={choose} />} />
      </Group>
    </Section>
  )
}

function Reach({ host, repo, locked }: { host: HostRuntime; repo: string; locked: boolean }) {
  const settings = useHostState(host, (s) => s.settings)
  const { busy, act } = useAct()
  const kept = listOf(settings, FREE)
  const keeping = kept.filter((e) => sameRepo(e, repo))
  // An entry written with `~` is the user's own; the switch adds and takes out the full path only.
  const byHand = keeping.find((e) => e.startsWith('~'))
  const free = (allowed: boolean) => act(() => {
    const next = listOf(host.store.getState().settings, FREE).filter((e) => !sameRepo(e, repo))
    return setSetting(host.client, FREE, allowed ? next : [...next, repo])
  })
  const all = (jsonOf(settings[WRITE]) ?? {}) as Record<string, string[]>
  // The first key in order that names the repo is the host's answer; a full path sorts before a name.
  const dirs = all[Object.keys(all).filter((k) => names(k, repo)).sort()[0] ?? ''] ?? []
  const nextWriteDirs = (nextDirs: string[]): JsonValue => {
    // Under the repo's full path only: an entry by name is other projects' too.
    const now = (jsonOf(host.store.getState().settings[WRITE]) ?? {}) as Record<string, string[]>
    const next = Object.fromEntries(Object.entries(now).filter(([k]) => k.startsWith('~') || !sameRepo(k, repo)))
    // None still has to be said when another entry would cover the repo.
    if (nextDirs.length > 0 || Object.keys(next).some((k) => names(k, repo))) next[repo] = nextDirs
    return next as JsonValue
  }
  const edit = () => openForm({
    title: t('Also writes to'), about: t('Folders outside the project its agents may change.'), verb: t('Save'),
    fields: [{ key: 'dirs', label: t('One on each line'), kind: 'text', rows: 4, value: dirs.join('\n'), mono: true }],
    run: async (v) => {
      const nextDirs = v.lines('dirs')
      if (dirs.length > 0 && nextDirs.length === 0) {
        setTimeout(() => ask({ title: t('Clear write folders?'), text: t('Removes “{current}” so agents write only in this project’s folder.', { current: dirs.join(', ') }), action: t('Clear'), danger: true, run: () => setSetting(host.client, WRITE, nextWriteDirs([])) }), 0)
        return
      }
      await setSetting(host.client, WRITE, nextWriteDirs(nextDirs))
    },
  })
  return (
    <Section name={t('Reach')}>
      <Group>
        {settings[FREE] && <Row icon={Cpu} name={t('Models that train on your data')} lines={[byHand && t('Kept by “{entry}” in the host’s settings', { entry: byHand })]} actions={<Toggle aria-label={t("Models that train on your data")} on={keeping.length === 0} disabled={locked || busy || !!byHand} onChange={free} />} />}
        {settings[WRITE] && <Row icon={FolderPen} name={t('Also writes to')} lines={[dirs.length > 0 ? dirs.join(', ') : t('Only its own folder')]} actions={!locked && <Btn icon={Pencil} aria-label={t("Edit write folders")} onClick={edit}>{t('Edit')}</Btn>} />}
      </Group>
    </Section>
  )
}

/** The super project a repo is in, or the way to start one. */
function Super({ host, p, locked }: { host: HostRuntime; p: Project; locked: boolean }) {
  const app = useApp()
  // Read from the setting itself: a selector that builds an object draws without end.
  const setting = useHostState(host, (s) => s.settings[GROUPS])
  const groups = groupsOf(jsonOf(setting))
  const name = p.group ?? Object.keys(groups).find((n) => groups[n]!.some((m) => names(m, p.repo)))
  const split = () => ask({ title: t('Split up the super project?'), text: t('Its repos are listed on their own again. Nothing in them changes.'), action: t('Split up'), danger: true, run: () => splitUp(host, name!).then(() => app.notify(t('Split up'))) })
  return (
    <Section name={t('Super project')}>
      <Group>
        {name
          ? <Row icon={Boxes} name={name} lines={[(groups[name] ?? []).map(base).join(', ')]} actions={!locked && <Btn icon={Ungroup} onClick={split}>{t('Split up')}</Btn>} />
          : <Row icon={Boxes} name={t('On its own')} lines={[t('A super project’s leads work across its repos')]} actions={!locked && <Btn icon={Plus} aria-label={t("Group with other projects")} onClick={() => shelf.setState({ picking: { hostId: host.info.id, project: p } })}>{t('Group')}</Btn>} />}
      </Group>
    </Section>
  )
}
