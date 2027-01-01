import { ArrowDownLeft, ArrowUpRight, Check, ChevronRight, Copy, FileText, Info, MessageCircleQuestionMark, Paperclip, Undo2, Wrench, X } from 'lucide-react'
import { Fragment, memo, useEffect, useState, type ReactNode } from 'react'
import { fetchThumb, isImagePath, shownName, splitImages, thumbs } from '@/attachments'
import { Markdown } from '@/components/markdown'
import { RowContextMenu } from '@/components/ui/menu'
import { useApp } from '@/context'
import { asksUser, MESSAGE_LABEL } from '@/derive'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import type { Message, PermissionAnswer } from '@/gen/agentmesh/v1/types_pb'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { modelLabel } from '@/models'
import { answersFromResult } from '@/prompts'
import { doorbellLine, sameBlock, type Block, type Item, type ToolCall } from '@/transcript'
import type { Lists } from '../lists'
import { saidAt, toolLine, toolNow, toolsLine } from '../words'
import { t, tn, tr } from '@/lang'

/** The parts of a conversation: what was said, and in one quiet line what was done between. */

type Said = Extract<Block, { kind: 'user' | 'assistant' }>
type Quiet = Exclude<Item, Said | { kind: 'output' } | { kind: 'asked' } | { kind: 'answer' }>

const isDevice = (m: Message) => m.from?.class === ActorClass.DEVICE

/** A conversation as it is drawn: the quiet items between two things said share a line. */
export function group(items: Item[]): (Item | { kind: 'quiet'; id: string; items: Quiet[] })[] {
  const out: ReturnType<typeof group> = []
  for (const i of items) {
    if (i.kind === 'user' || i.kind === 'assistant' || i.kind === 'output' || i.kind === 'asked' || i.kind === 'answer' || (i.kind === 'message' && isDevice(i.message))) {
      out.push(i)
      continue
    }
    const last = out[out.length - 1]
    if (last?.kind === 'quiet') last.items.push(i)
    else out.push({ kind: 'quiet', id: `q-${i.id}`, items: [i] })
  }
  return out
}

/** The user's words: a bubble at the right, with its pictures above it. */
export function Bubble({ host, agentId, body, at = 0, faint = false, foot, onBack, chosen = false }: { host: HostRuntime; agentId: string; body: string; at?: number; faint?: boolean; foot?: ReactNode; /** For a message the user typed: go back to before it. */ onBack?: () => void; /** It is the one gone back to before. */ chosen?: boolean }) {
  const { paths, text } = splitImages(body)
  const [loaded, setLoaded] = useState<Record<string, string>>({})
  const key = paths.join('\0')
  useEffect(() => {
    let live = true
    for (const p of key.split('\0')) if (p && isImagePath(p) && !thumbs.get(p)) void fetchThumb(host.client, agentId, p).then((url) => live && url && setLoaded((cur) => ({ ...cur, [p]: url })))
    return () => void (live = false)
  }, [host, agentId, key])
  return (
    <div className="ml-auto flex w-fit max-w-[88%] flex-col items-end gap-1.5 md:max-w-[82%]">
      {paths.length > 0 && (
        <ul aria-label={t("Attachments")} className="flex flex-wrap justify-end gap-1.5">
          {paths.map((p, n) => {
            const url = thumbs.get(p) || loaded[p]
            return <li key={`${n}-${p}`} title={shownName(p)}>{url ? <img src={url} alt={shownName(p)} className="max-h-48 max-w-64 rounded-xl object-contain" /> : <span className="flex items-center gap-1.5 rounded-xl bg-soft px-3 py-2 text-[13px]">{isImagePath(p) ? <Paperclip aria-hidden className="size-3.5" /> : <FileText aria-hidden className="size-3.5" />}{shownName(p)}</span>}</li>
          })}
        </ul>
      )}
      <div className="flex max-w-full items-end gap-2">
        {onBack && (
          <>
            <button type="button" aria-label={t("Go back to before this message")} title={t("Go back to before this")} aria-pressed={chosen} onClick={onBack} className="grid size-[30px] shrink-0 cursor-pointer place-items-center rounded-[9px] text-muted-foreground outline-none transition-colors hover:bg-soft hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring aria-pressed:bg-tone aria-pressed:text-ink coarse:size-11">
              <Undo2 aria-hidden className="size-4" />
            </button>
            {at > 0 && <time dateTime={new Date(at).toISOString()} className="shrink-0 pb-1.5 text-[11.5px] text-muted-foreground tabular-nums">{saidAt(at)}</time>}
          </>
        )}
        {text && <div title={saidAt(at)} className={cn('min-w-0 max-w-full rounded-2xl rounded-br-[5px] bg-tone/22 px-[15px] py-2 md:bg-accent', chosen && 'ring-2 ring-tone', faint && 'opacity-60')}><Markdown breaks className="text-[15px] leading-[23px]">{text}</Markdown></div>}
      </div>
      {foot}
    </div>
  )
}

interface Shared { host: HostRuntime; agentId: string; lists: Lists; /** The mark and the name beside what the agent says. */ who: { mark: ReactNode; name: string } }

export const ItemView = memo(
  function ItemView({ item, running, waiting, onBack, chosen, ...x }: Shared & { item: ReturnType<typeof group>[number]; /** The agent is in its last tool. */ running: boolean; /** What it asked waits for its answer. */ waiting: boolean; /** Opens going back to before a message the user typed. */ onBack?: (entry: string) => void; /** It is the one gone back to before. */ chosen?: boolean }) {
    const app = useApp()
    const menu = (text: string, back?: () => void) => [{ label: t('Copy'), icon: <Copy aria-hidden className="size-4" />, onSelect: () => void app.copyText(text, t('message')) }, ...(back ? [{ label: t('Go back to here'), icon: <Undo2 aria-hidden className="size-4" />, onSelect: back }] : [])]
    switch (item.kind) {
      case 'user': {
        const back = onBack && !item.entry.midTurn ? () => onBack(item.entry.id) : undefined
        return <RowContextMenu entries={menu(item.entry.text, back)}><Bubble {...x} body={item.entry.text} at={item.at} onBack={back} chosen={chosen} />{item.entry.truncated && <Cut />}</RowContextMenu>
      }
      case 'message':
        return <RowContextMenu entries={menu(item.message.body)}><Bubble {...x} body={item.message.body} at={item.at} /></RowContextMenu>
      case 'assistant':
        return (
          <RowContextMenu entries={menu(item.entry.text)} className="flex gap-[13px]">
            {x.who.mark}
            <div className="min-w-0 flex-1">
              <p className="mb-0.5 flex items-baseline gap-2"><span className="text-[13px] font-bold md:text-muted-foreground">{x.who.name}</span><time dateTime={new Date(item.at).toISOString()} className="text-[11.5px] text-muted-foreground tabular-nums">{saidAt(item.at)}</time>{item.entry.summary && <span className="text-[11.5px] text-muted-foreground">{t('summary')}</span>}</p>
              <Markdown className="text-[15px] leading-[23px]">{item.entry.text}</Markdown>
              {item.entry.truncated && <Cut />}
            </div>
          </RowContextMenu>
        )
      case 'output':
        return <pre className={cn('max-h-64 overflow-auto rounded-xl bg-term px-3.5 py-2.5 font-mono text-[13px] whitespace-pre-wrap md:ml-[45px]', item.entry.isError ? 'text-destructive' : 'text-muted-foreground')}>{item.entry.text}</pre>
      case 'answer':
        return <Answered a={item.answer} name={item.answer.agentId === x.agentId ? '' : (x.lists.views[item.answer.agentId]?.name ?? item.answer.agentName)} />
      case 'asked':
        return <Asked call={item.call} waiting={waiting} />
      case 'quiet':
        return <QuietLine items={item.items} running={running} lists={x.lists} agentId={x.agentId} />
      default:
        return null
    }
  },
  (a, b) => a.host === b.host && a.agentId === b.agentId && a.chosen === b.chosen && !a.onBack === !b.onBack && a.running === b.running && a.waiting === b.waiting && a.lists === b.lists && a.who.name === b.who.name && sameItem(a.item, b.item),
)

function sameItem(a: ReturnType<typeof group>[number], b: ReturnType<typeof group>[number]): boolean { // lang:ok: generic type
  if (a === b) return true
  if (a.kind === 'quiet' && b.kind === 'quiet') return a.items.length === b.items.length && a.items.every((x, i) => sameItem(x, b.items[i]!))
  if (a.kind === 'message' && b.kind === 'message') return a.message === b.message
  if (a.kind === 'answer' || b.kind === 'answer') return a.kind === 'answer' && b.kind === 'answer' && a.answer.id === b.answer.id
  return a.kind !== 'quiet' && a.kind !== 'message' && b.kind !== 'quiet' && b.kind !== 'message' && sameBlock(a, b)
}

/** What the app's own deny sends when nothing was typed: not the user's words, so it is not shown as their reason. */
const NO_REASONS = [
  'The user said no.', // lang:ok: sent to the agent
  'The user dismissed the question without answering. Carry on without it, or ask in your reply instead.', // lang:ok: sent to the agent
]

/** The line a permission card leaves: who allowed or denied what. `name` is empty in that agent's own chat. */
function answerHead(a: PermissionAnswer, name: string): string {
  const allow = a.decision === 'allow'
  const you = a.by?.class === ActorClass.DEVICE
  if (a.kind === 'question') {
    if (!allow) return you ? t('You dismissed {name}’s question', { name }) : t('The lead dismissed {name}’s question', { name })
    return you ? t('You answered {name}', { name }) : t('The lead answered {name}', { name })
  }
  if (a.kind === 'plan') {
    if (!name) {
      if (allow) return you ? t('You approved the plan') : t('The lead approved the plan')
      return you ? t('You sent the plan back') : t('The lead sent the plan back')
    }
    if (allow) return you ? t('You approved {name}’s plan', { name }) : t('The lead approved {name}’s plan', { name })
    return you ? t('You sent {name}’s plan back', { name }) : t('The lead sent {name}’s plan back', { name })
  }
  if (!name) {
    if (allow) return you ? t('You allowed') : t('The lead allowed')
    return you ? t('You denied') : t('The lead denied')
  }
  if (allow) return you ? t('You allowed {name}', { name }) : t('The lead allowed {name}', { name })
  return you ? t('You denied {name}', { name }) : t('The lead denied {name}', { name })
}

function Answered({ a, name }: { a: PermissionAnswer; name: string }) {
  const Icon = a.kind === 'question' ? MessageCircleQuestionMark : a.decision === 'allow' ? Check : X
  const reason = NO_REASONS.includes(a.reason) ? '' : a.reason
  return (
    <p className="flex gap-2.5 text-[13px] leading-5 text-muted-foreground md:ml-[45px]">
      <Icon aria-hidden className="mt-0.5 size-4 shrink-0" />
      <span className="min-w-0 [overflow-wrap:anywhere]">
        <span className="font-semibold text-foreground">{answerHead(a, name)}</span>
        {a.summary && <>: <span className={a.kind === 'tool' ? 'font-mono text-[12px]' : undefined}>{a.summary}</span></>}
        {reason && <span className="block">{a.kind === 'question' ? reason : t('“{reason}”', { reason })}</span>}
      </span>
    </p>
  )
}

const Cut = () => <p className="text-xs text-muted-foreground">{t('Cut here. The terminal has all of it.')}</p>

function Asked({ call, waiting }: { call: ToolCall; waiting: boolean }) {
  const answers = call.result ? answersFromResult(call.result.text, call.questions) : new Map<string, string>() // lang:ok: generic type
  if (waiting) return null
  return (
    <div className="flex flex-col gap-2 rounded-2xl border px-4 py-3 md:ml-[45px]">
      {call.questions.map((q) => (
        <p key={q.question} className="flex gap-2.5">
          <MessageCircleQuestionMark aria-hidden className="mt-1 size-4 shrink-0 text-muted-foreground" />
          <span><span className="block text-muted-foreground">{q.question}</span><span className="font-semibold">{answers.get(q.question) ?? (call.result ? t('Not answered') : t('No answer yet'))}</span></span>
        </p>
      ))}
      {/* A result in another shape says itself why there is no answer; an error is written for the agent, not the user. */}
      {call.result && !call.result.isError && answers.size === 0 && <p className="text-sm text-muted-foreground">{call.result.text}</p>}
    </div>
  )
}

const chip = 'flex min-h-8 max-w-full cursor-pointer items-center gap-2 rounded-[10px] px-2 text-left text-[13.5px] text-muted-foreground transition-colors hover:bg-soft hover:text-foreground aria-expanded:bg-soft aria-expanded:text-foreground coarse:min-h-11'

/** What was done between two things said: tools in words, and who was written to. Each opens to its whole. */
function QuietLine({ items, running, lists, agentId }: { items: Quiet[]; running: boolean; lists: Lists; agentId: string }) {
  const [open, setOpen] = useState<string>()
  const toggle = (id: string) => setOpen(open === id ? undefined : id)
  const shown = items.find((i) => i.id === open)
  const last = items[items.length - 1]
  return (
    <div className="flex flex-col gap-2 md:ml-[37px]">
      <div className="-ml-2 flex flex-wrap items-center gap-x-1 gap-y-0.5 max-md:ml-[37px] md:ml-0">
        {items.map((i) => {
          const expanded = i.id === open
          const more = <ChevronRight aria-hidden className={cn('size-3.5 shrink-0 transition-transform duration-150 motion-reduce:transition-none', expanded && 'rotate-90')} />
          switch (i.kind) {
            case 'tools': {
              const now = running && i === last ? i.calls.find((c) => !c.result) : undefined
              const failed = i.calls.filter((c) => c.result?.isError).length
              return (
                <button key={i.id} type="button" aria-expanded={expanded} onClick={() => toggle(i.id)} className={chip}>
                  <Wrench aria-hidden className="size-4 shrink-0" />
                  <span className="min-w-0 truncate">{now ? toolNow(now.tool) : toolsLine(i.calls)}</span>
                  {failed > 0 && <span className="shrink-0 text-destructive">{tn('{n} failed', '{n} failed', failed)}</span>}
                  {more}
                </button>
              )
            }
            case 'message': {
              const m = i.message
              if (m.tookOver)
                return <span key={i.id} className="flex max-w-full items-center gap-2 px-2 py-1 text-[13.5px] text-muted-foreground"><Info aria-hidden className="size-4 shrink-0" />{m.limitModel === m.tookOver ? t('The limit is over: {model} goes on.', { model: modelLabel(m.tookOver) }) : t('{was} was at its limit. {model} took over.', { was: modelLabel(m.limitModel), model: modelLabel(m.tookOver) })}</span>
              const sent = i.message.from?.id === agentId
              const other = sent ? i.message.toId : (i.message.from?.id ?? '')
              const name = lists.views[other]?.name ?? (sent ? i.message.toName : i.message.from?.name) ?? ''
              const Icon = asksUser(m) ? MessageCircleQuestionMark : sent ? ArrowUpRight : ArrowDownLeft
              return (
                <button key={i.id} type="button" aria-expanded={expanded} onClick={() => toggle(i.id)} className={chip}>
                  <Icon aria-hidden className="size-4 shrink-0" />
                  {asksUser(m) ? <span className="min-w-0 truncate">{t('Asked you: {ask}', { ask: m.body.replace(/\*\*|`/g, '') })}</span> : <span className="min-w-0 truncate"><span className="font-semibold">{sent ? t('To {name}', { name: name || t('the user') }) : name || t('The mesh')}</span> {tr(MESSAGE_LABEL[i.message.type]).toLowerCase()}</span>}
                  {more}
                </button>
              )
            }
            default:
              return <span key={i.id} className="max-w-full truncate px-2 py-1 text-[13.5px] text-muted-foreground" title={i.entry.text}>{doorbellLine(i.entry.text) ?? i.entry.text.replace(/^📬\s*\[mesh\]\s*/, '')}</span>
          }
        })}
      </div>
      {shown && (shown.kind === 'tools' || shown.kind === 'message') && (
        <div className="overflow-hidden rounded-2xl bg-soft px-4 py-3">
          {shown.kind === 'message' ? <Markdown className="text-[14.5px]">{shown.message.body}</Markdown> : <ul className="flex flex-col gap-3">{shown.calls.map((c) => <Call key={c.id} call={c} />)}</ul>}
        </div>
      )}
    </div>
  )
}

function Call({ call: c }: { call: ToolCall }) {
  return (
    <li className="flex min-w-0 flex-col gap-1.5">
      <p className="text-[13px] text-muted-foreground" title={c.tool}>{toolLine(c)}</p>
      {c.input && <code className="max-h-40 overflow-auto font-mono text-[13px] break-all whitespace-pre-wrap">{c.input}</code>}
      {c.result?.text && <pre className={cn('max-h-56 overflow-auto rounded-lg bg-term px-3 py-2 font-mono text-[12.5px] whitespace-pre-wrap', c.result.isError && 'text-destructive')}>{c.result.text}{c.result.truncated && <Fragment>{'\n'}{t('(cut here)')}</Fragment>}</pre>}
    </li>
  )
}
