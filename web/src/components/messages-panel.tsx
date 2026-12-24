import { CheckCircle2, ChevronDown, ChevronUp, ClipboardList, FileText, MessageCircleQuestion, XCircle } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { MarkdownField } from '@/components/ui/markdown-field'
import { answer, approveAgent } from '@/actions'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { ActionMenu } from '@/components/ui/menu'
import { cliName } from '@/cli'
import { useApp, useAppState, useHostState } from '@/context'
import { MESSAGE_LABEL } from '@/derive'
import { AgentPhase, AgentRole, MessageType, type Message } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { effortLabel, refusal } from '@/models'
import { modelVendor } from '@/vendor'
import { choiceLabel, defaultLine, modelMenuEntries, useModelChoices } from './model-menu'
import { VendorIcon } from './vendor-icon'
import { Markdown } from './markdown'

const LONG = 700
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
 * a worker in its plan phase is `ApproveAgent` (only that moves it on to building), on what the model changer beside Approve
 * names: "Automatic" (its execution tier's pick, which the host names), a model of its own CLI (its planning model keeps the
 * conversation's cache), or a model of another CLI (a successor there carries the plan out).
 */
export function AnswerForm({ host, message: m }: { host: HostRuntime; message: Message }) {
  const [text, setText] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const author = m.from?.id ?? ''
  const isPlan = m.type === MessageType.PLAN
  const agent = useHostState(host, (s) => s.agents[author])
  // A lead's plan to the user has no plan phase on the host: it stays a plain answer.
  const planner = isPlan && agent?.role === AgentRole.WORKER && agent.phase === AgentPhase.PLANNING ? agent : undefined
  const [to, setTo] = useState<{ kind: string; model: string; effort: string }>({ kind: '', model: '', effort: '' })
  const kind = to.kind || planner?.kind || ''
  const { clis, loading, load } = useModelChoices(host, { agent: planner?.id })
  const cli = clis.find((c) => c.kind === kind)
  // What Approve sends. Automatic on its own CLI: nothing named when the planner has a preset execution tier or profile
  // (the host honours it; a remote planner's settings are its host's), else the pick the host names for it (a planner
  // with no preset is refused without one), else the usual tier. Its own planning model keeps that model. Another CLI
  // names the model it moves to, the host's default there when none was picked.
  const approvePick = (): { tier?: string; model?: string; effort?: string; keepModel?: boolean } => {
    if (!planner) return {}
    const effort = to.effort || undefined
    if (to.model) return to.model === planner.model && kind === planner.kind && !effort ? { keepModel: true } : { model: to.model, effort }
    const preset = kind === planner.kind && (!!planner.execTier || !!planner.execProfile || !!planner.remoteId)
    if (preset) return effort ? { effort } : {}
    // The tier the host's automatic pick uses keeps the tier's quota fallbacks; without one, the model it names.
    if (cli?.default?.tier) return { tier: cli.default.tier, effort }
    return cli?.default?.model ? { model: cli.default.model, effort: effort ?? (cli.default.effort || undefined) } : { effort }
  }
  async function send(call: () => Promise<unknown>) {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await call()
      setText('')
    } catch (e) {
      setError(refusal(e))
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
          <Button disabled={busy || !!text.trim()} title={text.trim() ? 'Clear the text to approve, or use Request changes' : undefined} onClick={() => void send(() => (planner ? approveAgent(host.client, author, kind === planner.kind ? '' : kind, approvePick()) : answer(host.client, author, 'approved')))}>
            Approve
          </Button>
        )}
        {planner && (
          <ActionMenu
            side="top"
            onOpenChange={(open) => open && load()}
            entries={modelMenuEntries({
              clis,
              loading,
              kind,
              model: to.model,
              effort: to.effort,
              automatic: true,
              onModel: (k, model) => setTo({ kind: k, model, effort: k === kind ? to.effort : '' }),
              onEffort: (effort) => setTo({ ...to, kind, effort }),
            })}
            trigger={
              <button
                type="button"
                disabled={busy}
                onPointerEnter={load}
                aria-label={`Carried out on: ${cliName(kind)} · ${to.model ? choiceLabel(to.model) : 'automatic'}`}
                title="What carries the plan out: its CLI, model and effort"
                className="flex h-8 min-w-0 max-w-72 items-center gap-1 rounded-md px-1.5 text-xs text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring data-popup-open:text-foreground disabled:opacity-50"
              >
                <VendorIcon kind={kind} vendor={modelVendor(kind, to.model || cli?.default?.model)} className="size-3.5 shrink-0" />
                <span className="min-w-0 truncate">{[cliName(kind), to.model ? choiceLabel(to.model) : `automatic${cli ? ` · ${defaultLine(cli)}` : ''}`, to.effort && effortLabel(to.effort)].filter(Boolean).join(' · ')}</span>
                <ChevronDown aria-hidden className="size-3 shrink-0" />
              </button>
            }
          />
        )}
        <Button type="submit" variant={isPlan ? 'secondary' : 'default'} disabled={busy || !text.trim()}>
          {isPlan ? 'Request changes' : 'Send answer'}
        </Button>
        {error && <p role="alert" className="basis-full text-xs text-destructive">{error}</p>}
      </div>
    </form>
  )
}
