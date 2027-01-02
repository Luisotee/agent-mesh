import { ArrowUp, Clock, Paperclip, Square, Zap } from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { addAttachment, getAgentProgress, interruptAgent, promptAgent, withdrawPrompt } from '@/actions'
import { contextMeter, contextTone, markPct, sizeText } from '@/agent-work'
import { attachName, attachProblem, attachRef, fetchThumb, imagesUnsupported, isImagePath, keepThumb, pastedFiles, shownName, splitImages, thumbnail, thumbs } from '@/attachments'
import { invoked, opensDialog } from '@/composer-commands'
import { useComposerAssist } from '@/components/composer-assist'
import { giveBack, resume, stopped } from '@/components/hand-over'
import { ConfirmDialog } from '@/components/ui/confirm'
import { MarkdownField } from '@/components/ui/markdown-field'
import { Tip } from '@/components/ui/tooltip'
import { VoiceButton } from '@/components/voice-button'
import { useApp, useAppState, useHostState } from '@/context'
import { asksUser, isLead } from '@/derive'
import { AgentPhase, AgentRole, AgentState, type Agent } from '@/gen/agentmesh/v1/types_pb'
import { isMac, matches, parseChord } from '@/keys'
import { loadDraft, saveDraft } from '@/layout'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { usePolled } from '@/polled'
import { chatKeys, sendNowEffect, sendNowKinds } from '@/prefs'
import { promptsFor } from '@/prompts'
import { addPrompt, dropPrompt } from '@/store'
import { Attached } from '../parts/attached'
import { AgentChips, RunRules, useFit } from '../parts/chips'
import { Action, IconButton } from '../parts/bits'
import { Ring } from '../shell/limits'
import { say, type Dropper } from './state'
import { waitWords } from '../words'
import { RewindWhat } from '@/gen/agentmesh/v1/chat_pb'
import { t, tr } from '@/lang'

/** How full the agent's context is: a ring with its percentage beside it. */
function ContextRing({ host, agent, active }: { host: HostRuntime; agent: Agent; active: boolean }) {
  const { value: p } = usePolled(async () => getAgentProgress(host.client, agent.id), `${host.info.id}/${agent.id}/ring`, 30_000, active && !agent.archived, String(agent.state))
  const ctx = p?.supported ? contextMeter(p.contextTokens, p.contextWindow) : undefined
  if (!p || !ctx) return null
  const window = Number(p.contextWindow)
  const marks = p.marks.map((m) => ({ ...m, tokens: Number(m.tokens) })).filter((m) => markPct(m.tokens, window) !== undefined)
  const tone = contextTone(Number(p.contextTokens), window, marks.map((m) => m.tokens))
  return (
    <Tip side="top" label={<span className="flex max-w-64 flex-col gap-0.5"><span>{t('Context: {text}', { text: ctx.text })}</span>{marks.map((m) => <span key={m.setting} className="text-muted-foreground">{t('{label} at {size}', { label: tr(m.label), size: sizeText(m.tokens) })}</span>)}</span>}>
      <span role="meter" tabIndex={0} aria-label={t("Context used")} aria-valuemin={0} aria-valuemax={100} aria-valuenow={ctx.pct} aria-valuetext={ctx.text} className={cn('flex shrink-0 items-center gap-1.5 rounded-lg px-1 text-[12.5px] tabular-nums outline-none focus-visible:ring-2 focus-visible:ring-ring', tone === 'over' ? 'text-destructive' : tone === 'warn' ? 'text-needtx' : 'text-muted-foreground')}>
        <Ring percent={ctx.pct} size={18} width={2.5} />
        {ctx.pct}%
      </span>
    </Tip>
  )
}

function messageWhom(agent: Agent, operator: boolean): string {
  if (operator) return t('Message the operator')
  if (isLead(agent) && !agent.plain) return t('Message the lead')
  if (agent.role === AgentRole.ROOT && agent.plain) return t('Message this agent')
  switch (agent.role) {
    case AgentRole.REVIEWER: return t('Message this reviewer')
    case AgentRole.ASKER: return t('Message this asker')
    case AgentRole.RESEARCHER: return t('Message this researcher')
    default: return agent.phase === AgentPhase.PLANNING ? t('Message this planner') : t('Message this builder')
  }
}

/** Types into the agent's own process: its text, files and dictation, and what it runs on. */
export function Composer({ host, agentId, readOnly, onSent, openTerminal, active, dropper, onSending, onHold }: { host: HostRuntime; agentId: string; readOnly: boolean; onSent: () => void; openTerminal: () => void; active: boolean; dropper: React.RefObject<Dropper | null>; onSending: (body: string, queuedAtOnce: boolean) => void; onHold: (body: string) => void }) {
  const app = useApp()
  const agent = useHostState(host, (s) => s.agents[agentId])
  // The app follows its first host's keys, as for the shortcuts (Settings edits them there).
  const first = useAppState((s) => s.hosts[0]) ?? host
  const settings = useHostState(first, (s) => s.settings)
  const keys = useMemo(() => chatKeys(settings), [settings])
  // Which CLIs send now is the agent's own host's list (the keys above follow the app's first host: they are the app's).
  const ownSettings = useHostState(host, (s) => s.settings)
  const sendNowFor = useMemo(() => sendNowKinds(ownSettings), [ownSettings])
  const fill = useAppState((s) => s.composerFill)
  // What was being written to this agent, kept on this device until it is sent.
  const [text, setTextNow] = useState(() => loadDraft(host.info.id, agentId))
  const setText = useCallback(
    (next: string | ((cur: string) => string)) =>
      setTextNow((cur) => {
        const v = typeof next === 'function' ? next(cur) : next
        saveDraft(host.info.id, agentId, v)
        return v
      }),
    [host, agentId],
  )
  useEffect(() => setTextNow(loadDraft(host.info.id, agentId)), [host, agentId])
  // The attachments are this agent's: another agent shown here starts with none, and an upload that ends after the switch
  // is dropped (`forAgent`).
  const forAgent = useRef(0)
  useEffect(() => {
    // A new generation for each agent shown (even one shown again): what began under an earlier one is dropped.
    forAgent.current++
    setImages([])
    // Unmounted (the tab closed) is leaving the agent too.
    return () => {
      forAgent.current++
    }
  }, [host, agentId])
  const [busy, setBusy] = useState(false)
  const [stopping, setStopping] = useState(false)
  /** What came of a Stop that did not stop it; gone once the agent's state shows it has. */
  const [unstopped, setUnstopped] = useState('')
  // Refs, not state: a second key press before the first's re-render must see the call in flight.
  const stopRef = useRef(false)
  const recallRef = useRef(false)
  const [error, setError] = useState('')
  // The files going with the next prompt: stored on the host as they are added, named in the prompt when it is sent.
  const [images, setImages] = useState<{ key: string; name: string; size?: number; url: string; path?: string }[]>([])
  const fileInput = useRef<HTMLInputElement>(null)
  // When the interrupt key last went in at an idle agent: a second one soon after opens going back (Esc Esc).
  const lastEsc = useRef(0)
  // A queued prompt taken back to edit lands here.
  useEffect(() => {
    if (fill && fill.agentId === agentId) {
      // Never over what is being written: the taken-back prompt goes after it.
      setText((cur) => (cur.trim() ? `${cur.replace(/\s+$/, '')}\n\n${fill.text}` : fill.text))
      const back = fill.images ?? []
      if (back.length > 0) {
        const added = back.map((p) => ({ key: `back-${p}-${Math.random()}`, name: shownName(p), url: thumbs.get(p) ?? '', path: p }))
        setImages((cur) => [...cur, ...added])
        for (const item of added) {
          if (!item.url && isImagePath(item.path)) {
            void fetchThumb(host.client, agentId, item.path).then((url) => {
              if (!url) return
              setImages((cur) => cur.map((i) => (i.key === item.key ? { ...i, url } : i)))
            })
          }
        }
      }
      app.store.setState({ composerFill: undefined })
    }
  }, [fill, agentId, app, setText])
  const hasQueue = useHostState(host, (s) => (s.prompts[agentId]?.length ?? 0) > 0)
  // A card in the conversation answers a prompt here; only one the host doesn't hold (a CLI dialog) is answered in the terminal.
  // Its run was handed to another run's lead: it comes back by giving the run back.
  const run = useHostState(host, (s) => (agent && isLead(agent) ? s.runs[agent.runId] : undefined))
  const replacedBy = useHostState(host, (s) => (run?.leadId ? s.agents[run.leadId] : undefined))
  const cardShown = useHostState(host, (s) => promptsFor(s.permissions, agentId).length > 0)
  // A stopped lead that asked the user something takes the answer, which brings it back.
  const asked = useHostState(host, (s) => s.waitingAll.some((w) => w.agentId === agentId && asksUser(w.message)))
  const fieldRef = useRef<HTMLTextAreaElement>(null)
  // A command that ends the CLI's process asks first: the text waits here for the answer.
  const [confirming, setConfirming] = useState('')
  const [confirmingNow, setConfirmingNow] = useState(false)
  const assist = useComposerAssist({
    host, agentId, kind: agent?.kind ?? '', state: agent?.state, text, setText, field: fieldRef,
    disabled: readOnly || !agent || agent.state === AgentState.EXITED || agent.state === AgentState.RETIRED || (!agent.terminalId && agent.adoptedPid === 0 && agent.state !== AgentState.IDLE),
  })
  if (!agent) return null
  // A session the user adopted has no terminal of the daemon's: it is live while its process is (`adoptedPid`), and the
  // host takes a prompt through its inbox socket, not by typing into a terminal.
  const adopted = agent.adoptedPid > 0
  // An idle agent with no terminal sleeps since the computer restarted: a message wakes it.
  const gone = agent.state === AgentState.EXITED || agent.state === AgentState.RETIRED || (!agent.terminalId && !adopted && agent.state !== AgentState.IDLE)
  const atPrompt = agent.state === AgentState.NEEDS_INPUT
  // Quiet for a while, a working agent shows as unknown: it may still be at work, so Stop stays.
  const working = agent.state === AgentState.WORKING || agent.state === AgentState.UNKNOWN || atPrompt
  // Every CLI: whether a turn can be ended is the host's to say, and its refusal shows under the box. A session the user
  // adopted has no terminal of the daemon's to stop it in.
  const canStop = !adopted && !!agent.terminalId
  // Send now: ahead of a running turn, for the CLIs the host can do it for (all but Copilot); never at a prompt the agent waits at.
  const canSendNow = working && !atPrompt && agent.kind !== 'copilot' && !adopted
  // For the CLIs the host lists (`app.send_now`) Enter sends now and Ctrl+Enter queues; for the others it is the other way round.
  const nowFirst = canSendNow && sendNowFor.includes(agent.kind)
  useEffect(() => void (working || setUnstopped('')), [working])
  // lang:ok: key names
  const mod = isMac ? 'Cmd' : 'Ctrl'
  const noImages = imagesUnsupported(agent.kind)
  const uploading = images.some((i) => !i.path)
  // One that waits for room takes a message into its queue.
  const waits = agent.waits && waitWords(agent.waits)
  const why = readOnly
    ? t('This device is read-only: it can read the conversation, not type into the agent.')
    : gone && !waits && !(asked && !replacedBy)
      ? replacedBy ? t('{name} leads its run now.', { name: replacedBy.name }) : t('The agent has stopped: resume it to go on where it was.')
      : ''
  /** Stores each file on the host (so an agent on another machine can read it), with a thumbnail of an image kept here. */
  async function attach(files: File[]) {
    if (noImages || why) return
    // The agent these files were added to: the loop stops when another is shown, so none lands in its strip or goes
    // up under the wrong agent's folder.
    const owner = forAgent.current
    for (const f of files) {
      if (forAgent.current !== owner) return
      const problem = attachProblem(f)
      if (problem) {
        setError(problem)
        continue
      }
      const key = `${f.name}-${f.size}-${Math.random()}`
      const stored = attachName(f)
      // Only an image has a thumbnail to read.
      const url = isImagePath(stored) ? await thumbnail(f) : ''
      if (forAgent.current !== owner) return
      setImages((cur) => [...cur, { key, name: f.name || stored, size: f.size, url }])
      try {
        const bytes = new Uint8Array(await f.arrayBuffer())
        if (forAgent.current !== owner) return
        const res = await addAttachment(host.client, agentId, stored, bytes)
        if (url) keepThumb(res.path, url)
        if (forAgent.current !== owner) return
        setImages((cur) => cur.map((i) => (i.key === key ? { ...i, path: res.path } : i)))
      } catch (e) {
        if (forAgent.current !== owner) return
        setImages((cur) => cur.filter((i) => i.key !== key))
        setError(say(e))
      }
    }
  }
  // The whole chat takes a dropped file, not only this form (`ChatView`'s zone asks this).
  useEffect(() => {
    dropper.current = { allowed: !noImages && !why, attach: (files) => void attach(files) }
  })
  /**
   * Sends the box, or `confirmedText`: the command the user was asked about (the box may have changed since; it has no images).
   * `now` sends it ahead of the agent's turn instead of queueing it (the host queues it itself where it can't send it now).
   * `byEnter`: the default send (Enter, the Send button), which still queues a `/command`: those are for the agent's idle prompt.
   */
  async function send(confirmedText?: string, now = false, byEnter = false) {
    const typed = confirmedText ?? text.trim()
    if (byEnter && typed.startsWith('/')) now = false
    const sent = confirmedText === undefined ? images.filter((i) => i.path) : []
    const refs = sent.map((i) => attachRef(i.path!))
    const body = [...refs, typed].filter(Boolean).join('\n')
    if (!body || busy || uploading) return
    setBusy(true)
    setError('')
    try {
      // `/exit` and the like end the session: ask first. The list may not be here yet (the first probe is slow): wait for it, so the question is never skipped.
      let known = assist.commands
      if (body.startsWith('/') && known.length === 0) known = await assist.load(true)
      // `/resume` and the pickers open a dialog the chat can't show.
      const cmd = invoked(body, known)
      // With no list (the host can't say, or it failed) or one that lacks it, the question is still asked for the commands the CLIs have that end the session.
      const unlisted = (known.length === 0 || !cmd) && /^\/(exit|quit|q|logout)(\s|$)/i.test(body)
      if ((cmd?.command.danger || unlisted) && confirmedText === undefined) {
        setConfirming(body)
        setConfirmingNow(now)
        setBusy(false)
        return
      }
      // No connection: the prompt waits in the chat (shown as held) and goes in order when it is back. A `/command` is
      // not held: it depends on the agent's state now.
      if (host.store.getState().conn.kind !== 'ready' && !body.startsWith('/')) onHold(body)
      else {
        const res = await promptAgent(host.client, agentId, body, now)
        const dialog = !res.queued && !!cmd && opensDialog(cmd.command, cmd.args)
        // A queued prompt shows in the queue and a command that opens a dialog in the terminal: no bubble for either.
        onSending(body, !!res.queued || dialog)
        if (res.queued) host.store.setState(addPrompt(res.queued))
        // Typed at once, a dialog is on the terminal's screen now: take the user there (an adopted session has no
        // terminal of the daemon's to show).
        else if (dialog && !adopted) openTerminal()
      }
      // What was sent goes; text written while it was in flight stays. The saved draft too, directly: a composer
      // unmounted meanwhile (another tab opened) runs no updater.
      const left = (cur: string) => {
        const now = cur.trimStart()
        return now.startsWith(typed) ? now.slice(typed.length).trimStart() : cur
      }
      saveDraft(host.info.id, agentId, left(loadDraft(host.info.id, agentId)))
      setText(left)
      // Only the files sent go: one added while the prompt was in flight stays for the next.
      const gone = new Set(sent.map((i) => i.key))
      setImages((cur) => cur.filter((i) => !gone.has(i.key)))
      onSent()
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  async function stop() {
    // One at a time: a second Esc at an agent that already stopped would open its CLI's rewind menu.
    if (stopRef.current) return
    stopRef.current = true
    setStopping(true)
    setUnstopped('')
    try {
      const res = await interruptAgent(host.client, agentId)
      if (!res.stopped) setUnstopped(t('Esc is sent, but it hasn’t stopped yet: see its terminal.'))
    } catch (e) {
      setUnstopped(t('Not stopped: {error}', { error: say(e) }))
    } finally {
      stopRef.current = false
      setStopping(false)
    }
  }
  /** Up in an empty box takes back the newest queued prompt to edit, as Claude Code's Up arrow does. */
  async function recall() {
    if (recallRef.current) return
    recallRef.current = true
    setError('')
    try {
      const res = await withdrawPrompt(host.client, agentId)
      const p = res.prompt
      if (p) {
        host.store.setState(dropPrompt(agentId, p.id))
        // Never over what was typed while the call was out.
        setText((cur) => (cur.trim() ? `${cur.replace(/\s+$/, '')}\n\n${p.text}` : p.text))
      }
    } catch (e) {
      setError(say(e))
    } finally {
      recallRef.current = false
    }
  }
  const operator = run?.setup === true
  const messageLabel = messageWhom(agent, operator)
  const ready = !!text.trim() || images.some((i) => i.path)
  const enter = canSendNow
    ? nowFirst
      ? t('Enter sends now, {mod}+Enter waits for its turn', { mod })
      : t('Sent when its turn ends, {mod}+Enter sends now', { mod })
    : working
      ? t('Sent when its turn ends')
      : t('Enter sends')
  const chips = useFit()
  return (
    <form
      aria-label={t("Message")}
      className="mx-auto flex w-full max-w-[836px] shrink-0 flex-col gap-2 px-3 pb-3 md:px-7 md:pb-5"
      onSubmit={(e) => {
        e.preventDefault()
        void send(undefined, nowFirst, true)
      }}
    >
      {atPrompt && !why && !cardShown && !adopted && (
        <p role="status" className="flex items-center gap-2 text-sm text-needtx">
          <span className="flex-1">{t('It waits at a prompt in its terminal. What you send now waits too.')}</span>
          <Action onClick={openTerminal}>{t('Open terminal')}</Action>
        </p>
      )}
      <div className={cn('flex flex-col rounded-[22px] border-[1.5px] border-input bg-card transition-colors md:rounded-[14px]', !why && 'focus-within:border-muted-foreground/60')}>
        <Attached files={images.map((i) => ({ ...i, pending: !i.path }))} onRemove={(key) => setImages((cur) => cur.filter((x) => x.key !== key))} />
        <MarkdownField
          aria-label={messageLabel}
          data-composer=""
          className="min-h-11 shrink-0 rounded-none border-0 bg-transparent px-4 pt-3 pb-2 text-[15px] leading-[22px] shadow-none placeholder:text-muted-foreground focus-visible:ring-0"
          value={text}
          disabled={!!why}
          ref={fieldRef}
          enterKeyHint="send"
          {...assist.field}
          title={assist.suggestion ? t('Tab takes the suggestion, Esc drops it') : undefined}
          placeholder={assist.suggestion || (why ? '' : messageLabel)}
          onValueChange={setText}
          onSend={() => void send(undefined, nowFirst, true)}
          onSendNow={canSendNow ? () => void send(undefined, !nowFirst) : undefined}
          onPaste={(e) => {
            const files = pastedFiles(e.clipboardData)
            if (files.length === 0 || noImages) return
            e.preventDefault()
            void attach(files)
          }}
          onKeyDown={(e) => {
            if (e.nativeEvent.isComposing) return
            if (assist.onKeyDown(e)) return
            const interrupt = parseChord(keys.interrupt)
            if (interrupt && working && canStop && matches(e.nativeEvent, interrupt)) {
              e.preventDefault()
              if (!e.repeat) void stop() // a held key fires once
              return
            }
            // At an idle agent with nothing written, the interrupt key twice opens going back, as Esc Esc does in Claude Code.
            if (interrupt && agent.state === AgentState.IDLE && !text && !adopted && matches(e.nativeEvent, interrupt) && !e.repeat) {
              const now = Date.now()
              if (now - lastEsc.current < 600) {
                e.preventDefault()
                lastEsc.current = 0
                app.setGoBack({ hostId: host.info.id, agentId, entry: '', what: RewindWhat.CONVERSATION, keyboard: true })
              } else lastEsc.current = now
              return
            }
            const back = parseChord(keys.recall)
            if (back && !text && hasQueue && matches(e.nativeEvent, back)) {
              e.preventDefault()
              if (!e.repeat) void recall()
            }
          }}
        />
        <input
          ref={fileInput}
          type="file"
          multiple
          hidden
          onChange={(e) => {
            const files = [...(e.target.files ?? [])]
            e.target.value = ''
            void attach(files)
          }}
        />
        <div role="toolbar" aria-label={t("Message tools")} className="flex items-center gap-0.5 p-2 pt-0">
          <div ref={chips} className="group/chips flex min-w-0 flex-1 items-center gap-0.5 overflow-x-auto [scrollbar-width:none]">
            <AgentChips host={host} agent={agent} disabled={readOnly || gone || adopted} />
            {run && !agent.plain && !operator && <RunRules host={host} runId={run.id} disabled={readOnly || gone} />}
          </div>
          <ContextRing host={host} agent={agent} active={active} />
          <VoiceButton key={agent.id} draft={text} host={host} agentId={agent.id} runId={agent.runId} disabled={!!why} onText={(t) => setText((cur) => (cur && !/\s$/.test(cur) ? `${cur} ${t}` : cur + t))} />
          <IconButton icon={Paperclip} className="max-md:w-10" label={noImages || t('Attach files')} disabled={!!why || !!noImages} onClick={() => fileInput.current?.click()} />
          {working && canStop && !why && !ready ? (
            <button type="button" disabled={stopping} aria-label={t("Stop")} title={keys.interrupt ? t('Stop its turn ({key})', { key: keys.interrupt }) : t('Stop its turn')} onClick={() => void stop()} className="ml-1 grid size-9 shrink-0 cursor-pointer place-items-center rounded-full bg-soft transition-[background-color,scale] hover:bg-hover active:scale-95 disabled:opacity-50 coarse:size-11">
              <Square aria-hidden className="size-3.5 fill-current" />
            </button>
          ) : (
            <button type="submit" disabled={!!why || busy || uploading || !ready} aria-label={working && !nowFirst ? t('Send when its turn ends') : t('Send')} title={enter} className="ml-1 grid size-9 shrink-0 cursor-pointer place-items-center rounded-full bg-tone text-ink md:rounded-[11px] md:bg-primary md:text-primary-foreground transition-[filter,scale] duration-150 hover:brightness-105 active:scale-95 disabled:cursor-default disabled:bg-soft disabled:text-muted-foreground disabled:active:scale-100 coarse:size-11">
              {working && !nowFirst ? <Clock aria-hidden className="size-[18px]" /> : <ArrowUp aria-hidden className="size-[18px]" strokeWidth={2.4} />}
            </button>
          )}
        </div>
      </div>
      {canSendNow && ready && !why && (
        <button type="button" disabled={busy || uploading} title={nowFirst ? undefined : sendNowEffect(agent.kind)} onClick={() => void send(undefined, !nowFirst)} className="flex h-8 cursor-pointer items-center gap-1.5 self-end rounded-lg px-2 text-[13px] text-muted-foreground hover:text-foreground disabled:opacity-50 coarse:h-11">
          {nowFirst ? <Clock aria-hidden className="size-3.5" /> : <Zap aria-hidden className="size-3.5" />} {nowFirst ? t('Send when its turn ends') : t('Send now')}
        </button>
      )}
      {assist.popup}
      <ConfirmDialog
        open={!!confirming}
        onOpenChange={(o) => !o && setConfirming('')}
        title={t("Send this command?")}
        description={t('{command} ends or signs out of its session. Its terminal closes; you can resume it.', { command: confirming.split(/\s/)[0]! })}
        action={t('Send')}
        run={async () => {
          await send(confirming, confirmingNow)
        }}
      />
      {why && (
        <div className="flex items-center justify-between gap-2">
          <p className="text-sm text-muted-foreground">{why}</p>
          {!readOnly && replacedBy && run && <Action disabled={busy} onClick={() => { setBusy(true); void giveBack(app, host, run).finally(() => setBusy(false)) }}>{t('Take it back')}</Action>}
          {!readOnly && !replacedBy && stopped(agent) && <Action disabled={busy} onClick={() => { setBusy(true); void resume(app, host.info.id, agent).finally(() => setBusy(false)) }}>{t('Resume')}</Action>}
        </div>
      )}
      {!why && waits && <p role="status" className="text-sm text-muted-foreground">{t('Waiting for room to start it again. {why} {numbers}', { why: waits[0], numbers: waits[1] }).trimEnd()}</p>}
      {unstopped && <p role="alert" className="text-sm text-needtx">{unstopped}</p>}
      {error && <p role="alert" className="text-sm text-destructive">{t('Not sent: {error}', { error })}</p>}
    </form>
  )
}
