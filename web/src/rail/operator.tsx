import { equals } from '@bufbuild/protobuf'
import { ValueSchema } from '@bufbuild/protobuf/wkt'
import { toJson } from '@bufbuild/protobuf'
import { ArrowUp, Check, CircleUser, FolderPlus, SlidersHorizontal, Undo2, Waypoints, type LucideIcon } from 'lucide-react'
import { useRef, useState, type ReactNode } from 'react'
import { promptAgent, resetSetting, setSetting, startSetup } from '@/actions'
import { cliName, hostCliStates } from '@/cli'
import { VendorIcon } from '@/components/vendor-icon'
import { useApp, useHostState } from '@/context'
import type { SettingChanged } from '@/gen/agentmesh/v1/types_pb'
import { t, tr } from '@/lang'
import { refusal } from '@/models'
import { choiceKey, loadChoice } from '@/drafts'
import { jsonOf } from '@/prefs'
import type { HostRuntime } from '@/model'
import { openSetup, type SetupStepName } from '@/setup'
import { said } from './changed'
import { tell } from './groups'
import { listsOf } from './lists'
import { MessageBox, useBox } from './new/box'
import { AUTOMATIC, keep, NO_MORE, startLead, upload, withFiles } from './new/start'
import { Action } from './parts/bits'
import { MODES } from './parts/chips'
import { Disc } from './parts/disc'
import { go, href, newRoute } from './router'
import { SetupCard, useSetupCard } from './setup'
import type { HostLists } from './use'
import { shortTime } from './words'

/** Starts the Operator, or finds it running, with what the user wrote: its first message where the host takes one, else a prompt once it is there. */
async function startWith(app: ReturnType<typeof useApp>, host: HostRuntime, text: string, files: Parameters<typeof upload>[2] = []) { // lang:ok: types
  const takes = files.length === 0 && !!host.store.getState().daemon?.capabilities.includes('setup_message')
  const { agent, run, note } = await startSetup(host.client, '', '', false, takes ? text : '')
  if (note) app.notify(tr(note))
  if (!agent) throw new Error(t('the host started no Operator'))
  keep(host, agent, run)
  if (!takes) await promptAgent(host.client, agent.id, withFiles(await upload(host, agent.id, files), text))
  return agent
}

/** The computers a question is on its way to: a second press must not start a second lead. */
const asked = new Set<string>() // lang:ok: types

/** Asks for something on this computer, and opens the chat: a new lead in General, or an older host's Operator, started when none runs. */
export function useAskOperator(host: HostRuntime) {
  const app = useApp()
  return (request: string, kind?: string, step?: SetupStepName) => {
    // Installing and signing in need no agent where the host can run them itself.
    if (kind && step && host.store.getState().daemon?.capabilities.includes('setup_terminal')) return openSetup(app.api, host, kind, step)
    if (asked.has(host.info.id)) return
    asked.add(host.info.id)
    void (async () => {
      const general = listsOf(host.info.id, host.store.getState(), app.store.getState().pins[host.info.id]).general
      if (general) {
        const pick = { ...AUTOMATIC, ...loadChoice(choiceKey(general)) }
        const lead = await startLead(app, host, { project: general }, { text: request, files: [], kind: pick.kind, pick, more: NO_MORE, mode: '', pace: '' })
        // With no room yet the host starts it later: the page of new leads says so.
        return go(lead ? { at: 'agent', host: host.info.id, agent: lead.id } : newRoute(general))
      }
      const agent = await startWith(app, host, request)
      go({ at: 'agent', host: host.info.id, agent: agent.id }, true)
    })().catch((e: unknown) => app.notify(refusal(e), 'error')).finally(() => asked.delete(host.info.id))
  }
}

/** The Operator before it runs: what it is for, and the box that starts it. */
export function OperatorStart({ at }: { at: HostLists }) {
  const app = useApp()
  const { host } = at
  const box = useBox('operator')
  const field = useRef<HTMLTextAreaElement>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  // With nothing to run an agent on, the card is the whole page: the box would only be refused.
  const setup = useSetupCard(host)
  const written = !!box.text.trim() || box.files.length > 0
  async function send() {
    if (!written || busy || !at.up) return
    setBusy(true)
    setError('')
    const [text, files] = [box.text.trim(), box.files]
    try {
      const agent = await startWith(app, host, text, files)
      box.setText('')
      box.setFiles([])
      go({ at: 'agent', host: host.info.id, agent: agent.id }, true)
    } catch (e) {
      // The text stays in the box: nothing typed is lost.
      setError(refusal(e))
    } finally {
      setBusy(false)
    }
  }
  if (setup?.blocked)
    return (
      <div className="flex min-h-0 flex-1 flex-col overflow-y-auto overscroll-contain px-4 md:px-7">
        <SetupCard host={host} setup={setup} className="m-auto my-6 max-w-[560px] shrink-0" />
      </div>
    )
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex min-h-0 flex-1 flex-col overflow-y-auto overscroll-contain px-4 md:px-7">
        <div className="m-auto flex w-full max-w-[720px] flex-col items-center gap-6 py-6 text-center">
          <Disc icon={Waypoints} size={90} status={{ working: busy }} className="[&>span:first-child]:bg-foreground [&>span:first-child]:text-background" />
          <h1 className="text-[30px] leading-tight font-bold tracking-tight">{busy ? t('Starting') : t('Operator')}</h1>
          <FirstChips onWrite={(text) => (box.setText(text), field.current?.focus())} />
          {setup && <SetupCard host={host} setup={setup} className="max-w-[560px]" />}
          <FirstSteps at={at} />
        </div>
      </div>
      <div className="mx-auto flex w-full max-w-[836px] shrink-0 flex-col gap-2 px-3 pb-3 md:px-7 md:pb-4">
        {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        <MessageBox box={box} host={host} kind="" field={field} label={t('Message the operator')} placeholder={t('Message the operator')} onSend={() => void send()} send={<Action fill="accent" aria-label={t('Send')} disabled={!written || busy || !at.up} onClick={() => void send()} className="ml-1 size-[38px] rounded-[11px] px-0 max-md:rounded-full"><ArrowUp aria-hidden /></Action>} />
      </div>
    </div>
  )
}

/** What someone new may want first. */
export function FirstChips({ onWrite }: { onWrite: (text: string) => void }) {
  const chips: [string, LucideIcon, () => void][] = [
    [t('Import a project'), FolderPlus, () => go({ at: 'new' })],
    [t('Change a setting'), SlidersHorizontal, () => onWrite(t('Change this setting: '))],
    [t('Add an account'), CircleUser, () => go({ at: 'page', page: 'accounts' })],
  ]
  return (
    <div className="flex flex-wrap justify-center gap-2.5">
      {chips.map(([label, Icon, act]) => <button key={label} type="button" onClick={act} className="flex h-10 cursor-pointer items-center gap-2.5 rounded-full bg-soft px-4 text-[14.5px] font-medium hover:bg-hover coarse:h-11"><Icon aria-hidden className="size-4 text-muted-foreground" />{label}</button>)}
    </div>
  )
}

/** What a computer with no lead yet still lacks: a CLI that is signed in, how to spend its plans, and whether models may train on the code. */
export function FirstSteps({ at }: { at: HostLists }) {
  const app = useApp()
  const { host } = at
  const daemon = useHostState(host, (s) => s.daemon)
  const mode = useHostState(host, (s) => s.settings['mode'])
  const training = useHostState(host, (s) => jsonOf(s.settings['models.training']))
  // Asked right after a yes, once: what a lead on such a model may do for the user.
  const [asksRights, setAsksRights] = useState(false)
  if (at.loading || !at.up || at.lists.projects.some((p) => p.leads.length + p.earlier.length > 0)) return null
  // Where the host can set itself up, the card above says what its CLIs lack.
  const clis = daemon?.capabilities.includes('setup_terminal') ? undefined : hostCliStates(daemon)?.filter((c) => c.installed)
  const set = (key: string, value: string) => void tell(app, setSetting(host.client, key, value))
  const asksMode = !!mode && !mode.isSet
  if (!clis && !asksMode && training !== 'unanswered' && !asksRights) return null
  const ask = (question: string, answers: ReactNode) => <div className="flex flex-col items-center gap-2.5"><p className="max-w-[60ch] text-center text-[15px]">{question}</p><div className="flex flex-wrap justify-center gap-2">{answers}</div></div>
  return (
    <div className="mt-2 flex w-full flex-col items-center gap-6 rounded-2xl bg-card px-5 py-6">
      {clis && (clis.length === 0
        ? <p className="text-[15px]">{t('No coding CLI is installed on {name} yet. Install Claude Code, Antigravity, OpenCode, Codex or another one, and it shows up here.', { name: host.info.name })}</p>
        : ask(clis.every((c) => c.login === 'in') ? t('Signed in and ready') : t('Found on this computer'), clis.map((c) => {
          const body = <><VendorIcon decorative kind={c.kind} className="size-4" />{cliName(c.kind)}{c.login === 'in' ? <Check aria-label={t('signed in')} className="size-4 text-state-done" /> : c.login === 'out' && <span className="text-state-needs">{t('Sign in')}</span>}</>
          const look = 'flex h-9 items-center gap-2 rounded-[11px] bg-soft px-3 text-sm font-semibold coarse:h-11'
          return c.login === 'out' ? <a key={c.kind} href={href({ at: 'page', page: 'accounts' })} className={`${look} hover:bg-hover`}>{body}</a> : <span key={c.kind} className={look}>{body}</span>
        })))}
      {asksMode && ask(t('How should agents spend your plans?'), MODES.map(([id, name, Icon]) => <Action key={id} fill={jsonOf(mode) === id ? 'accent' : 'soft'} onClick={() => set('mode', id)}><Icon aria-hidden />{tr(name)}</Action>))}
      {training === 'unanswered' && ask(t('Some models, free ones above all, may train on what they read. May they see your code?'), <><Action onClick={() => { set('models.training', 'accept'); setAsksRights(true) }}>{t('Yes')}</Action><Action onClick={() => set('models.training', 'avoid')}>{t('No')}</Action></>)}
      {asksRights && training !== 'unanswered' && ask(t('May a lead on such a model also act for you, as one on a paid model does? It can then repeat work, start projects, read your notes on servers and use stored secrets, whose values it never sees. The model\'s provider may keep all it reads and train on it, your notes on servers included.'), <><Action fill="accent" onClick={() => setAsksRights(false)}>{t('No')}</Action><Action onClick={() => { set('models.training', 'accept_all'); setAsksRights(false) }}>{t('Yes')}</Action></>)}
    </div>
  )
}

const MAX = 40
interface Entry { key: string; at: number; line: string; full?: string; set?: SettingChanged }

/** Beside an older host's Operator: what it and the user changed on this computer. */
export const OperatorPane = ({ at }: { at: HostLists }) => (
  <section aria-label={t('Operator')} className="flex min-h-0 flex-1 flex-col overflow-y-auto overscroll-contain px-3 pt-4 pb-4 pl-3.5">
    <h1 className="px-3 text-[26px] leading-tight font-bold tracking-tight">{t('Operator')}</h1>
    <h2 className="px-3 pt-4 pb-2 text-[13.5px] font-bold text-muted-foreground">{t('Changes')}</h2>
    <Changes host={at.host} empty={t('What you or the Operator change shows here')} />
  </section>
)

/** The settings the user and the leads changed on a computer, the newest first. */
export function Changes({ host, empty }: { host: HostRuntime; empty: string }) {
  const app = useApp()
  const s = useHostState(host, (x) => x)
  const list: Entry[] = [
    ...s.changes.flatMap((c) => {
      const told = said(s, c.set)
      return told ? [{ key: `s${c.seq}`, at: c.at - s.clockSkewMs, line: told.line, full: told.full, set: c.set }] : []
    }),
    ...s.accounts.filter((a) => a.id !== 'default' && a.createdAt).map((a) => ({ key: `a${a.id}`, at: Number(a.createdAt!.seconds) * 1000 - s.clockSkewMs, line: t('Added the account {name}', { name: a.name }) })),
  ].sort((a, b) => b.at - a.at).slice(0, MAX)
  // Only the latest can be undone, and only while the setting still is what it made it.
  const [first] = list
  const now = first?.set && s.settings[first.set.key]
  const undo = first?.set?.previous && first.set.value && now?.value && equals(ValueSchema, now.value, first.set.value) ? first.set : undefined
  const back = (set: SettingChanged) => {
    // Back to the default is a reset, so that the setting follows a later default again.
    const reset = now?.default && equals(ValueSchema, now.default, set.previous!)
    void tell(app, reset ? resetSetting(host.client, set.key) : setSetting(host.client, set.key, toJson(ValueSchema, set.previous!)))
  }
  return (
    <>
      {list.length === 0 && <p className="px-3 text-[13.5px] text-muted-foreground">{empty}</p>}
      <ol className="flex flex-col gap-3 px-3">
        {list.map((e) => (
          <li key={e.key} className="flex items-start gap-2">
            <span title={e.full} className="min-w-0 flex-1"><span className="block text-sm font-bold break-words">{e.line}</span><span className="text-[12.5px] text-muted-foreground">{Date.now() - e.at < 120_000 ? t('Now') : shortTime(e.at)}</span></span>
            {e === first && undo && <Action onClick={() => back(undo)} className="h-[30px] px-2.5 text-[13.5px] font-medium"><Undo2 aria-hidden className="size-3.5!" /> {t('Undo')}</Action>}
          </li>
        ))}
      </ol>
    </>
  )
}
