import { CheckCircle2, ChevronDown, ChevronUp, ClipboardList, FileText, MessageCircleQuestion, XCircle } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { MarkdownField } from '@/components/ui/markdown-field'
import { answer, approveAgent } from '@/actions'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Select } from '@/components/ui/input'
import { cliChoiceLabel, cliName, cliChoices, cliUnavailable } from '@/cli'
import { useApp, useAppState, useHostState } from '@/context'
import { MESSAGE_LABEL } from '@/derive'
import { AgentPhase, AgentRole, MessageType, type Message } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { familiesOf, modelChoices, modelLabel, refusal } from '@/models'
import { useModelsRead } from './model-menu'
import { Markdown } from './markdown'
import { tiersOf } from './spawn-dialogs'

const LONG = 700
/** The pick that keeps the plan's own model for the execution (no model named). */
const KEEP_MODEL = '@keep'
/** What a collapsed card draws of its body: a preview, not the whole report (Streamdown parses what it renders). */
const PREVIEW = 1200
/** The preview, cut on a whole character: `slice` counts UTF-16 units and could end on half an emoji. */
function preview(body: string): string {
  const s = body.slice(0, PREVIEW)
  const last = s.charCodeAt(s.length - 1)
  return last >= 0xd800 && last <= 0xdbff ? s.slice(0, -1) : s
}

function fromName(m: Message): string {
  const name = m.from?.name || m.from?.id || 'someone'
  // An agent of another run: names repeat across runs, so say which; one of another host says where it runs too.
  const run = m.from?.runId && m.from.runId !== m.runId ? `run ${m.from.runId}` : ''
  const host = m.fromHostName ? `host ${m.fromHostName}` : ''
  const where = [run, host].filter(Boolean).join(', ')
  return where ? `${name} (${where})` : name
}

function stamp(m: Message): string {
  return m.createdAt ? new Date(Number(m.createdAt.seconds) * 1000).toLocaleString() : ''
}

const ICON: Partial<Record<MessageType, React.ReactNode>> = {
  [MessageType.PLAN]: <ClipboardList className="size-4 text-primary" />,
  [MessageType.QUESTION]: <MessageCircleQuestion className="size-4 text-state-needs" />,
  [MessageType.DONE]: <CheckCircle2 className="size-4 text-state-done" />,
  [MessageType.FAILED]: <XCircle className="size-4 text-state-failed" />,
}

/** A mesh message to or from an agent, in its chat: a plan or question waiting on the user is answerable in place. */
export function MessageCard({ host, message: m, open }: { host: HostRuntime; message: Message; open: boolean }) {
  const app = useApp()
  const focused = useAppState((s) => s.focusMessage?.hostId === host.info.id && s.focusMessage.id === m.id)
  const ref = useRef<HTMLElement>(null)
  const long = m.body.length > LONG
  const [expanded, setExpanded] = useState(open || focused)
  const collapsed = long && !expanded && !open
  // An `OpenView` plan: the card comes into view, marked for a moment (the mark is the app's, not kept anywhere).
  useEffect(() => {
    if (!focused) return
    app.claimFocusMessage()
    setExpanded(true)
    ref.current?.scrollIntoView?.({ block: 'center' })
    const t = setTimeout(() => app.clearFocusMessage(), 3000)
    return () => clearTimeout(t)
  }, [focused, app])
  return (
    <article ref={ref} aria-label={`${MESSAGE_LABEL[m.type]} from ${fromName(m)}`} aria-current={focused || undefined} className={`flex flex-col gap-2 rounded-lg border bg-card p-3 ${open ? 'border-state-needs' : ''} ${focused ? 'ring-2 ring-primary' : ''}`}>
      <header className="flex items-center gap-2 text-xs">
        {ICON[m.type] ?? <FileText className="size-4 text-muted-foreground" />}
        <Badge>{MESSAGE_LABEL[m.type]}</Badge>
        <span className="font-medium">{fromName(m)}</span>
        <span className="text-muted-foreground">to {m.toName || m.toId}</span>
        <span className="flex-1" />
        {m.queued && <Badge className="border-state-needs text-state-needs">{m.queuedReason || 'waiting for the host'}</Badge>}
        {open && <Badge className="border-state-needs text-state-needs">waiting for you</Badge>}
        <time className="text-muted-foreground">{stamp(m)}</time>
      </header>
      <div className={collapsed ? 'max-h-40 overflow-hidden [mask-image:linear-gradient(black_60%,transparent)]' : ''}>
        <Markdown>{collapsed ? preview(m.body) : m.body}</Markdown>
      </div>
      {long && !open && (
        <Button size="sm" variant="ghost" className="self-start" onClick={() => setExpanded((e) => !e)}>
          {expanded ? <ChevronUp /> : <ChevronDown />} {expanded ? 'Show less' : 'Show all'}
        </Button>
      )}
      {open && <AnswerForm host={host} message={m} />}
    </article>
  )
}

/**
 * The user's reply: a question is answered and a plan sent back with changes as an `answer` to the author. Approving the plan of
 * a worker in its plan phase is `ApproveAgent` (only that moves it on to building), on its own CLI or another one the host has.
 */
export function AnswerForm({ host, message: m }: { host: HostRuntime; message: Message }) {
  const [text, setText] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const author = m.from?.id ?? ''
  const isPlan = m.type === MessageType.PLAN
  const agent = useHostState(host, (s) => s.agents[author])
  const settings = useHostState(host, (s) => s.settings)
  const daemon = useHostState(host, (s) => s.daemon)
  // A lead's plan to the user has no plan phase on the host: it stays a plain answer.
  const planner = isPlan && agent?.role === AgentRole.WORKER && agent.phase === AgentPhase.PLANNING ? agent : undefined
  // Another host's agent cannot change CLI (the host refuses it). A CLI that cannot start here stays listed, greyed.
  const choices = planner && !planner.remoteId ? cliChoices(settings, daemon).filter((c) => c.kind !== planner.kind) : []
  const [kind, setKind] = useState('')
  // A plan with no execution tier set is refused until the user says what carries it out: the choice shows here, by Approve.
  const [needsPick, setNeedsPick] = useState(false)
  const [exec, setExec] = useState('')
  // The models offered are those of the CLI that carries it out: the picked one, else the planner's own.
  const execKind = kind || planner?.kind || ''
  const { listed, load } = useModelsRead(host, execKind)
  const execModels = needsPick && planner ? modelChoices(settings, execKind, familiesOf(listed, execKind)) : []
  const [tier, setTier] = useState('')
  // The execution tier approval sends: the pick, else the preset, else the usual default (`mid`, else the CLI's first).
  // A planner spawned without a preset exec tier has none for the host to fall back on, so approving it with no tier
  // is refused (`name repo-planner's execution tier`): naming a tier by default (and offering the pick) makes
  // the desktop's Approve work at all; the model pick above still covers a refusal that names a tier.
  const chosenKind = kind || planner?.kind || ''
  const tiers = planner ? tiersOf(settings, chosenKind) : []
  const startTier = (cli: string): string => {
    const have = tiersOf(settings, cli)
    if (cli === planner?.kind) return planner.execTier || (have.includes('mid') ? 'mid' : (have[0] ?? ''))
    return have.includes(planner?.execTier ?? '') ? planner!.execTier : (have.includes('mid') ? 'mid' : (have[0] ?? ''))
  }
  const execTier = planner ? (tier && tiers.includes(tier) ? tier : startTier(chosenKind)) : ''
  // A preset execution tier/profile is the host's fallback to honour: naming that tier drops a preset profile
  // (its tools never load), and a remote planner's settings are not these, so send no pick there either — unless
  // the user actually changed the tier here, or picked another CLI to carry it out. Only a preset-less planner
  // gets the default tier named for it (above).
  const preset = !!planner && !(kind && kind !== planner.kind) && (!!planner.execTier || !!planner.execProfile || !!planner.remoteId)
  // Ending back on the starting tier is not a change: comparing with it keeps a preset profile honoured.
  const changed = !!tier && tier !== startTier(chosenKind)
  const approvePick = needsPick ? (exec === KEEP_MODEL ? { keepModel: true } : { model: exec }) : changed || !preset ? { tier: execTier } : {}
  async function send(call: () => Promise<unknown>) {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await call()
      setText('')
    } catch (e) {
      const why = refusal(e)
      if (planner && /execution tier/.test(why)) {
        setNeedsPick(true)
        setError('This plan has no execution tier set: choose what carries it out, then approve.')
        load()
      } else setError(why)
    } finally {
      setBusy(false)
    }
  }
  return (
    <form
      aria-label={isPlan ? 'Answer the plan' : 'Answer the question'}
      className="flex flex-col gap-2 border-t pt-3"
      onSubmit={(e) => {
        e.preventDefault()
        if (text.trim()) void send(() => answer(host.client, author, text.trim()))
      }}
    >
      <MarkdownField
        aria-label={isPlan ? 'Changes to ask for' : 'Your answer'}
        className="min-h-16"
        value={text}
        onValueChange={setText}
        placeholder={isPlan ? 'What should change? (to approve, no text needed)' : 'Answer for the agent'}
      />
      <div className="flex flex-wrap items-center gap-2">
        {isPlan && (
          // Typed changes are not an approval: send them with Request changes, or clear the box to approve.
          <Button disabled={busy || !!text.trim() || (needsPick && !exec)} title={text.trim() ? 'Clear the text to approve, or use Request changes' : undefined} onClick={() => void send(() => (planner ? approveAgent(host.client, author, kind, approvePick) : answer(host.client, author, 'approved')))}>
            Approve
          </Button>
        )}
        {planner && !planner.remoteId && !needsPick && (
          <Select aria-label="Execution tier" title="The tier the plan executes on" className="w-auto" disabled={busy} value={execTier} onChange={(e) => setTier(e.target.value)}>
            {tiers.map((t) => (
              <option key={t} value={t}>
                {t}
              </option>
            ))}
          </Select>
        )}
        {planner && choices.length > 0 && (
          <Select aria-label="Runs on" title="The CLI that carries out the plan" className="w-auto" disabled={busy} value={kind} onChange={(e) => {
            setKind(e.target.value)
            setExec('')
            setTier('')
          }}>
            <option value="">{cliName(planner.kind)} (its own)</option>
            {choices.map((c) => (
              <option key={c.kind} value={c.kind} disabled={!!cliUnavailable(c)}>
                {cliChoiceLabel(c)}
              </option>
            ))}
          </Select>
        )}
        {planner && needsPick && (
          <Select aria-label="Carried out on" title="The model that carries out the plan" className="w-auto" disabled={busy} value={exec} onChange={(e) => setExec(e.target.value)}>
            <option value="">Carry it out on…</option>
            {!kind && <option value={KEEP_MODEL}>Its planning model</option>}
            {execModels.map((m) => (
              <option key={m} value={m}>{modelLabel(m)}</option>
            ))}
          </Select>
        )}
        <Button type="submit" variant={isPlan ? 'secondary' : 'default'} disabled={busy || !text.trim()}>
          {isPlan ? 'Request changes' : 'Send answer'}
        </Button>
        {error && <p role="alert" className="basis-full text-xs text-destructive">{error}</p>}
      </div>
    </form>
  )
}
