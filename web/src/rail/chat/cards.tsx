import { Code, ConnectError } from '@connectrpc/connect'
import { useId, useState, type ReactNode } from 'react'
import { answer, answerApproved, approveAgent, decidePermission, listModelChoices } from '@/actions'
import { Checkbox } from '@/components/ui/choice'
import { Input, Select } from '@/components/ui/input'
import { MarkdownField } from '@/components/ui/markdown-field'
import { Markdown } from '@/components/markdown'
import { choiceLabel, keptEffort, modelMenuEntries, useModelChoices } from '@/components/model-menu'
import { ActionMenu } from '@/components/ui/menu'
import { VendorIcon } from '@/components/vendor-icon'
import { cliName } from '@/cli'
import { askedWhy } from '@/derive'
import type { PromptQuestion } from '@/gen/agentmesh/v1/chat_pb'
import { PermissionKind, type ElicitationField, type PendingPermission } from '@/gen/agentmesh/v1/mesh_pb'
import { MessageType, type Agent, type Message } from '@/gen/agentmesh/v1/types_pb'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { effortLabel, refusal } from '@/models'
import { handedOver } from '@/store'
import { modelVendor } from '@/vendor'
import { answersOf, defaultValues, hasPreviews, isComplete, isFilled, pickOption, previewOf, valuesOf, writeOther, type FormValues, type Picks } from '@/prompts'
import { roleIcon, statusOf } from '../look'
import type { Lists } from '../lists'
import { Action } from '../parts/bits'
import { Chip } from '../parts/chips'
import { Disc } from '../parts/disc'
import { useAskOperator } from '../operator'
import { t } from '@/lang'

/** What waits for the user at the end of a chat: a question, a plan, a tool or a form, answered in place. */

export function NeedCard({ title, from, children, className }: { title: string; /** Another agent than the chat's own. */ from?: { agent: Agent; lists: Lists }; children: ReactNode; className?: string }) {
  return (
    <article data-need aria-label={title} className={cn('flex flex-col gap-3 rounded-[20px] border-[1.5px] border-state-needs/60 bg-needbg p-4 md:ml-[45px] md:rounded-2xl', className)}>
      <h3 className="flex items-center gap-2.5 text-[16px] font-bold text-needtx">
        {from && <Disc icon={roleIcon(from.agent)} size={36} status={statusOf(from.agent, from.lists.views[from.agent.id], false)} />}
        {title}
      </h3>
      {children}
    </article>
  )
}

function useDecide(host: HostRuntime, p: PendingPermission) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [gone, setGone] = useState(false)
  async function decide(decision: 'allow' | 'deny', why = '', extra: Parameters<typeof decidePermission>[4] = {}) {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await decidePermission(host.client, p.id, decision, why.trim(), extra)
      host.store.setState((s) => ({ permissions: s.permissions.filter((x) => x.id !== p.id) }))
    } catch (e) {
      const err = ConnectError.from(e)
      // Someone answered first, at the terminal or from another device: not an error.
      setGone(err.code === Code.NotFound)
      setError(err.code === Code.NotFound ? t('Already answered elsewhere.') : err.rawMessage)
    } finally {
      setBusy(false)
    }
  }
  return { busy, error, off: busy || gone, decide }
}

const Foot = ({ error, readOnly }: { error: string; readOnly: boolean }) => (error || readOnly ? <p role={error ? 'alert' : undefined} className={cn('text-sm', error ? 'text-destructive' : 'text-muted-foreground')}>{error || t('This browser can only read. Answer from another device.')}</p> : null)
const Buttons = ({ children }: { children: ReactNode }) => <div className="flex flex-wrap gap-2 max-md:[&>button]:h-12 max-md:[&>button]:flex-1 max-md:[&>button]:rounded-full">{children}</div>
const agentName = (from: { agent: Agent; lists: Lists }) => from.lists.views[from.agent.id]?.name ?? from.agent.name

export function PromptCard({ host, prompt: p, from, readOnly }: { host: HostRuntime; prompt: PendingPermission; from?: { agent: Agent; lists: Lists }; readOnly: boolean }) {
  switch (p.kind) {
    case PermissionKind.QUESTION: return <QuestionCard host={host} prompt={p} from={from} readOnly={readOnly} /> // lang:ok: switch
    case PermissionKind.PLAN: return <PlanCard host={host} prompt={p} from={from} readOnly={readOnly} /> // lang:ok: switch
    case PermissionKind.ELICITATION: if (p.elicitation) return <FormCard host={host} prompt={p} from={from} readOnly={readOnly} /> // lang:ok: switch
  }
  return <ToolCard host={host} prompt={p} from={from} readOnly={readOnly} />
}

type Card = Parameters<typeof PromptCard>[0] // lang:ok: generic type

function QuestionCard({ host, prompt: p, from, readOnly }: Card) {
  const [picks, setPicks] = useState<Picks>({})
  const { off, error, decide } = useDecide(host, p)
  const send = (all: Picks) => void decide('allow', '', { answers: answersOf(p.questions, all) })
  // One question with one answer: the button is the answer.
  const only = p.questions.length === 1 && !p.questions[0]!.multiSelect && !hasPreviews(p.questions[0]!) ? p.questions[0] : undefined
  const complete = isComplete(p.questions, picks)
  return (
    <NeedCard title={from ? t('{name} asks', { name: agentName(from) }) : t('Question for you')} from={from}>
      <form
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault()
          if (complete && !readOnly) send(picks)
        }}
      >
        {p.questions.map((q) => <Question key={q.question} q={q} picks={picks} onPicks={setPicks} onOne={only ? (label) => send(pickOption({}, q, label)) : undefined} disabled={readOnly || off} />)}
        <Buttons>
          {(!only || complete) && <Action type="submit" fill="need" disabled={!complete || readOnly || off}>{t('Send answer')}</Action>}
          {/* lang:ok: sent to the agent */}
          <Action disabled={readOnly || off} onClick={() => void decide('deny', 'The user dismissed the question without answering. Carry on without it, or ask in your reply instead.')}>{t('Dismiss')}</Action>
        </Buttons>
      </form>
      <Foot error={error} readOnly={readOnly} />
    </NeedCard>
  )
}

function Question({ q, picks, onPicks, onOne, disabled }: { q: PromptQuestion; picks: Picks; onPicks: (f: (cur: Picks) => Picks) => void; onOne?: (label: string) => void; disabled: boolean }) {
  const [peek, setPeek] = useState<string>()
  const chosen = picks[q.question]?.labels ?? []
  const preview = hasPreviews(q) ? previewOf(q, picks, peek) : undefined
  return (
    <fieldset className="flex min-w-0 flex-col gap-2">
      <legend className="mb-2 text-[16px] leading-6 font-semibold">{q.question}</legend>
      <div className={cn('gap-3', hasPreviews(q) && 'grid md:grid-cols-2')}>
        <div className="flex flex-col gap-1.5">
          {q.options.map((o) => {
            const on = chosen.includes(o.label)
            return (
              <button
                key={o.label}
                type="button"
                role={onOne ? undefined : q.multiSelect ? 'checkbox' : 'radio'}
                aria-checked={onOne ? undefined : on}
                disabled={disabled}
                onMouseEnter={() => setPeek(o.label)}
                onMouseLeave={() => setPeek(undefined)}
                onClick={() => (onOne ? onOne(o.label) : onPicks((cur) => pickOption(cur, q, o.label)))}
                className={cn('min-h-11 cursor-pointer rounded-xl px-3.5 py-2.5 text-left transition-colors disabled:cursor-default disabled:opacity-60', on ? 'bg-state-needs text-onneed' : 'bg-soft hover:bg-hover')}
              >
                <span className="block text-[14.5px] font-semibold">{o.label}</span>
                {o.description && <span className={cn('block text-[13px]', on ? 'opacity-80' : 'text-muted-foreground')}>{o.description}</span>}
              </button>
            )
          })}
        </div>
        {hasPreviews(q) && <div aria-label={t("Preview")} className="max-h-80 min-h-24 overflow-auto rounded-xl bg-background p-3">{preview && <Markdown>{preview}</Markdown>}</div>}
      </div>
      <Input aria-label={t('Other answer to {question}', { question: q.question })} disabled={disabled} value={picks[q.question]?.other ?? ''} onChange={(e) => onPicks((cur) => writeOther(cur, q, e.target.value))} placeholder={t("Another answer")} className="h-11 rounded-xl border-0 bg-background/60 px-3.5" />
    </fieldset>
  )
}

function PlanCard({ host, prompt: p, from, readOnly }: Card) {
  const [why, setWhy] = useState('')
  const { off, error, decide } = useDecide(host, p)
  return (
    <NeedCard title={from ? t('{name} has a plan', { name: agentName(from) }) : t('Plan to approve')} from={from}>
      <Markdown className="text-[15px] leading-[23px]">{p.plan}</Markdown>
      <MarkdownField aria-label={t("What to change")} value={why} disabled={readOnly || off} onValueChange={setWhy} placeholder={t("What to change")} className="min-h-11 rounded-xl border-0 bg-background/60 px-3.5 py-2.5" />
      <Buttons>
        <Action fill="need" disabled={readOnly || off || !!why.trim()} onClick={() => void decide('allow')}>{t('Approve')}</Action>
        <Action disabled={readOnly || off || !why.trim()} onClick={() => void decide('deny', why)}>{t('Keep planning')}</Action>
      </Buttons>
      <Foot error={error} readOnly={readOnly} />
    </NeedCard>
  )
}

function ToolCard({ host, prompt: p, from, readOnly }: Card) {
  const [why, setWhy] = useState('')
  const { off, error, decide } = useDecide(host, p)
  return (
    <NeedCard title={from ? t('{name} asks to use {tool}', { name: agentName(from), tool: p.tool }) : t('Allow {tool}?', { tool: p.tool })} from={from}>
      {p.summary && <pre className="max-h-48 overflow-auto rounded-xl bg-background/60 px-3.5 py-2.5 font-mono text-[13px] break-all whitespace-pre-wrap">{p.summary}</pre>}
      <Input aria-label={t("What to do instead")} value={why} disabled={readOnly || off} onChange={(e) => setWhy(e.target.value)} placeholder={t("What to do instead")} className="h-11 rounded-xl border-0 bg-background/60 px-3.5" />
      <Buttons>
        <Action fill="need" disabled={readOnly || off} onClick={() => void decide('allow')}>{t('Allow')}</Action>
        {/* lang:ok: sent to the agent */}
        <Action disabled={readOnly || off} onClick={() => void decide('deny', why.trim() || 'The user said no.')}>{t('Deny')}</Action>
      </Buttons>
      <Foot error={error} readOnly={readOnly} />
    </NeedCard>
  )
}

/** What an MCP server asks for: a form, or a link to open. */
function FormCard({ host, prompt: p, from, readOnly }: Card) {
  const e = p.elicitation!
  const [values, setValues] = useState<FormValues>(() => defaultValues(e.fields))
  const { off, error, decide } = useDecide(host, p)
  const link = e.mode === 'url'
  return (
    <NeedCard title={t('{server} asks', { server: e.server })} from={from}>
      {e.message && <p className="whitespace-pre-wrap">{e.message}</p>}
      {link ? <code className="max-h-24 overflow-auto rounded-xl bg-background/60 px-3.5 py-2.5 font-mono text-[13px] break-all">{e.url}</code> : e.fields.map((f) => <FormField key={f.name} f={f} value={values[f.name] ?? []} onValue={(v) => setValues((cur) => ({ ...cur, [f.name]: v }))} disabled={readOnly || off} />)}
      <Buttons>
        {link && <Action onClick={() => window.platform?.openExternal(e.url)}>{t('Open link')}</Action>}
        <Action fill="need" disabled={readOnly || off || (!link && !isFilled(e.fields, values))} onClick={() => void decide('allow', '', link ? {} : { values: valuesOf(e.fields, values) })}>{link ? t('Done') : t('Send')}</Action>
        <Action disabled={readOnly || off} onClick={() => void decide('deny')}>{t('Decline')}</Action>
      </Buttons>
      <Foot error={error} readOnly={readOnly} />
    </NeedCard>
  )
}

const INPUT_TYPE: Record<string, string> = { email: 'email', uri: 'url', date: 'date' }

function FormField({ f, value, onValue, disabled }: { f: ElicitationField; value: string[]; onValue: (v: string[]) => void; disabled: boolean }) {
  const id = useId()
  const one = value[0] ?? ''
  const look = 'h-11 rounded-xl border-0 bg-background/60 px-3.5'
  const title = <>{f.title}{f.required && <span className="text-destructive"> *</span>}</>
  const hint = f.description && <span id={`${id}-hint`} className="block text-[13px] text-muted-foreground">{f.description}</span>
  const common = { id, disabled, value: one, 'aria-describedby': f.description ? `${id}-hint` : undefined }
  if (f.type === 'boolean' || f.type === 'multi_enum') {
    const options = f.type === 'boolean' ? [{ value: 'true', label: f.title }] : f.options
    return (
      <fieldset className="flex flex-col gap-1">
        {f.type === 'multi_enum' && <legend className="mb-1 text-sm font-semibold">{title}</legend>}
        {options.map((o) => (
          <label key={o.value} className="flex min-h-9 cursor-pointer items-center gap-2.5 text-[15px] coarse:min-h-11">
            <Checkbox disabled={disabled} checked={value.includes(o.value)} onCheckedChange={(on) => onValue(f.type === 'boolean' ? [on ? 'true' : 'false'] : on ? [...value, o.value] : value.filter((v) => v !== o.value))} />
            {o.label}
          </label>
        ))}
        {hint}
      </fieldset>
    )
  }
  return (
    <label htmlFor={id} className="flex flex-col gap-1.5 text-sm font-semibold">
      <span>{title}</span>
      {f.type === 'enum' ? (
        <Select {...common} onChange={(e) => onValue([e.target.value])} className={look}>
          <option value="">{f.required ? t('Choose') : t('None')}</option>
          {f.options.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
        </Select>
      ) : f.type === 'number' || f.type === 'integer' ? (
        <Input {...common} type="number" step={f.type === 'integer' ? 1 : 'any'} min={f.minimum || undefined} max={f.maximum || undefined} onChange={(e) => onValue([e.target.value])} className={look} />
      ) : (
        <Input {...common} type={INPUT_TYPE[f.format] ?? 'text'} placeholder={f.format === 'date-time' ? '2026-12-31T09:00:00Z' : undefined} minLength={f.minLength || undefined} maxLength={f.maxLength || undefined} onChange={(e) => onValue([e.target.value])} className={look} />
      )}
      {hint}
    </label>
  )
}

/** What carries the plan out, as picked beside Approve: "" is left to the host. */
interface Onto { kind: string; model: string; effort: string }

/** Approves a plan on what was picked; with nothing picked, on what the planner was given for the work, else the CLI's usual choice. */
async function approve(host: HostRuntime, planner: Agent, to: Onto) {
  const { executor } = await approveOn(host, planner, to)
  // No event tells of the link: without it the planner stands beside its builder until the agents are read again.
  if (executor) host.store.setState(handedOver(planner.id, executor.id))
}

async function approveOn(host: HostRuntime, planner: Agent, to: Onto) {
  const kind = to.kind || planner.kind
  const moved = kind !== planner.kind
  // Another CLI hands the work to a successor there. A CLI picked by hand is named even when it is the planner's own and no
  // model is: with neither, the host's ranking may build on another one.
  const named = moved || (to.kind && !to.model) ? kind : ''
  const effort = to.effort || undefined
  if (to.model) return approveAgent(host.client, planner.id, named, !moved && !effort && to.model === planner.model ? { keepModel: true } : { model: to.model, effort })
  if (!moved && (planner.execTier || planner.execProfile || planner.remoteId)) return approveAgent(host.client, planner.id, named, effort ? { effort } : {})
  const { clis } = await listModelChoices(host.client, { agent: planner.id })
  const usual = clis.find((c) => c.kind === kind)?.default
  if (usual?.tier) return approveAgent(host.client, planner.id, named, { tier: usual.tier, effort })
  if (usual?.model) return approveAgent(host.client, planner.id, named, { model: usual.model, effort: effort ?? (usual.effort || undefined) })
  return approveAgent(host.client, planner.id, named, moved || effort ? { effort } : { keepModel: true })
}

function BuildOn({ host, planner, to, onTo, disabled }: { host: HostRuntime; planner: Agent; to: Onto; onTo: (to: Onto) => void; disabled: boolean }) {
  const askOperator = useAskOperator(host)
  const { clis, loading, load } = useModelChoices(host, { agent: planner.id })
  const kind = to.kind || planner.kind
  const name = [to.model ? choiceLabel(to.model) : t('Automatic'), to.effort && effortLabel(to.effort)].filter(Boolean).join(' ')
  return (
    <ActionMenu
      side="top"
      onOpenChange={(o) => o && load()}
      entries={modelMenuEntries({ clis, loading, kind, model: to.model, effort: to.effort, automatic: true, onOperator: askOperator, onModel: (k, model) => onTo({ kind: k, model, effort: keptEffort(clis.find((c) => c.kind === k), model, to.effort) }), onEffort: (effort) => onTo({ ...to, kind, effort }) })}
      // With nothing picked the host may choose the CLI, so none is named.
      trigger={<Chip label={to.kind ? t('Build with: {cli}, {name}', { cli: cliName(kind), name }) : t('Build with: {name}', { name })} disabled={disabled} onPointerEnter={load} className="self-start bg-soft" icon={to.kind ? <VendorIcon decorative kind={kind} vendor={modelVendor(kind, to.model)} className="size-4" /> : undefined}>{name}</Chip>}
    />
  )
}

/** A plan or a question an agent sent as a message to the user. */
export function AskedCard({ host, message: m, planner, readOnly }: { host: HostRuntime; message: Message; /** The agent whose plan the host approves; none when the sender goes on by an answer. */ planner?: Agent; readOnly: boolean }) {
  const [text, setText] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [to, setTo] = useState<Onto>({ kind: '', model: '', effort: '' })
  const from = m.from?.id ?? ''
  const plan = m.type === MessageType.PLAN
  const why = askedWhy(m)
  const send = (call: () => Promise<unknown>) => {
    setBusy(true)
    setError('')
    call().then(() => setText(''), (e: unknown) => setError(refusal(e))).finally(() => setBusy(false))
  }
  const off = readOnly || busy
  return (
    <NeedCard title={plan ? t('Plan to approve') : t('Question for you')}>
      <Markdown className="text-[15px] leading-[23px]">{m.body}</Markdown>
      {why && <p className="text-[13.5px] text-muted-foreground">{why}</p>}
      <MarkdownField aria-label={plan ? t('What to change') : t('Your answer')} value={text} disabled={off} onValueChange={setText} placeholder={plan ? t('What to change') : t('Your answer')} className="min-h-11 rounded-xl border-0 bg-background/60 px-3.5 py-2.5" />
      {plan && planner && !readOnly && <BuildOn host={host} planner={planner} to={to} onTo={setTo} disabled={busy} />}
      <Buttons>
        {plan && <Action fill="need" disabled={off || !!text.trim()} onClick={() => send(() => (planner ? approve(host, planner, to) : answerApproved(host.client, from)))}>{t('Approve')}</Action>}
        <Action fill={plan ? 'soft' : 'need'} disabled={off || !text.trim()} onClick={() => send(() => answer(host.client, from, text.trim()))}>{plan ? t('Keep planning') : t('Send answer')}</Action>
      </Buttons>
      <Foot error={error} readOnly={readOnly} />
    </NeedCard>
  )
}
