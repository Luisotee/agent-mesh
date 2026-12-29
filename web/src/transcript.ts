import { TranscriptKind, type PromptQuestion, type ReadTranscriptResponse, type TranscriptEntry } from './gen/agentmesh/v1/chat_pb'
import type { Message, PermissionAnswer } from './gen/agentmesh/v1/types_pb'
import { t, tn } from '@/lang'

/**
 * What the chat view holds of an agent's conversation: the entries read so far (a window of its CLI's record) and
 * where that window begins and ends, so it can read earlier ones and follow new ones. Pure functions over it, so
 * what reading back, following and a rewritten record do is checked without a window.
 */
export interface Transcript {
  /** False when the host reads no record for this CLI. */
  supported: boolean
  sessionId: string
  entries: TranscriptEntry[]
  /** What follows them and may still change (a reply being written, a tool that runs): each read of the end replaces it. */
  pending: TranscriptEntry[]
  start: bigint
  end: bigint
  atStart: boolean
}

export const emptyTranscript = (): Transcript => ({ supported: true, sessionId: '', entries: [], pending: [], start: 0n, end: 0n, atStart: false })

/** The first read: the tail of the record. It replaces whatever was held. */
export function fromTail(res: ReadTranscriptResponse): Transcript {
  return { supported: res.supported, sessionId: res.sessionId, entries: res.entries, pending: res.pending, start: res.startOffset, end: res.endOffset, atStart: res.atStart }
}

/** Earlier entries, put before the ones held. */
export function withEarlier(t: Transcript, res: ReadTranscriptResponse): Transcript {
  // A page of another conversation, or one that doesn't end where the held entries begin (the record was rewritten or
  // reloaded while it was out), would repeat or misplace entries.
  if (res.sessionId !== t.sessionId || res.endOffset !== t.start) return t
  return { ...t, entries: [...res.entries, ...t.entries], start: res.startOffset, atStart: res.atStart }
}

/**
 * What is held after the oldest entries were dropped while following the end: the newest `keep` entries (about), from a
 * line's first entry (entries of one record line share its offset, so a cut inside a line would lose its earlier entries
 * when the page is read back) and never between a tool call and its result. `start` moves to the first kept entry, which
 * "Load earlier" reads back from. A transcript under `keep` entries, or whose cut falls past them, is unchanged.
 */
export function trimmed(t: Transcript, keep: number): Transcript {
  if (t.entries.length <= keep) return t
  // The first entry of the record line `i` is in.
  const lineStart = (i: number) => {
    if (i >= t.entries.length) return t.entries.length
    while (i > 0 && t.entries[i]!.offset === t.entries[i - 1]!.offset) i--
    return i
  }
  let n = lineStart(t.entries.length - keep)
  // A cut may not begin on a tool's result (it would lose the call it answers): begin on the next line instead.
  while (n < t.entries.length && t.entries[n]!.kind === TranscriptKind.TOOL_RESULT) n = lineStart(n + 1)
  // A result can be kept while its call was dropped (a mesh line between them, or a tool that answered late): move the
  // cut back to that call, and to the first entry of its line. Each pass only moves it earlier, so this ends.
  for (;;) {
    const calls = new Map<string, number>()
    for (let i = 0; i < n; i++) if (t.entries[i]!.kind === TranscriptKind.TOOL_CALL) calls.set(t.entries[i]!.toolUseId, i)
    let back = -1
    for (let i = n; i < t.entries.length && back < 0; i++) {
      const e = t.entries[i]!
      if (e.kind === TranscriptKind.TOOL_RESULT && calls.has(e.toolUseId)) back = calls.get(e.toolUseId)!
    }
    if (back < 0) break
    n = lineStart(back)
  }
  if (n <= 0 || n >= t.entries.length) return t
  const entries = t.entries.slice(n)
  return { ...t, entries, start: entries[0]!.offset, atStart: false }
}

export type Followed = { kind: 'more'; transcript: Transcript } | { kind: 'same' } | { kind: 'reload' }

/**
 * Entries after the ones held, from a read that began at `from` (what the transcript held when it was asked: earlier
 * entries may have come in above since, so `t` is what is held now). A record that is another conversation now (a
 * reopen, `/clear`) or that ends before where we had read (it was rewritten) can't be followed: the view reads the tail
 * again. A read that began somewhere other than where the transcript ends now is not appended: it is `same`, and the
 * next read starts from the right place.
 */
export function withLater(t: Transcript, res: ReadTranscriptResponse, from: bigint = t.end): Followed {
  if (res.sessionId !== t.sessionId || res.endOffset < t.end) return { kind: 'reload' }
  if (from !== t.end) return { kind: 'same' }
  if (res.entries.length === 0 && res.endOffset === t.end && res.pending.length === 0 && t.pending.length === 0) return { kind: 'same' }
  return { kind: 'more', transcript: { ...t, entries: res.entries.length > 0 ? [...t.entries, ...res.entries] : t.entries, pending: res.pending, end: res.endOffset } }
}

/** What the chat shows, in order: a prompt, a mesh doorbell, a reply, what a typed command printed, an event the CLI wrote itself, a question the agent asked the user, or a run of tool calls with their answers. */
export type Block =
  | { kind: 'user'; id: string; at: number; entry: TranscriptEntry }
  | { kind: 'mesh'; id: string; at: number; entry: TranscriptEntry }
  | { kind: 'assistant'; id: string; at: number; entry: TranscriptEntry }
  | { kind: 'output'; id: string; at: number; entry: TranscriptEntry }
  | { kind: 'event'; id: string; at: number; entry: TranscriptEntry }
  | { kind: 'tools'; id: string; at: number; calls: ToolCall[] }
  | { kind: 'asked'; id: string; at: number; call: ToolCall }

const ms = (t?: { seconds: bigint; nanos: number }) => (t ? Number(t.seconds) * 1000 + Math.floor(t.nanos / 1e6) : 0)

export interface ToolCall {
  id: string
  /** The CLI's id of the call (`TranscriptEntry.tool_use_id`): what a held prompt of the agent names. */
  toolUseId: string
  tool: string
  input: string
  /** What the tool answered; unset until it did. */
  result?: TranscriptEntry
  /** For a question the agent asked the user (AskUserQuestion): what it asked. */
  questions: PromptQuestion[]
}

/** Entries as blocks: consecutive tool calls fold into one block, each call with the result that carries its id. */
export function toBlocks(entries: TranscriptEntry[]): Block[] {
  const blocks: Block[] = []
  const calls = new Map<string, ToolCall>()
  let run: Extract<Block, { kind: 'tools' }> | undefined
  for (const e of entries) {
    switch (e.kind) {
      case TranscriptKind.TOOL_CALL: {
        const call: ToolCall = { id: e.id, toolUseId: e.toolUseId, tool: e.tool, input: e.toolInput, questions: e.questions }
        calls.set(e.toolUseId, call)
        if (call.questions.length > 0) {
          // A question to the user is not folded in with the tools: it is what the agent waited on.
          run = undefined
          blocks.push({ kind: 'asked', id: e.id, at: ms(e.time), call })
          break
        }
        if (!run) blocks.push((run = { kind: 'tools', id: e.id, at: ms(e.time), calls: [] }))
        run.calls.push(call)
        break
      }
      case TranscriptKind.TOOL_RESULT: {
        const call = calls.get(e.toolUseId)
        if (call) call.result = e
        else {
          // A result whose call is before the window we hold: shown on its own, as a call we can't name.
          const orphan: ToolCall = { id: e.id, toolUseId: e.toolUseId, tool: 'tool', input: '', result: e, questions: [] }
          if (!run) blocks.push((run = { kind: 'tools', id: e.id, at: ms(e.time), calls: [] }))
          run.calls.push(orphan)
        }
        break
      }
      case TranscriptKind.USER:
        run = undefined
        blocks.push({ kind: 'user', id: e.id, at: ms(e.time), entry: e })
        break
      case TranscriptKind.MESH:
        run = undefined
        blocks.push({ kind: 'mesh', id: e.id, at: ms(e.time), entry: e })
        break
      case TranscriptKind.ASSISTANT:
        run = undefined
        blocks.push({ kind: 'assistant', id: e.id, at: ms(e.time), entry: e })
        break
      case TranscriptKind.COMMAND_OUTPUT:
        run = undefined
        blocks.push({ kind: 'output', id: e.id, at: ms(e.time), entry: e })
        break
      case TranscriptKind.EVENT:
        run = undefined
        blocks.push({ kind: 'event', id: e.id, at: ms(e.time), entry: e })
        break
    }
  }
  return blocks
}

/**
 * A doorbell the host typed for stored messages (`delivery.go` `Doorbell`: "📬 [mesh] task from x (ref t): run `mesh
 * inbox`"), which a card stands for. Other mesh lines (a root's `mesh reset` prompt) announce no message and stay.
 */
const DOORBELL = /^📬 \[mesh\] (\S+ from \S+|\d+ messages) \(ref /
export const isDoorbell = (text: string) => DOORBELL.test(text.trim())

/** A doorbell as a short system line for the chat ("Plan from restocked-at", "3 messages"), never its envelope; undefined for any other mesh line. */
export function doorbellLine(text: string): string | undefined {
  const m = /^📬 \[mesh\] (?:(\S+) from (\S+)|(\d+) messages) \(ref /.exec(text.trim())
  if (!m) return undefined
  return m[1] ? heading(m[1], m[2] ?? '') : tn('{n} messages', '{n} messages', Number(m[3]))
}

/** "Plan from restocked-at": a whole sentence for each kind of message, as each language words it its own way. */
function heading(kind: string, from: string): string {
  switch (kind) {
    case 'task': return t('Task from {from}', { from })
    case 'plan': return t('Plan from {from}', { from })
    case 'question': return t('Question from {from}', { from })
    case 'answer': return t('Answer from {from}', { from })
    case 'done': return t('Done from {from}', { from })
    case 'failed': return t('Failed from {from}', { from })
    case 'info': return t('Info from {from}', { from })
    case 'wait': return t('Wait from {from}', { from })
    case 'notify': return t('Notify from {from}', { from })
    default: return `${kind.charAt(0).toUpperCase()}${kind.slice(1)} from ${from}` // lang:ok: a kind this app doesn't know
  }
}

/** The task the host gives an Operator the user wrote nothing to yet (`setup.go`, `setupHello`): between the two of them, never shown. */
const SETUP_HELLO = 'The user has just opened this chat and written nothing yet.' // lang:ok: matched against the host's text

/** What the chat's timeline shows: the conversation's blocks and, where they were sent, the agent's mesh messages. */
export type Item = Block | { kind: 'message'; id: string; at: number; message: Message } | { kind: 'answer'; id: string; at: number; answer: PermissionAnswer }

/**
 * The conversation with the agent's mesh messages (to it and from it) put in where they were sent, as cards. Once the
 * messages are there (`messages` given), the doorbells that announced them (`isDoorbell`) go: the cards stand for
 * them. Only messages from the window held on are shown (`atStart`: all of them), so loading earlier
 * entries brings the earlier messages in with them; one still waiting on the user (`open`, its id) shows whatever the
 * window, at the top when it is older, so it can always be answered.
 */
export function timeline(blocks: Block[], messages: Message[] | undefined, atStart: boolean, open: ReadonlySet<string> = new Set(), answers: PermissionAnswer[] = []): Item[] {
  if (!messages && answers.length === 0) return blocks
  const from = atStart || blocks.length === 0 ? -Infinity : blocks[0]!.at
  const cards: Item[] = [
    ...(messages ?? [])
      .filter((m) => !m.body.startsWith(SETUP_HELLO))
      .map((m) => ({ kind: 'message' as const, id: `m-${m.id}`, at: ms(m.createdAt), message: m }))
      .filter((c) => c.at >= from || open.has(c.message.id)),
    ...answers.map((a) => ({ kind: 'answer' as const, id: `a-${a.id}`, at: ms(a.at), answer: a })).filter((c) => c.at >= from),
  ].sort((a, b) => a.at - b.at)
  const out: Item[] = []
  let i = 0
  for (const b of blocks) {
    while (i < cards.length && cards[i]!.at < b.at) out.push(cards[i++]!)
    if (!messages || b.kind !== 'mesh' || !isDoorbell(b.entry.text)) out.push(b)
  }
  while (i < cards.length) out.push(cards[i++]!)
  return out
}

/**
 * Whether two blocks show the same: the transcript is read again as the agent works and builds every block anew, so an
 * unchanged one is a new object. A chat block redraws only for a block this says changed (`memo` in the chat view).
 */
export function sameBlock(a: Block, b: Block): boolean {
  if (a === b) return true
  if (a.kind !== b.kind || a.id !== b.id || a.at !== b.at) return false
  if (a.kind === 'tools' && b.kind === 'tools') {
    return a.calls.length === b.calls.length && a.calls.every((c, i) => c.id === b.calls[i]!.id && c.tool === b.calls[i]!.tool && c.input === b.calls[i]!.input && c.result?.id === b.calls[i]!.result?.id && c.result?.text === b.calls[i]!.result?.text && c.result?.isError === b.calls[i]!.result?.isError && c.result?.truncated === b.calls[i]!.result?.truncated)
  }
  if (a.kind === 'asked' && b.kind === 'asked') return a.call.result?.id === b.call.result?.id && a.call.result?.text === b.call.result?.text
  if (a.kind !== 'tools' && a.kind !== 'asked' && b.kind !== 'tools' && b.kind !== 'asked') return a.entry.text === b.entry.text && a.entry.truncated === b.entry.truncated && a.entry.isError === b.entry.isError
  return false
}
