import { toJson } from '@bufbuild/protobuf'
import { ValueSchema } from '@bufbuild/protobuf/wkt'
import { Check, Copy, RotateCcw } from 'lucide-react'
import { useEffect, useMemo, useRef, useState } from 'react'
import { resetSetting, setSetting } from '@/actions'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Fold } from '@/components/ui/collapsible'
import { Input, Select, Textarea } from '@/components/ui/input'
import { useApp, useAppState, useHostState } from '@/context'
import type { Setting } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { KnowledgePanel } from './knowledge-panel'
import { AppUpdate } from './app-update'
import { BrowserNotify } from './browser-notify'
import { AccountsPanel } from './accounts-panel'
import { PluginsPanel } from './plugins-panel'
import { LocalEnginesPanel } from './local-engines-panel'
import { hostLocalEngines } from '@/local-engines'
import { ShortcutField } from './shortcut-field'
import { cleanPath, knownRepos, repoName, sameRepo } from '@/derive'
import { cliChoices, cliUnavailable } from '@/cli'
import { PER_PROJECT, controlFor, fromText, labelOf, sectionsOf, toText, type Control, type Section } from '@/settings-form'
import { cn } from '@/lib/utils'
import { themeByName, themeNames, themes } from '@/theme'

const json = (v: Setting['value']): unknown => (v ? toJson(ValueSchema, v) : undefined)
/** The nav entry for the plugins: not a setting group, a screen of its own. */
const PLUGINS = 'Plugins'
/** The nav entry for the knowledge store and its secrets: also a screen of its own. */
const KNOWLEDGE = 'Knowledge'
/** The nav entry for the CLIs' accounts: also a screen of its own. */
const ACCOUNTS = 'Accounts'
/** The nav entry for the local model engines: also a screen of its own, on a host that reports them. */
const LOCAL = 'Local engines'
const show = (v: unknown): string => (typeof v === 'string' ? v : JSON.stringify(v))

/**
 * The host's settings, generated from the schema the host sends: the groups in a nav on the left, a row per setting
 * with its label, description and a control by type, the host's own check on every value, a reset to the default.
 * The same settings an agent reads and sets with `mesh settings`, by key.
 */
export function SettingsPanel({ host }: { host: HostRuntime }) {
  const settings = useHostState(host, (s) => s.settings)
  const app = useApp()
  // The filter lives in the app's state, so the palette can filter this screen while it is already open
  // ("Keyboard shortcuts…"); closing it clears it.
  const query = useAppState((s) => s.settingsQuery)
  const setQuery = (q: string) => app.store.setState({ settingsQuery: q })
  // An agent brought the user to one setting (`mesh open-view --view settings --key …`): scroll its row into
  // view (and mark it, in the rows below) once it is on the screen the filter shows.
  const focusKey = useAppState((s) => s.settingsKey)
  useEffect(() => {
    if (!focusKey) return
    const el = document.querySelector(`[data-setting="${focusKey}"]`)
    el?.scrollIntoView({ block: 'center' })
  }, [focusKey, settings])
  const [changed, setChanged] = useState(false)
  const [picked, setPicked] = useState('')
  const daemon = useHostState(host, (s) => s.daemon)
  const unavailable = useMemo(() => Object.fromEntries(cliChoices(settings, daemon).flatMap((c) => { const why = cliUnavailable(c); return why ? [[c.kind, why] as const] : [] })), [settings, daemon])
  const sections = useMemo(() => sectionsOf(Object.values(settings), query, changed, unavailable), [settings, query, changed, unavailable])
  const total = Object.keys(settings).length
  const agents = useHostState(host, (s) => s.agents)
  // A search (or "only the ones I set") lists every group that has a match; otherwise one group at a time.
  const listing = query.trim() !== '' || changed
  const current = sections.find((x) => x.group === picked) ?? sections[0]
  const onPlugins = picked === PLUGINS && !listing
  const onKnowledge = picked === KNOWLEDGE && !listing
  const onAccounts = picked === ACCOUNTS && !listing
  const onLocal = picked === LOCAL && !listing
  const onScreen = onPlugins || onKnowledge || onAccounts || onLocal
  const screens = hostLocalEngines(daemon) ? [ACCOUNTS, LOCAL, PLUGINS, KNOWLEDGE] : [ACCOUNTS, PLUGINS, KNOWLEDGE]
  const shown = listing ? sections : current ? [current] : []
  const go = (group: string) => {
    setPicked(group)
    if (listing) document.getElementById(groupId(group))?.scrollIntoView({ block: 'start' })
  }
  return (
    <section aria-label="Settings" className="flex min-h-0 flex-1 flex-col gap-4 p-4 md:p-6">
      <header className="flex flex-col gap-1">
        <h1 className="text-base font-semibold">Settings of {host.info.name}</h1>
        <p className="text-xs text-muted-foreground">Kept on the host, so every device and every agent sees the same. A value you haven't set is the host's default.</p>
      </header>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <Input aria-label="Filter settings" className="max-w-xs" placeholder="Search by name, description or key" value={query} onChange={(e) => setQuery(e.target.value)} />
        <label className="flex items-center gap-2 text-xs coarse:py-2">
          <input type="checkbox" checked={changed} onChange={(e) => setChanged(e.target.checked)} /> Only the ones I set
        </label>
      </div>
      {total === 0 && <p className="text-xs text-muted-foreground">The host hasn't sent its settings yet.</p>}
      {total > 0 && sections.length === 0 && <p className="text-xs text-muted-foreground">No setting matches.</p>}
      {/* A phone has no room beside the groups: they are a row to swipe above the settings. */}
      {sections.length > 0 && (
        <div className="flex min-h-0 flex-1 flex-col gap-4 md:flex-row">
          <nav aria-label="Setting groups" className="flex shrink-0 gap-1 overflow-x-auto md:w-52 md:flex-col md:gap-0.5 md:overflow-x-hidden md:overflow-y-auto">
            {sections.map((x) => (
              <button
                key={x.group}
                type="button"
                aria-current={!listing && !onScreen && x.group === current?.group ? 'true' : undefined}
                className={cn(
                  'flex shrink-0 items-center justify-between gap-2 rounded-md px-2.5 py-1.5 text-left text-[13px] whitespace-nowrap outline-none coarse:py-3 hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring',
                  !listing && !onScreen && x.group === current?.group && 'bg-accent font-medium',
                )}
                onClick={() => go(x.group)}
              >
                <span>{x.group}</span>
                <span className="text-xs tabular-nums text-muted-foreground">{x.count}</span>
              </button>
            ))}
            {screens.map((name) => (
              <button
                key={name}
                type="button"
                aria-current={picked === name && !listing ? 'true' : undefined}
                className={cn('shrink-0 rounded-md px-2.5 py-1.5 text-left text-[13px] whitespace-nowrap outline-none coarse:py-3 hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring', picked === name && !listing && 'bg-accent font-medium')}
                onClick={() => {
                  setQuery('')
                  setChanged(false)
                  setPicked(name)
                }}
              >
                {name}
              </button>
            ))}
          </nav>
          <div className="@container flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto pr-1 pb-6">
            {onAccounts && <AccountsPanel key={host.info.id} host={host} />}
            {onLocal && <LocalEnginesPanel key={host.info.id} host={host} />}
            {onPlugins && <PluginsPanel key={host.info.id} host={host} />}
            {onKnowledge && <KnowledgePanel key={host.info.id} host={host} />}
            {!onScreen && shown.map((x) => (
              <GroupSection key={x.group} host={host} section={x} repos={knownRepos(agents)} settings={settings} />
            ))}
            {!onScreen && <AppUpdate />}
          </div>
        </div>
      )}
      {/* The app's own version stays visible when the host's settings can't show (not loaded yet, or the filter matches none). */}
      {sections.length === 0 && !onScreen && <AppUpdate />}
    </section>
  )
}

const groupId = (group: string) => `settings-group-${group.toLowerCase().replace(/[^a-z0-9]+/g, '-')}`

function GroupSection({ host, section, repos, settings }: { host: HostRuntime; section: Section<Setting>; repos: string[]; settings: Record<string, Setting> }) {
  const web = useApp().api.platform === 'web'
  const rows = (list: Setting[]) => list.filter((s) => !PER_PROJECT.has(s.key))
  const perProject = [...section.shown, ...section.advanced].some((s) => PER_PROJECT.has(s.key))
  const table = section.group === 'Shortcuts'
  const list = (items: Setting[]) => (
    <ul className="divide-y">
      {rows(items).map((s) => (
        <li key={s.key}>{table ? <ShortcutRow host={host} setting={s} /> : <SettingRow host={host} setting={s} />}</li>
      ))}
    </ul>
  )
  return (
    <section id={groupId(section.group)} aria-label={section.group} className="rounded-lg border bg-card">
      <h2 className="border-b px-4 py-2.5 text-[13px] font-semibold">
        {section.group} <span className="font-normal text-muted-foreground">({section.count})</span>
      </h2>
      {perProject && <ProjectLinks host={host} repos={repos} settings={settings} />}
      {section.group === 'Notifications' && web && <BrowserNotify host={host} />}
      {list(section.shown)}
      {section.clis.map((c) => (
        <Fold key={c.cli} title={c.name} summary={c.rows.length} className="border-b-0 border-t px-4 py-2.5">
          {list(c.rows)}
        </Fold>
      ))}
      {section.advanced.length > 0 && (
        <Fold title="Advanced" summary={section.advanced.length} className="border-b-0 px-4 py-2.5">
          {list(section.advanced)}
        </Fold>
      )}
    </section>
  )
}

/** The per-repo lists (who merges, who approves plans, who is kept from free models) are set in each project's own settings. */
function ProjectLinks({ host, repos, settings }: { host: HostRuntime; repos: string[]; settings: Record<string, Setting> }) {
  const app = useApp()
  // Each repo once, then the folders the lists name that no agent works in (a `~` or trailing-slash spelling is the repo it names).
  const all = [...repos]
  for (const key of PER_PROJECT) {
    const v = json(settings[key]?.value)
    for (const l of Array.isArray(v) ? v : []) if (typeof l === 'string' && !all.some((r) => sameRepo(l, r))) all.push(cleanPath(l))
  }
  return (
    <div data-setting="per-project" className="flex flex-col gap-2 border-b px-4 py-3">
      <span className="text-[13px] font-medium">Per project</span>
      <p className="text-xs text-muted-foreground">
        How much a project's leads do without asking (who merges, who approves plans) and whether its code may go to OpenCode's free models are set in each project's own settings.
      </p>
      {all.length === 0 && <p className="text-xs text-muted-foreground">No project yet: the ones agents work in show up here.</p>}
      <div className="flex flex-wrap gap-2">
        {all.map((repo) => (
          <Button key={repo} size="sm" variant="outline" title={repo} aria-label={`Project settings: ${repoName(repo)}`} onClick={() => app.openProjectSettings({ hostId: host.info.id, repo })}>
            {repoName(repo)}
          </Button>
        ))}
      </div>
    </div>
  )
}

/**
 * `app.theme` is a plain string on the host (a host can name a theme this build lacks, and themes may come from
 * files later), so the desktop offers the themes it has, plus whatever the host has set.
 */
function controlOf(key: string, type: string, choices: string[], current: unknown): Control {
  if (key !== 'app.theme') return controlFor(type, choices)
  const names = themeNames()
  return { kind: 'select', choices: typeof current === 'string' && !names.includes(current) ? [current, ...names] : names }
}

/** One setting's editing state: the draft text, the host's refusal, one change at a time, a refused one put back. */
function useEdit(host: HostRuntime, s: Setting) {
  const type = s.schema?.type ?? 'json'
  const current = json(s.value)
  const control = controlOf(s.key, type, s.schema?.choices ?? [], current)
  const [draft, setDraft] = useState(() => toText(control, current))
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  // A change from elsewhere (an agent, another device, a reset) replaces what is being edited.
  const sig = JSON.stringify(current)
  useEffect(() => {
    setDraft(toText(control, JSON.parse(sig ?? 'null') as unknown))
    setError('')
    // eslint-disable-next-line react-hooks/exhaustive-deps -- `control` is derived from the schema, which doesn't change with the value
  }, [sig])

  const say = (e: unknown) => setError(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
  async function change(act: () => Promise<unknown>) {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await act()
    } catch (e) {
      say(e)
      setDraft(toText(control, current))
    } finally {
      setBusy(false)
    }
  }
  const save = (value: unknown) => change(() => setSetting(host.client, s.key, value as never))
  async function commit(text: string) {
    const p = fromText(type, control, text)
    if (!p.ok) return setError(p.error)
    if (JSON.stringify(p.value) === sig) return setError('')
    await save(p.value)
  }
  const reset = () => change(() => resetSetting(host.client, s.key))
  return { control, current, draft, setDraft, error, busy, save, commit, reset }
}

/** The key as the CLI and an agent spell it, in small mono type; Copy puts it on the clipboard. Shown on hover or focus (always on touch). */
function KeyLine({ id }: { id: string }) {
  const app = useApp()
  const [copied, setCopied] = useState(false)
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  return (
    <span className="flex items-center gap-1 opacity-0 transition-opacity coarse:opacity-100 group-focus-within/row:opacity-100 group-hover/row:opacity-100 motion-reduce:transition-none">
      <code className="font-mono text-xs text-muted-foreground">{id}</code>
      <Button
        size="icon"
        variant="ghost"
        className="size-6"
        aria-label={`Copy ${id}`}
        onClick={() => {
          // Shown as copied only once the write took (it fails without a clipboard or without the window's focus).
          void navigator.clipboard?.writeText(id).then(() => {
            setCopied(true)
            clearTimeout(timer.current)
            timer.current = setTimeout(() => setCopied(false), 1500)
          }, () => app.notify(`Couldn't copy ${id}`, 'error'))
        }}
      >
        {copied ? <Check /> : <Copy />}
      </Button>
    </span>
  )
}

/** A description's opening is whole sentences up to about this many characters. */
const DESCRIPTION_CHARS = 300

/** A description in sentence case, and its opening: whole sentences up to `DESCRIPTION_CHARS` (a single longer sentence is cut at a word, with an ellipsis). */
function describe(text: string): { full: string; head: string } {
  const full = text.charAt(0).toUpperCase() + text.slice(1)
  if (full.length <= DESCRIPTION_CHARS) return { full, head: full }
  let head = ''
  for (const sentence of full.split(/(?<=[.!?])\s+/)) {
    const next = head ? `${head} ${sentence}` : sentence
    if (next.length > DESCRIPTION_CHARS) break
    head = next
  }
  if (head) return { full, head }
  const cut = full.slice(0, DESCRIPTION_CHARS)
  return { full, head: `${cut.slice(0, cut.lastIndexOf(' ') > 0 ? cut.lastIndexOf(' ') : DESCRIPTION_CHARS)}…` }
}

/** A description in whole sentences, wrapped; a long one shows its opening and the rest behind "More". */
function Description({ text }: { text: string }) {
  const [open, setOpen] = useState(false)
  const { full, head } = describe(text)
  const long = head !== full
  return (
    <p className="text-xs text-muted-foreground">
      <span>{open ? full : head}</span>
      {long && (
        <button type="button" className="ml-1 rounded text-xs text-foreground underline-offset-2 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? 'Less' : 'More'}
        </button>
      )}
    </p>
  )
}

function SettingRow({ host, setting: s }: { host: HostRuntime; setting: Setting }) {
  const { control, current, draft, setDraft, error, busy, save, commit, reset } = useEdit(host, s)
  const focused = useAppState((st) => st.settingsKey === s.key)
  return (
    <div className={cn('group/row grid items-start gap-x-6 gap-y-2 px-4 py-3 @2xl:grid-cols-[minmax(0,1fr)_minmax(0,20rem)]', focused && 'bg-accent ring-2 ring-ring ring-inset')} data-setting={s.key}>
      <div className="flex min-w-0 flex-col gap-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-[13px] font-medium">{labelOf(s)}</span>
          {s.schema?.restart && <Badge>needs a restart</Badge>}
          {s.isSet ? <Badge className="border-primary text-primary">Yours</Badge> : s.defaultSource?.startsWith('maintainers:') ? <Badge>Maintainers' · serial {s.defaultSource.slice('maintainers:'.length)}</Badge> : null}
        </div>
        <Description text={s.schema?.summary ?? ''} />
        {labelOf(s) !== s.key && <KeyLine id={s.key} />}
        {s.isSet && <p className="text-xs text-muted-foreground">Default: <code className="font-mono">{show(json(s.default))}</code></p>}
      </div>
      <div className="flex min-w-0 flex-col items-start gap-1.5 @2xl:items-end">
        <Field host={host} control={control} id={s.key} value={current} draft={draft} setDraft={setDraft} commit={commit} save={save} busy={busy} />
        {s.isSet && (
          <Button size="sm" variant="ghost" disabled={busy} onClick={() => void reset()} aria-label={`Reset ${s.key}`}>
            <RotateCcw /> {s.defaultSource?.startsWith('maintainers:') ? 'Follow maintainers' : 'Reset to default'}
          </Button>
        )}
        {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      </div>
    </div>
  )
}

/** A shortcut as a row of a two-column table: the action, and the keys to press for it. */
function ShortcutRow({ host, setting: s }: { host: HostRuntime; setting: Setting }) {
  const { control, current, draft, setDraft, error, busy, save, commit, reset } = useEdit(host, s)
  const focused = useAppState((st) => st.settingsKey === s.key)
  return (
    <div className={cn('group/row flex flex-col gap-1 px-4 py-2', focused && 'bg-accent ring-2 ring-ring ring-inset')} data-setting={s.key} title={s.schema?.summary}>
      <div className="grid items-center gap-x-6 gap-y-1.5 @2xl:grid-cols-[minmax(0,1fr)_minmax(0,20rem)]">
        <div className="flex min-w-0 flex-col">
          <span className="text-[13px]">{labelOf(s)}{s.isSet && <Badge className="ml-2 border-primary text-primary">changed</Badge>}</span>
          {labelOf(s) !== s.key && <KeyLine id={s.key} />}
        </div>
        <div className="flex flex-wrap items-center gap-2 @2xl:justify-end">
          <Field host={host} control={control} id={s.key} value={current} draft={draft} setDraft={setDraft} commit={commit} save={save} busy={busy} />
          {s.isSet && (
            <Button size="sm" variant="ghost" disabled={busy} onClick={() => void reset()} aria-label={`Reset ${s.key}`}>
              <RotateCcw /> Reset to default
            </Button>
          )}
        </div>
      </div>
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
    </div>
  )
}

/** The themes as cards showing their colours; the host may name one this build lacks, which is listed too, bare. */
function ThemeCards({ id, value, choices, busy, commit }: { id: string; value: string; choices: string[]; busy: boolean; commit: (t: string) => Promise<void> }) {
  return (
    <div role="radiogroup" aria-label={`Value of ${id}`} className="grid grid-cols-2 gap-2">
      {choices.map((name) => {
        const known = themes.some((t) => t.name === name)
        const t = themeByName(name)
        const on = value === name
        return (
          <button
            key={name}
            type="button"
            role="radio"
            aria-checked={on}
            disabled={busy}
            className={cn('flex flex-col gap-1.5 rounded-md border p-2 text-left text-xs outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50', on ? 'border-primary ring-1 ring-primary' : 'hover:bg-accent')}
            onClick={() => void commit(name)}
          >
            {known && (
              <span className="flex h-6 overflow-hidden rounded border" style={{ background: t.tokens.background }} aria-hidden>
                {['primary', 'foreground', 'state-working', 'destructive'].map((k) => <span key={k} className="flex-1" style={{ background: t.tokens[k] ?? t.tokens.primary }} />)}
              </span>
            )}
            <span className="font-medium">{name}</span>
          </button>
        )
      })}
    </div>
  )
}

function Field({ host, control, id, value, draft, setDraft, commit, save, busy }: { host: HostRuntime; control: Control; id: string; value: unknown; draft: string; setDraft: (t: string) => void; commit: (t: string) => Promise<void>; save: (v: unknown) => Promise<void>; busy: boolean }) {
  const label = `Value of ${id}`
  switch (control.kind) {
    case 'bool':
      return (
        <label className="flex items-center gap-2 text-[13px] coarse:py-2.5">
          <input type="checkbox" aria-label={label} checked={value === true} disabled={busy} onChange={(e) => void save(e.target.checked)} />
          {value === true ? 'On' : 'Off'}
        </label>
      )
    case 'shortcut':
      return <ShortcutField host={host} id={id} value={typeof value === 'string' ? value : ''} busy={busy} save={save} bare={control.bare} />
    case 'select':
      if (id === 'app.theme') return <ThemeCards id={id} value={draft} choices={control.choices} busy={busy} commit={commit} />
      return (
        <Select aria-label={label} className="max-w-xs" value={draft} disabled={busy} onChange={(e) => void commit(e.target.value)}>
          {control.choices.map((c) => <option key={c} value={c}>{c}</option>)}
        </Select>
      )
    case 'multi': {
      const on = new Set(Array.isArray(value) ? (value as string[]) : [])
      return (
        <div role="group" aria-label={label} className="flex flex-wrap gap-x-4 gap-y-1">
          {control.choices.map((c) => (
            <label key={c} className="flex items-center gap-1.5 text-[13px]">
              <input
                type="checkbox"
                checked={on.has(c)}
                disabled={busy}
                onChange={(e) => {
                  const next = new Set(on)
                  if (e.target.checked) next.add(c)
                  else next.delete(c)
                  void save(control.choices.filter((x) => next.has(x)))
                }}
              />
              {c}
            </label>
          ))}
        </div>
      )
    }
    case 'lines':
    case 'json':
      return (
        <Textarea
          aria-label={label}
          className={cn('min-h-0', control.kind === 'json' ? 'font-mono text-xs' : '')}
          rows={Math.min(8, Math.max(1, draft.split('\n').length))}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          onBlur={() => void commit(draft)}
        />
      )
    default:
      return (
        <Input
          aria-label={label}
          className="max-w-xs"
          type={control.kind === 'number' ? 'number' : 'text'}
          min={control.kind === 'number' ? control.min : undefined}
          max={control.kind === 'number' ? control.max : undefined}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          onBlur={() => void commit(draft)}
          onKeyDown={(e) => {
            if (e.key === 'Enter') void commit(draft)
          }}
        />
      )
  }
}
