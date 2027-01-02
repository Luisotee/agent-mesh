import { toJson, type JsonValue } from '@bufbuild/protobuf'
import { ValueSchema } from '@bufbuild/protobuf/wkt'
import { Bell, Bot, ChevronDown, ChevronRight, Folder, FolderCog, Gauge, GitPullRequest, Globe, House, Info, Keyboard, Mic, Palette, Pencil, RefreshCw, Search, Send, Settings as Cog, SlidersHorizontal, Undo2, type LucideIcon } from 'lucide-react'
import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { resetSetting, setSetting } from '@/actions'
import { cliChoices, cliName, cliUnavailable } from '@/cli'
import { Input } from '@/components/ui/input'
import { Popover } from '@/components/ui/popover'
import { useApp, useAppState, useHostState } from '@/context'
import type { Setting } from '@/gen/agentmesh/v1/types_pb'
import { chordFromEvent, displayChord, parseChord, sameChord } from '@/keys'
import { hostLocalEngines } from '@/local-engines'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { asksOnReset, controlFor, fromText, isEmptyValue, isSecretName, labelOf, PER_PROJECT, sectionsOf, toText, valuePreview, type Control } from '@/settings-form'
import { themes } from '@/theme'
import { ask } from '../ask'
import { takenByBrowser } from '../keys'
import { IconButton } from '../parts/bits'
import { Toggle } from '../parts/form'
import { go, href, up } from '../router'
import { RAIL } from '../theme'
import { useLists } from '../use'
import { openForm } from './form'
import { Beside, Blank, Btn, Column, Entries, Entry, Group, MenuButton, Page, Pick, Row, RowsSkeleton, Section, tell, usePageHost, useReadOnly, useUnreached } from './kit'
import { LocalModels } from './local'
import { IdleRow, PushRow } from './push'
import { chooseLanguage, chosenLanguage, en, LANGUAGES, t, tn, tr, currentLanguage } from '@/lang'

/** Settings that do nothing in a browser: a window's own, and the second key of the search, which its row shows. */
const NOT_HERE = new Set(['app.dock.new_agents', 'app.tray.close_to_tray', 'local.prefer'])
const PALETTE_TOO = 'app.keys.search'
const LOCAL = en('Local models')
const CLI_IDS = ['claude', 'agy', 'opencode', 'opencode-go', 'copilot', 'codex', 'cursor', 'grok']
/** The small groups a long section is cut into, by the start of the key; what none of them takes comes first, after TRUST. */
const TOPICS: [string, string[]][] = [
  [en('Trust'), ['agents.trusted', 'connectors.leads_approve', 'secrets.leads_approve']],
  [en('Leads and runs'), ['leads.', 'mode.', 'pace.', 'titles.', 'idle_retire', 'restart.']],
  ['CLIs', ['agents.' /* lang:ok: a term */, 'launch.', 'canary.']],
  [en('CLIs by role'), ['roles.']],
  [en('Local engines'), ['local.']],
  [en('Knowledge'), ['knowledge.']],
  [en('Web chat apps'), ['webapps.']],
  [en('Quota'), ['quota_', 'usage.']],
  [en('At a limit'), ['limits.', 'accounts.']],
  [en('This computer'), ['min_free_mb', 'caps.', 'housekeeping.', 'memory_', 'worker_']],
]
/** The place of the first in TOPICS, which heads its page. */
const TRUST = 0
const ICONS: Record<string, LucideIcon> = { Appearance: Palette, Notifications: Bell, Shortcuts: Keyboard, 'Agents and models': Bot, Reviews: GitPullRequest, 'Projects and autonomy': Folder, 'Voice and recordings': Mic, 'Limits and quota': Gauge, Delivery: Send, 'Remote access': Globe, Updates: RefreshCw, [LOCAL]: House }

const slug = (group: string) => group.toLowerCase().replace(/[^a-z0-9]+/g, '-')
const json = (v: Setting['value']): unknown => (v ? toJson(ValueSchema, v) : undefined)
const word = (choice: string) => (choice === '' ? t('Default') : CLI_IDS.includes(choice) ? cliName(choice) : choice.charAt(0).toUpperCase() + choice.slice(1).replace(/[_-]/g, ' '))
const controlOf = (s: Setting): Control => controlFor(s.schema?.type ?? 'json', s.schema?.choices ?? [], { unit: s.schema?.unit || undefined, zero: s.schema?.zero || undefined })

/** One line of a group: a setting, or one and its copies for each CLI. */
interface Item { key: string; head?: Setting; clis: [cli: string, setting: Setting][] }
function itemsOf(rows: Setting[]): Item[] {
  const out: Item[] = []
  for (const s of rows) {
    const at = s.key.lastIndexOf('.')
    const cli = at > 0 && CLI_IDS.includes(s.key.slice(at + 1)) ? s.key.slice(at + 1) : ''
    const key = cli ? s.key.slice(0, at) : s.key
    let item = out.find((i) => i.key === key)
    if (!item) out.push((item = { key, clis: [] }))
    if (cli) item.clis.push([cli, s])
    else item.head = s
  }
  return out
}

/** The computer's settings, made from the list it sends: its groups at the left, a row for each with a control by its type. */
export function SettingsPage({ sub }: { sub?: string }) {
  const host = usePageHost()
  const unreached = useUnreached(host)
  const settings = useHostState(host, (s) => s.settings)
  const daemon = useHostState(host, (s) => s.daemon)
  const hosts = useAppState((s) => s.hosts)
  // The address holds a group, or the key of a setting something asked to show.
  const asked = sub && /[._]/.test(sub) ? sub : ''
  const [query, setQuery] = useState(asked)
  useEffect(() => { if (asked) setQuery(asked) }, [asked])
  const first = hosts[0] === host
  const unavailable = useMemo(() => Object.fromEntries(cliChoices(settings, daemon).flatMap((c) => { const why = cliUnavailable(c); return why ? [[c.kind, why] as const] : [] })), [settings, daemon])
  const listed = useMemo(() => Object.values(settings).filter((s) => !NOT_HERE.has(s.key) && (first || !/^app\.(theme|keys\.|chat_keys\.)/.test(s.key))), [settings, first])
  const all = useMemo(() => sectionsOf(listed, '', false, unavailable), [listed, unavailable])
  const found = useMemo(() => (query.trim() ? sectionsOf(listed, query, false, unavailable) : []), [listed, query, unavailable])
  const searching = query.trim() !== ''
  const names = [...all.map((s) => s.group), ...(hostLocalEngines(daemon) ? [LOCAL] : [])]
  const picked = names.find((n) => slug(n) === sub)
  const at = picked ?? names[0]
  const list = (
    <>
      <Input type="search" aria-label={t("Search settings")} placeholder={t("Search settings")} value={query} onChange={(e) => setQuery(e.target.value)} className="shrink-0" />
      <Entries>
        {names.map((n) => <Entry key={n} icon={ICONS[n] ?? Cog} name={tr(n)} on={!searching && n === at} href={href({ at: 'page', page: 'settings', sub: slug(n) })} />)}
        {daemon?.capabilities.includes('general') && <Entry icon={Undo2} name={t('Changes')} on={false} href={href({ at: 'page', page: 'changes' })} />}
      </Entries>
    </>
  )
  // The search finds the language too, though no host lists it.
  const asks = searching && ['language' /* lang:ok: a search word */, t('Language').toLowerCase()].some((w) => w.includes(query.trim().toLowerCase()))
  const language = asks && !found.some((s) => [...s.shown, ...s.advanced].some((x) => x.key === 'app.theme'))
  // On a phone a search shows its finds in the place of the groups.
  const sections = searching ? found : all.filter((s) => s.group === at)
  const detail = (
    <Column key={searching ? 'search' : at}>
      {searching && <Input type="search" aria-label={t("Search settings")} value={query} onChange={(e) => setQuery(e.target.value)} className="md:hidden" />}
      {!searching && at === LOCAL && <LocalModels host={host} />}
      {language && <Language />}
      {sections.map((s) => <Part key={s.group} host={host} {...s} searching={searching} />)}
      {searching && found.length === 0 && !language && <Blank icon={Search}>{t('No setting matches')}</Blank>}
    </Column>
  )
  return (
    <Page id="settings" hosts within={searching ? { name: t('Settings'), up: () => setQuery('') } : picked ? { name: tr(picked), up: () => up({ at: 'page', page: 'settings' }) } : undefined}>
      {unreached ? <Column><Language />{unreached}</Column> : listed.length === 0 ? <Column><Language /><RowsSkeleton rows={6} label={t("Reading the settings")} /></Column> : (
        // A pick in the list ends a search.
        <div className="contents" onClickCapture={(e) => searching && e.target instanceof Element && e.target.closest('a[href^="#/settings/settings"]') && setQuery('')}>
          <Beside list={list} open={searching || !!picked}>{detail}</Beside>
        </div>
      )}
    </Page>
  )
}

function Part({ host, group, shown, advanced, clis, searching }: { host: HostRuntime; searching: boolean } & ReturnType<typeof sectionsOf<Setting>>[number]) { // lang:ok: types
  const theme = [...shown, ...advanced].find((s) => s.key === 'app.theme')
  const perProject = shown.some((s) => PER_PROJECT.has(s.key))
  const items = itemsOf(shown.filter((s) => s.key !== 'app.theme' && s.key !== PALETTE_TOO && !PER_PROJECT.has(s.key)))
  const topic = (key: string) => TOPICS.findIndex(([, starts]) => starts.some((p) => key.startsWith(p) || p === `${key}.`))
  const by = new Map<number, Item[]>()
  // The switch comes before what follows it.
  items.sort((a, b) => Number(b.key === 'agents.trusted') - Number(a.key === 'agents.trusted'))
  for (const i of items) by.set(topic(i.key), [...(by.get(topic(i.key)) ?? []), i])
  if ((perProject || group === 'Notifications') && !by.has(-1)) by.set(-1, [])
  return (
    <>
      {theme && <Language />}
      {theme && <Themes host={host} setting={theme} />}
      {[...by].sort(([a], [b]) => (a === TRUST ? -2 : a) - (b === TRUST ? -2 : b)).map(([cut, rows]) => (
        <Section key={cut} name={cut < 0 ? tr(group) : tr(TOPICS[cut]![0])}>
          <Group>
            {cut < 0 && group === 'Notifications' && <PushRow host={host} />}
            {cut < 0 && group === 'Notifications' && <IdleRow />}
            {rows.map((i) => <ItemRows key={i.key} host={host} item={i} />)}
            {cut < 0 && perProject && <PerProject host={host} />}
          </Group>
        </Section>
      ))}
      {clis.map((c) => <Fold key={c.cli} name={c.name} rows={c.rows} host={host} />)}
      {advanced.length > 0 && <Fold name={t('Advanced')} rows={advanced.filter((s) => s.key !== 'app.theme')} host={host} open={searching} />}
    </>
  )
}

/** Rows that open on request: a CLI's, or the tuning most people never touch. */
function Fold({ name, rows, host, open: start = false }: { name: string; rows: Setting[]; host: HostRuntime; open?: boolean }) {
  const [open, setOpen] = useState(start)
  const Mark = open ? ChevronDown : ChevronRight
  return (
    <section aria-label={name} className="flex flex-col items-start gap-2">
      <button type="button" aria-expanded={open} onClick={() => setOpen(!open)} className="flex min-h-8 cursor-pointer items-center gap-2 rounded-[9px] px-1.5 text-[15px] font-semibold hover:bg-soft coarse:min-h-11">
        <Mark aria-hidden className="size-4 text-muted-foreground" />{name}<span className="font-normal text-muted-foreground tabular-nums">{rows.length}</span>
      </button>
      {open && <Group className="w-full">{rows.map((s) => <SettingRow key={s.key} host={host} setting={s} />)}</Group>}
    </section>
  )
}

function ItemRows({ host, item }: { host: HostRuntime; item: Item }) {
  const [open, setOpen] = useState(false)
  const { head, clis } = item
  if (clis.length === 0 || (!head && clis.length === 1)) return <SettingRow host={host} setting={head ?? clis[0]![1]} />
  const [cli, one] = clis[0]!
  const name = tr(head ? labelOf(head) : labelOf(one).replace(new RegExp(`[\\s:,(-]*${cliName(cli).replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}\\)?`, 'i'), ''))
  const toggle = <Btn icon={open ? ChevronDown : ChevronRight} aria-expanded={open} aria-label={t('{name}, for each CLI', { name })} onClick={() => setOpen(!open)}>{t('Per CLI')}</Btn>
  return (
    <>
      {head ? <SettingRow host={host} setting={head} more={toggle} /> : <Line name={name}>{toggle}</Line>}
      {open && clis.map(([c, s]) => <SettingRow key={c} host={host} setting={s} name={cliName(c)} inner />)}
    </>
  )
}

/** The name of a line and its controls; those too wide for the name beside them go under it. */
function Line({ name, about, inner, children, setting, below }: { name: string; about?: ReactNode; inner?: boolean; children: ReactNode; setting?: string; below?: ReactNode }) {
  return (
    <li data-setting={setting} className={cn('flex min-h-[52px] flex-wrap items-center gap-x-2.5 gap-y-1.5 py-2 pr-3 pl-4 text-[15px]', inner && 'pl-[38px]')}>
      <span className="flex min-w-[min(220px,100%)] flex-1 items-center gap-1.5 max-md:min-w-[45%]"><span className="min-w-0">{name}</span>{about}</span>
      <span className="ml-auto flex max-w-full flex-wrap items-center justify-end gap-1.5">{children}</span>
      {below}
    </li>
  )
}

function resetReason(s: Setting): string {
  const control = controlOf(s)
  const current = valuePreview(control, json(s.value), displayChord)
  const fallback = valuePreview(control, json(s.default), displayChord)
  const maintainers = s.defaultSource.startsWith('maintainers:')
  const secret = isSecretName(s.key, s.schema?.summary ?? '')
  if (current && fallback) {
    return secret
      ? t('Replaces “{current}” with the default ({fallback}). The stored secret itself stays.', { current, fallback })
      : t('Replaces “{current}” with the default ({fallback}).', { current, fallback })
  }
  if (current && maintainers) {
    return secret
      ? t('Removes “{current}” and follows the maintainers’ default. The stored secret itself stays.', { current })
      : t('Removes “{current}” and follows the maintainers’ default.', { current })
  }
  if (current) {
    return secret
      ? t('Removes “{current}” and leaves it unset. The stored secret itself stays.', { current })
      : t('Removes “{current}” and leaves it unset.', { current })
  }
  if (fallback) {
    return secret
      ? t('Replaces the empty value you set with the default ({fallback}). The stored secret itself stays.', { fallback })
      : t('Replaces the empty value you set with the default ({fallback}).', { fallback })
  }
  if (maintainers) {
    return secret
      ? t('Clears what you set and follows the maintainers’ default. The stored secret itself stays.')
      : t('Clears what you set and follows the maintainers’ default.')
  }
  return secret
    ? t('Clears what you set and falls back to the default. The stored secret itself stays.')
    : t('Clears what you set and falls back to the default.')
}

function clearReason(s: Setting, current: string): string {
  return isSecretName(s.key, s.schema?.summary ?? '')
    ? t('Removes “{current}” and leaves it empty. The stored secret itself stays.', { current })
    : t('Removes “{current}” and leaves it empty.', { current })
}

function SettingRow({ host, setting: s, name = tr(labelOf(s)), more, inner }: { host: HostRuntime; setting: Setting; name?: string; more?: ReactNode; inner?: boolean }) {
  const app = useApp()
  const second = useHostState(host, (st) => (s.key === 'app.keys.palette' ? st.settings[PALETTE_TOO] : undefined))
  const readOnly = useReadOnly(host)
  const [note, setNote] = useState('')
  const reset = (of: Setting, as: string) => {
    const run = () => resetSetting(host.client, of.key)
    if (asksOnReset(of)) ask({ title: t('Reset {name}?', { name: as }), text: resetReason(of), action: t('Reset'), danger: true, run })
    else void tell(app, run)
  }
  const undo = (of: Setting, as: string) => of.isSet && !readOnly && <IconButton icon={Undo2} label={t('Reset {name}', { name: as })} size={17} onClick={() => reset(of, as)} />
  return (
    <Line name={name} inner={inner} setting={s.key} about={<About setting={s} name={name} />} below={note && <p role="alert" className="w-full text-sm text-needtx">{note}</p>}>
      {undo(s, name)}
      {more}
      {second && <>{undo(second, t('the second shortcut'))}<ControlOf host={host} setting={second} name={t('{name}, second', { name })} say={setNote} disabled={readOnly} /></>}
      <ControlOf host={host} setting={s} name={name} say={setNote} disabled={readOnly} />
    </Line>
  )
}

/** What a setting does, its key and its default, behind the "i". */
function About({ setting: s, name }: { setting: Setting; name: string }) {
  const text = tr(s.schema?.summary ?? '')
  const std = json(s.default)
  return (
    <Popover side="bottom" className="flex w-80 flex-col gap-2 p-3.5 text-sm" trigger={<button type="button" aria-label={t('About {name}', { name })} className="grid size-6 shrink-0 cursor-pointer place-items-center rounded-lg text-muted-foreground hover:bg-soft hover:text-foreground coarse:-my-2 coarse:size-11"><Info aria-hidden className="size-3.5" /></button>}>
        {text && <p>{text.charAt(0).toUpperCase() + text.slice(1)}</p>}
        <p className="font-mono text-xs break-all text-muted-foreground">{s.key}</p>
        {s.isSet && std !== undefined && <p className="line-clamp-4 text-[13px] break-words text-muted-foreground">{t('Default: {value}', { value: typeof std === 'string' ? std || t('none') : JSON.stringify(std) })}</p>}
        {!s.isSet && s.defaultSource?.startsWith('maintainers:') && <p className="text-[13px] text-muted-foreground">{t('Kept current by agent-mesh’s maintainers until you set it.')}</p>}
        {s.schema?.restart && <p className="text-[13px] text-needtx">{t('Takes effect after agent-mesh restarts.')}</p>}
    </Popover>
  )
}

function ControlOf({ host, setting: s, name, say, disabled }: { host: HostRuntime; setting: Setting; name: string; say: (why: string) => void; disabled: boolean }) {
  const app = useApp()
  const control = controlOf(s)
  const now = json(s.value)
  const set = (v: JsonValue) => tell(app, () => setSetting(host.client, s.key, v))
  switch (control.kind) {
    case 'bool':
      return <Toggle aria-label={name} on={now === true} disabled={disabled} onChange={(on) => void set(on)} />
    case 'select':
      return <Pick label={name} disabled={disabled} value={word(toText(control, now))} entries={control.choices.map((c) => ({ label: word(c), checked: c === now, onSelect: () => void set(c) }))} />
    case 'multi': {
      const on = Array.isArray(now) ? (now as string[]) : []
      return (
        <span role="group" aria-label={name} className="flex flex-wrap gap-1">
          {control.choices.map((c) => <button key={c} type="button" aria-pressed={on.includes(c)} disabled={disabled} onClick={() => void set(control.choices.filter((x) => (x === c ? !on.includes(c) : on.includes(x))))} className={cn('cursor-pointer rounded-lg px-2.5 py-1 text-[13.5px] disabled:cursor-default disabled:opacity-50 coarse:min-h-10', on.includes(c) ? 'bg-primary text-primary-foreground' : 'bg-soft hover:bg-hover')}>{word(c)}</button>)}
        </span>
      )
    }
    case 'shortcut':
      return <Chord host={host} id={s.key} name={name} value={typeof now === 'string' ? now : ''} bare={!!control.bare} save={(v) => void set(v)} clear={() => ask({ title: t('Clear {name}?', { name }), text: clearReason(s, displayChord(typeof now === 'string' ? now : '')), action: t('Clear'), danger: true, run: () => setSetting(host.client, s.key, '') })} say={say} disabled={disabled} />
    default: { // lang:ok: code
      const text = toText(control, now)
      const shown = (control.kind === 'number' || control.kind === 'text') && text ? valuePreview(control, now) : control.kind === 'json' ? t('Edit') : control.kind === 'lines' ? (Array.isArray(now) && now.length > 0 ? (now.length === 1 ? String(now[0]) : tn('{n} set', '{n} set', now.length)) : t('None')) : text || t('Not set')
      const edit = () => openForm({
        title: name, about: s.schema?.summary && tr(s.schema.summary), verb: t('Save'),
        fields: [control.kind === 'lines' ? { key: 'v', label: t('One on each line, the first one first'), kind: 'text', rows: 6, value: text } : control.kind === 'json' ? { key: 'v', label: 'JSON' /* lang:ok: a format name */, kind: 'text', rows: 8, value: text, mono: true } : { key: 'v', label: control.kind === 'number' && control.seconds ? t('Seconds') : (control.kind === 'number' || control.kind === 'text') && control.unit && control.unit !== 'seconds' ? t('Value ({unit})', { unit: control.unit === 'percent' ? '%' : tr(control.unit) }) : t('Value'), kind: 'line', value: text, number: control.kind === 'number' && control.min >= 0 }],
        run: async (v) => {
          const p = fromText(s.schema?.type ?? 'json', control, v.raw('v'))
          if (!p.ok) throw new Error(p.error.charAt(0).toUpperCase() + p.error.slice(1))
          if (asksOnReset(s) && !isEmptyValue(now) && isEmptyValue(p.value)) {
            const current = valuePreview(control, now, displayChord)
            setTimeout(() => ask({ title: t('Clear {name}?', { name }), text: clearReason(s, current), action: t('Clear'), danger: true, run: () => setSetting(host.client, s.key, p.value) }), 0)
            return
          }
          await setSetting(host.client, s.key, p.value)
        },
      })
      return <Btn icon={Pencil} aria-label={t('Edit {name}: {value}', { name, value: shown })} disabled={disabled} onClick={edit} className="max-w-56"><span className="truncate">{shown}</span></Btn>
    }
  }
}

/** The keys a chat key may be alone (the daemon's `bareChatKeys`). */
const BARE = ['Escape', 'ArrowUp', 'ArrowDown', 'PageUp', 'PageDown'] // lang:ok: key names

/** A shortcut: a click, then the keys. Escape leaves it, Backspace takes it away; one another command has is refused, since the second would be dead. */
function Chord({ host, id, name, value, bare, save, clear, say, disabled }: { host: HostRuntime; id: string; name: string; value: string; bare: boolean; save: (v: string) => void; clear: () => void; say: (why: string) => void; disabled: boolean }) {
  const settings = useHostState(host, (s) => s.settings)
  const [recording, setRecording] = useState(false)
  const other = (chord: string): string | undefined => {
    const want = parseChord(chord)
    return want && Object.values(settings).filter((s) => s.key !== id && s.key.startsWith(bare ? 'app.chat_keys.' : 'app.keys.')).find((s) => {
      const has = json(s.value)
      const have = typeof has === 'string' ? parseChord(has) : undefined
      return have && sameChord(have, want)
    })?.schema?.label
  }
  const onKeyDown = (e: React.KeyboardEvent) => {
    if (!recording) return
    e.preventDefault()
    e.stopPropagation()
    const held = e.ctrlKey || e.altKey || e.metaKey || e.shiftKey
    if (e.key === 'Escape' && !bare) return setRecording(false)
    if (e.key === 'Backspace' && !held) {
      setRecording(false)
      if (value) clear()
      return
    }
    const chord = chordFromEvent(e.nativeEvent)
    if (!chord) return
    if (bare && !chord.includes('+') && !BARE.includes(chord) && !/^F\d+$/.test(chord)) return say(t('{keys} alone would fire while typing. Add Ctrl or Alt.', { keys: displayChord(chord) }))
    const taken = other(chord)
    if (taken) return say(t('{keys} is already “{command}”.', { keys: displayChord(chord), command: tr(taken) }))
    say(takenByBrowser(chord) ? t('Most browsers keep {keys} for themselves, so it may not reach this page.', { keys: displayChord(chord) }) : '')
    setRecording(false)
    save(chord)
  }
  return (
    <Btn data-shortcut-recorder="" aria-label={t('{name}: {keys}. Change shortcut', { name, keys: value ? displayChord(value) : t('none') })} disabled={disabled} className={recording ? 'bg-secondary' : undefined} onClick={() => (say(''), setRecording(!recording))} onKeyDown={onKeyDown} onBlur={() => setRecording(false)}>
      {recording ? t('Press keys…') : value ? displayChord(value) : t('None')}
    </Btn>
  )
}

/** The themes by their colours; the design's own is the default, so picking it resets the setting. */
function Themes({ host, setting: s }: { host: HostRuntime; setting: Setting }) {
  const app = useApp()
  const readOnly = useReadOnly(host)
  const at = s.isSet ? String(json(s.value) ?? '') : RAIL.name
  const pick = (name: string) => void tell(app, () => (name === RAIL.name ? resetSetting(host.client, s.key) : setSetting(host.client, s.key, name)))
  return (
    <Section name={t('Theme')}>
      <div role="radiogroup" aria-label={t("Theme")} data-setting={s.key} className="flex flex-wrap gap-2.5 max-md:grid max-md:grid-cols-2">
        {[RAIL, ...themes].map((t) => (
          <button key={t.name} type="button" role="radio" aria-checked={t.name === at} disabled={readOnly} onClick={() => pick(t.name)} style={{ background: t.tokens.background, color: t.tokens.foreground }} className={cn('flex min-w-[152px] cursor-pointer flex-col items-start gap-2 rounded-xl border-2 p-2.5 text-[13.5px] max-md:min-w-0', t.name === at ? 'border-foreground' : 'border-border hover:border-input')}>
            <span aria-hidden className="flex gap-[3px]">{[t === RAIL ? t.tokens['hue-1'] : t.tokens.primary, t.tokens['hue-4'], t.tokens['state-needs']].map((c, i) => <span key={i} className="size-3 rounded-full" style={{ background: c }} />)}</span>
            {t.name}
          </button>
        ))}
      </div>
    </Section>
  )
}

/** The page's language. It is this browser's own, never a host's: one host serves devices that differ. */
const REPORT = 'https://github.com/Luisotee/agent-mesh/issues/new?template=translation.md&title=' // lang:ok: a link

function Language() {
  const at = chosenLanguage()
  const name = (tag: string | null) => LANGUAGES.find(([own]) => own === tag)?.[1] ?? t('System language')
  const entries = [null, ...LANGUAGES.map(([tag]) => tag)].map((tag) => ({ label: name(tag), checked: tag === at, onSelect: () => chooseLanguage(tag) }))
  return (
    <Section name={t('Language')}>
      <Group>
        <Line name={t('In this browser')}>
          <Pick label={t('Language')} value={name(at)} entries={entries} />
        </Line>
      </Group>
      {currentLanguage() !== 'en' && (
        <p className="px-1 text-sm text-muted-foreground">
          {t('Translated by models and checked by a second one.')}{' '}
          <a href={`${REPORT}${encodeURIComponent(`Translation (${currentLanguage()}): `)}`} target="_blank" rel="noreferrer" className="underline hover:text-foreground">{t('Found a wrong text? Tell us.')}</a>
        </p>
      )}
    </Section>
  )
}

/** Where the lists kept for each project are set. */
function PerProject({ host }: { host: HostRuntime }) {
  const projects = useLists().find((h) => h.host === host)?.lists.projects.filter((p) => p.repo && !p.group && !p.general) ?? []
  return (
    <Row
      icon={FolderCog}
      name={t('Merges, plan approval and free models')}
      lines={[projects.length > 0 ? t('Set for each project') : t('Set for each project, once there is one')]}
      actions={<MenuButton label={t("Project settings")} disabled={projects.length === 0} entries={projects.map((p) => ({ label: p.name, onSelect: () => go({ at: 'page', page: 'project', sub: p.key }) }))} className="inline-flex h-[34px] cursor-pointer items-center gap-[7px] rounded-[10px] bg-soft px-[13px] text-[14.5px] font-medium hover:bg-hover disabled:opacity-45 coarse:h-11"><SlidersHorizontal aria-hidden className="size-4" />{t('Project settings')}</MenuButton>}
    />
  )
}
