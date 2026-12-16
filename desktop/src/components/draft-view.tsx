import { ChevronDown, Send, Server } from 'lucide-react'
import { useEffect, useMemo, useRef, useState } from 'react'
import { listHosts, setSetting } from '@/actions'
import { Button } from '@/components/ui/button'
import { ActionMenu, type MenuEntry } from '@/components/ui/menu'
import { MarkdownField } from '@/components/ui/markdown-field'
import { useApp, useAppState, useHostState } from '@/context'
import { cliChoices, cliName, cliUnavailable, firstUsableCli } from '@/cli'
import { hostLocalEngines, localChoice, localKindFor } from '@/local-engines'
import { repoName } from '@/derive'
import { draftProject, loadChoice, saveChoice, type Draft } from '@/drafts'
import { projectLaunch, withProjectLaunch } from '@/launch-flags'
import type { HostRuntime } from '@/model'
import { familiesOf, leadDefault, modelChoices, modelLine, refusal } from '@/models'
import { jsonOf } from '@/prefs'
import { cn } from '@/lib/utils'
import { modelVendor } from '@/vendor'
import { dictationDefault } from '@/language'
import { LanguageChip } from './language-chip'
import { LaunchOptions } from './launch-options'
import { modelMenuEntries, useModelsRead } from './model-menu'
import { accountName } from '@/accounts'
import { VendorIcon } from './vendor-icon'
import { VoiceButton } from './voice-button'

const WHAT: Record<Draft['role'], string> = { lead: 'New lead', agent: 'New agent', worker: 'New worker' }

/**
 * A chat that is not started yet: the empty conversation with its composer. Nothing exists on the host until the first message,
 * which starts the run and the agent (`model.ts` `sendDraft`) with the CLI, model, effort and launch options chosen under the
 * field. The last choice in a project is the next draft's start.
 */
export function DraftView({ host, draftId }: { host: HostRuntime; draftId: string }) {
  const app = useApp()
  const draft = useAppState((s) => s.drafts[draftId])
  const settings = useHostState(host, (s) => s.settings)
  const daemon = useHostState(host, (s) => s.daemon)
  const synced = useHostState(host, (s) => s.synced)
  const choices = useMemo(() => cliChoices(settings, daemon), [settings, daemon])
  const kinds = useMemo(() => choices.map((c) => c.kind), [choices])
  const unavailable = useMemo(() => Object.fromEntries(choices.flatMap((c) => { const why = cliUnavailable(c); return why ? [[c.kind, why] as const] : [] })), [choices])
  const firstUsable = firstUsableCli(choices)
  const project = draft ? draftProject(draft) : ''
  const saved = useMemo(() => loadChoice(project), [project])
  const first = saved.kind && kinds.includes(saved.kind) && !unavailable[saved.kind] ? saved.kind : (firstUsable ?? '')
  const [kind, setKind] = useState(draft?.kind || first)
  const [model, setModel] = useState(saved.kind === kind ? (saved.model ?? '') : '')
  const [effort, setEffort] = useState(saved.kind === kind ? (saved.effort ?? '') : '')
  // The account the new agent runs on: "" is the CLI's own login, and a CLI with one account never shows the choice.
  const [account, setAccount] = useState('')
  const accounts = useHostState(host, (s) => s.accounts)
  const [text, setText] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  // Undefined: the project's or the host's list applies; set, it is what the first message starts with.
  const [launch, setLaunch] = useState<string[]>()
  const [remember, setRemember] = useState(false)
  // Where in the repo the worktree starts: empty is its default branch.
  const [base, setBase] = useState('')
  // The hosts paired to this one, a worker's "runs on" choices (empty: this host alone), and the one picked.
  const [pool, setPool] = useState<Array<{ name: string; unreachable: boolean }>>([])
  const [on, setOn] = useState('')
  useEffect(() => {
    if (draft?.role !== 'worker' || !synced) return
    let live = true
    listHosts(host.client).then((r) => live && setPool(r.hosts.filter((h) => h.name).map((h) => ({ name: h.name, unreachable: h.unreachable }))), () => {})
    return () => {
      live = false
    }
  }, [host.client, draft?.role, synced])
  // The language this chat's dictation uses; empty follows the run's (a worker's) or the host's default, and is set on the agent when it starts.
  const [language, setLanguage] = useState('')
  const hostLanguage = useHostState(host, (s) => (draft?.role === 'worker' && s.runs[draft.runId]?.language) || dictationDefault(s.settings))
  const field = useRef<HTMLTextAreaElement>(null)
  useEffect(() => field.current?.focus(), [])
  if (!draft) return <div className="flex flex-1 items-center justify-center p-8 text-sm text-muted-foreground">That chat is gone.</div>
  const projectSetting = jsonOf(settings['launch.projects'])
  const inForce = launch ?? projectLaunch(projectSetting, draft.repo, kind) ?? asList(jsonOf(settings[`launch.args.${kind}`]))
  const where = draft.group ? `the super project ${draft.group}` : draft.repo ? repoName(draft.repo) : host.info.name
  const lockedKind = draft.role === 'agent' && !!draft.kind

  // One path for a send: the Enter key and the button both reach it (a "send now" key joins them here).
  async function send() {
    if (busy || !text.trim() || !draft || !kind || unavailable[kind]) return
    setBusy(true)
    setError('')
    try {
      if (remember && launch && draft.repo) await setSetting(host.client, 'launch.projects', withProjectLaunch(projectSetting, draft.repo, kind, launch))
      await app.sendDraft(draftId, { text, kind, model, effort, account: account || undefined, launch, base: base.trim() || undefined, language: language || undefined, host: draft.role === 'worker' ? on || undefined : undefined })
      saveChoice(project, { kind, model, effort })
    } catch (e) {
      setError(refusal(e))
      setBusy(false)
    }
  }

  return (
    <article aria-label={WHAT[draft.role]} className="flex min-h-0 flex-1 flex-col gap-2 p-3">
      <div className="flex min-h-0 flex-1 flex-col items-center justify-center gap-1 text-center">
        <h2 className="text-base font-semibold">{WHAT[draft.role]}{draft.role === 'agent' && lockedKind ? ` · ${cliName(kind)}` : ''}</h2>
        <p className="max-w-md text-sm text-muted-foreground">
          {draft.role === 'lead' && `A lead plans the work on ${where} and hands it to workers. `}
          {draft.role === 'agent' && `Your own conversation with ${cliName(kind)} on ${where}, as in a terminal. `}
          {draft.role === 'worker' && `One more worker in this run, on ${where}. `}
          It starts when you send the first message.
        </p>
      </div>
      <form
        aria-label="Start the chat"
        className="flex shrink-0 flex-col gap-1.5"
        onSubmit={(e) => {
          e.preventDefault()
          void send()
        }}
      >
        <div className="flex flex-col rounded-xl border border-input bg-surface transition-[translate,box-shadow] duration-150 focus-within:-translate-y-px focus-within:bg-linear-to-b focus-within:from-identity/8 focus-within:to-surface focus-within:shadow-md focus-within:ring-2 focus-within:ring-identity motion-reduce:transition-none motion-reduce:focus-within:translate-y-0">
          <MarkdownField
            ref={field}
            aria-label="Prompt"
            data-composer=""
            className="shrink-0 rounded-b-none border-0 bg-transparent px-3 py-2.5 text-sm shadow-none focus-visible:ring-0"
            value={text}
            placeholder={draft.role === 'lead' ? 'What should the lead take on? Enter sends, Shift+Enter adds a line.' : 'Write the first message. Enter sends, Shift+Enter adds a line.'}
            onValueChange={setText}
            onSend={() => void send()}
          />
          <div role="toolbar" aria-label="Prompt tools" className="flex items-center gap-1 px-2 pb-2">
            <DraftPicker host={host} role={draft.role} accounts={accounts} kinds={lockedKind ? [kind] : kinds} unavailable={unavailable} kind={kind} model={model} effort={effort} account={account} onKind={(k) => { setKind(k); setModel(''); setEffort(''); setAccount(''); setLaunch(undefined); setRemember(false) }} onModel={setModel} onEffort={setEffort} onAccount={setAccount} />
            {draft.role === 'worker' && pool.length > 0 && <HostPicker hosts={pool} value={on} onChange={setOn} disabled={busy} />}
            <LaunchOptions
              kind={kind}
              value={inForce}
              disabled={busy}
              remember={draft.repo ? { on: remember, set: setRemember } : undefined}
              base={draft.repo && !draft.group ? { host, repo: draft.repo, value: base, set: setBase } : undefined}
              note="They apply to this agent when it starts."
              onApply={(args) => setLaunch(args)}
            />
            <LanguageChip own={language} inherited={hostLanguage} disabled={busy} onPick={setLanguage} />
            <span className="flex-1" />
            {/* Send shows once there is text; the mic beside it is always there. */}
            {text.trim() && (
              <Button type="submit" size="sm" disabled={busy || !synced || !kind || !!unavailable[kind]}>
                <Send /> {busy ? 'Starting…' : 'Send'}
              </Button>
            )}
            <VoiceButton host={host} runId={draft.role === 'worker' ? draft.runId : undefined} language={language || undefined} disabled={busy} onText={(t) => setText((cur) => (cur && !/\s$/.test(cur) ? `${cur} ${t}` : cur + t))} />
          </div>
        </div>
        {!firstUsable && <p role="status" className="text-xs text-muted-foreground">No agent CLI can start on this host yet: install one (Claude Code, agy, OpenCode, Copilot, Codex or Cursor) and log in to it, then send again.</p>}
        {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      </form>
    </article>
  )
}

const asList = (v: unknown): string[] => (Array.isArray(v) ? v.filter((a): a is string => typeof a === 'string') : [])

/**
 * The CLI, model and effort of a draft, as a chip with the vendor's mark that opens the cascading menu (the CLIs, each opening
 * its models; the effort). An empty model or effort is the host's default.
 */
function DraftPicker({ host, role, accounts, kinds, unavailable, kind, model, effort, account, onKind, onModel, onEffort, onAccount }: { host: HostRuntime; role: Draft['role']; accounts: import('@/gen/agentmesh/v1/types_pb').Account[]; kinds: string[]; unavailable?: Readonly<Record<string, string>>; kind: string; model: string; effort: string; account: string; onKind(k: string): void; onModel(m: string): void; onEffort(e: string): void; onAccount(a: string): void }) {
  const settings = useHostState(host, (s) => s.settings)
  const daemon = useHostState(host, (s) => s.daemon)
  const local = useMemo(() => localChoice(hostLocalEngines(daemon)), [daemon])
  const { listed, loading, load } = useModelsRead(host)
  // A lead with nothing named runs on its `leads.chain` pick for the CLI, which the host reports; a plain agent
  // runs on the CLI's own model, which no one can name, and a worker names a tier or a model.
  const defaultOf = (k: string) => (role === 'lead' ? leadDefault(listed, k) : { model: '', effort: '' })
  const own = defaultOf(kind)
  useEffect(() => load(), [load])
  const entries = modelMenuEntries({
    kinds,
    kind,
    model,
    effort,
    draft: true,
    unavailable,
    accounts,
    account,
    modelsOf: (k) => modelChoices(settings, k, familiesOf(listed, k)),
    defaultOf,
    loading,
    // A model of another CLI changes the CLI too (and resets what belonged to the old one).
    onModel: (k, m) => {
      if (k !== kind) onKind(k)
      onModel(m)
    },
    onEffort,
    onAccount,
    local: local && { ...local, kind: localKindFor(kind, kinds, unavailable) },
  })
  const accountNow = accountName(accounts, kind, account)
  return (
    <ActionMenu
      side="top"
      entries={entries}
      onOpenChange={(open) => {
        if (open) load()
      }}
      trigger={
        <button
          type="button"
          aria-label={`Model: ${[kind, model, effort, accountNow].filter(Boolean).join(' · ')}`}
          title="Choose the CLI, model, effort and account this agent starts with"
          onPointerEnter={load}
          className={cn('flex h-8 min-w-0 max-w-56 items-center gap-1 rounded-md px-1.5 text-xs coarse:h-10 text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring data-popup-open:text-foreground')}
        >
          <VendorIcon kind={kind} vendor={modelVendor(kind, model || own.model)} className="size-3.5 shrink-0" />
          <span data-testid="model-chip" className="min-w-0">
            {[modelLine({ kind, model: model || own.model, effort: effort || (!model ? own.effort : '') }), accountNow].filter(Boolean).join(' · ')}
          </span>
          <ChevronDown aria-hidden className="size-3 shrink-0" />
        </button>
      }
    />
  )
}

/** Where a worker runs: this host or one paired to it. A host that is unreachable stays listed, disabled. */
function HostPicker({ hosts, value, onChange, disabled }: { hosts: Array<{ name: string; unreachable: boolean }>; value: string; onChange(host: string): void; disabled?: boolean }) {
  const chosen = hosts.find((h) => h.name === value)
  const entries: MenuEntry[] = [
    { label: 'This host', checked: !value, onSelect: () => onChange('') },
    ...hosts.map((h) => ({ label: h.unreachable ? `${h.name} (unreachable)` : h.name, checked: h.name === value, disabled: h.unreachable, onSelect: () => onChange(h.name) })),
  ]
  return (
    <ActionMenu
      side="top"
      entries={entries}
      trigger={
        <button
          type="button"
          disabled={disabled}
          aria-label={`Runs on: ${chosen?.name ?? 'this host'}`}
          title="Choose the host this worker runs on"
          className={cn('flex h-8 min-w-0 max-w-48 items-center gap-1 rounded-md px-1.5 text-xs text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring data-popup-open:text-foreground disabled:opacity-50')}
        >
          <Server aria-hidden className="size-3.5 shrink-0" />
          <span className="min-w-0 truncate">{chosen ? chosen.name : 'This host'}</span>
          <ChevronDown aria-hidden className="size-3 shrink-0" />
        </button>
      }
    />
  )
}
