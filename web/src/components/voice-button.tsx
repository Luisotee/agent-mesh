import { ConnectError } from '@connectrpc/connect'
import { Loader2, Mic, RotateCw, Square, X } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { Button } from '@/components/ui/button'
import { Tip } from '@/components/ui/tooltip'
import { useApp } from '@/context'
import { t } from '@/lang'
import type { HostRuntime } from '@/model'
import { refusal } from '@/models'
import { captureProblem, clock, recordingBusy, startVoice, transcribeVoice, type VoiceTake } from '@/recorder'

/**
 * The composer's mic: click to record a voice message, click again to stop; the host's transcription service turns it into
 * text, which `onText` puts in the composer to edit and send. The audio is sent on and dropped; a message that could not be
 * written out stays in memory, never on disk, to be retried or thrown away, and leaving the chat drops it. A recording
 * (the sidebar's Record button) holds the microphone, so the mic waits for it. It sits at the composer's right, beside Send, and
 * is always there, with text in the composer or not.
 */
export function VoiceButton({ host, disabled, agentId, runId, language, draft, onText }: {
  host: HostRuntime
  disabled?: boolean
  /** The chat it dictates to: the host uses that agent's language, else its run's, else its dictation default. */
  agentId?: string
  runId?: string
  /** A language chosen for a chat not started yet (a draft), which has no agent to carry it. */
  language?: string
  onText: (text: string) => void
  /** What the composer holds: a message waiting for a limit to end is not sent by itself once this has changed. */
  draft: string
}) {
  const app = useApp()
  const [phase, setPhase] = useState<'idle' | 'recording' | 'sending' | 'failed'>('idle')
  const [ms, setMs] = useState(0)
  const take = useRef<VoiceTake>(undefined)
  const failed = useRef<{ blob: Blob; name: string }>(undefined)
  // Raised by Cancel: the answer of a call started before it is dropped.
  const sent = useRef(0)
  // Ends the call under way, so the host stops writing out what nobody waits for.
  const abort = useRef<AbortController>(undefined)
  // When the services' limit ends (ms since the epoch), and what the composer held when it was hit.
  const [retry, setRetry] = useState<{ at: number; draft: string }>()
  const drafted = useRef(draft)
  drafted.current = draft
  const again = useRef<() => void>(undefined)
  again.current = () => {
    if (failed.current && retry && drafted.current === retry.draft) void send(failed.current)
    else setRetry(undefined)
  }
  useEffect(() => {
    if (phase !== 'failed' || !retry) return
    const id = setTimeout(() => again.current?.(), Math.max(0, retry.at - Date.now()))
    return () => clearTimeout(id)
  }, [phase, retry])
  const alive = useRef(true)
  useEffect(() => {
    alive.current = true
    return () => {
      alive.current = false
      take.current?.cancel() // leaving the chat drops a message not yet sent
      abort.current?.abort()
    }
  }, [])
  useEffect(() => {
    if (phase !== 'recording' && phase !== 'sending') return
    setMs(0)
    const t0 = Date.now()
    const id = setInterval(() => setMs(Date.now() - t0), 250)
    return () => clearInterval(id)
  }, [phase])

  // A second click while the microphone is being opened (the permission prompt) must not open it twice.
  const opening = useRef(false)
  async function begin() {
    if (recordingBusy()) return app.notify(t('A recording is running: it holds the microphone.'), 'error')
    if (opening.current) return
    opening.current = true
    try {
      const started = await startVoice(() => void finish())
      if (!alive.current) return started.cancel() // the chat was left while the prompt was open
      take.current = started
      failed.current = undefined
      setMs(0)
      setPhase('recording')
    } catch (e) {
      app.notify(captureProblem(e), 'error')
    } finally {
      opening.current = false
    }
  }

  async function finish() {
    const voice = take.current
    if (!voice) return
    take.current = undefined
    setPhase('sending')
    const turn = sent.current
    try {
      const audio = await voice.stop()
      if (turn === sent.current) await send(audio)
    } catch (e) {
      app.notify(refusal(e), 'error')
      if (alive.current) setPhase('idle')
    }
  }

  async function send(audio: { blob: Blob; name: string }) {
    failed.current = undefined
    setRetry(undefined)
    setPhase('sending')
    const turn = sent.current
    const current = () => alive.current && turn === sent.current
    const call = (abort.current = new AbortController())
    try {
      const text = await transcribeVoice(host.client, audio, { agentId, runId, language, signal: call.signal })
      if (!current()) return
      if (text) onText(text)
      else app.notify(t('No speech was heard.'), 'info')
      setPhase('idle')
    } catch (e) {
      if (!current()) return
      app.notify(refusal(e), 'error')
      failed.current = audio
      const limit = Number(ConnectError.from(e).metadata.get('Mesh-Limited-By-Service'))
      if (limit > 0) setRetry({ at: Date.now() + limit * 1000, draft: drafted.current })
      setPhase('failed')
    }
  }

  function cancel() {
    take.current?.cancel()
    take.current = undefined
    failed.current = undefined
    sent.current++
    abort.current?.abort()
    setPhase('idle')
  }

  if (phase === 'recording') {
    return (
      <span className="flex items-center gap-1" role="status" aria-label={t('Recording a voice message')}>
        <Tip side="top" label={t('Stop and write it out')}>
          <Button type="button" size="sm" variant="destructive" className="h-8 gap-1.5 px-2 tabular-nums" aria-label={t('Stop the voice message')} onClick={() => void finish()}>
            <Square className="size-3 animate-pulse fill-current" /> {clock(ms)}
          </Button>
        </Tip>
        <Tip side="top" label={t('Throw it away')}>
          <Button type="button" size="icon" variant="ghost" className="size-8" aria-label={t('Cancel the voice message')} onClick={cancel}>
            <X />
          </Button>
        </Tip>
      </span>
    )
  }
  if (phase === 'sending') {
    return (
      <span className="flex items-center gap-1 text-xs text-muted-foreground tabular-nums" role="status">
        <Loader2 className="size-4 animate-spin" /> {ms >= 10_000 ? t('Still working: a speech model on your computer can take a minute.') : t('Transcribing…')} {ms >= 3000 && clock(ms)}
        <Button type="button" size="icon" variant="ghost" className="size-8" aria-label={t('Stop writing it out')} onClick={cancel}>
          <X />
        </Button>
      </span>
    )
  }
  if (phase === 'failed') {
    return (
      <span className="flex items-center gap-1">
        <Button type="button" size="sm" variant="outline" className="h-8 gap-1.5 px-2" disabled={disabled} onClick={() => failed.current && void send(failed.current)}>
          <RotateCw className="size-3" /> {t('Retry')}
        </Button>
        {retry && <span className="text-xs text-muted-foreground" role="status">{t('Sends again at {time}', { time: new Date(retry.at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) })}</span>}
        <Button type="button" size="icon" variant="ghost" className="size-8" aria-label={t('Throw the voice message away')} onClick={cancel}>
          <X />
        </Button>
      </span>
    )
  }
  return (
    <Tip side="top" label={t('Record a voice message')}>
      <Button type="button" size="icon" variant="ghost" className="size-8" aria-label={t('Record a voice message')} disabled={disabled} onClick={() => void begin()}>
        <Mic />
      </Button>
    </Tip>
  )
}
