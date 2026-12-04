import { Loader2, Mic, Square, X } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { Button } from '@/components/ui/button'
import { Tip } from '@/components/ui/tooltip'
import { useApp } from '@/context'
import type { HostRuntime } from '@/model'
import { refusal } from '@/models'
import { captureProblem, clock, recordingBusy, startVoice, transcribeVoice, type VoiceTake } from '@/recorder'

/**
 * The composer's mic: click to record a voice message, click again to stop; the host's transcription service turns it into
 * text, which `onText` puts in the composer to edit and send. The audio is sent on and dropped, never kept. A recording
 * (the sidebar's Record button) holds the microphone, so the mic waits for it. It sits at the composer's right, where Send is once
 * there is something to send: `yieldToSend` hides it then, but only while idle, so a message being recorded or written out is never lost
 * (the component stays mounted either way).
 */
export function VoiceButton({ host, disabled, yieldToSend, agentId, runId, language, onText }: {
  host: HostRuntime
  disabled?: boolean
  yieldToSend?: boolean
  /** The chat it dictates to: the host uses that agent's language, else its run's, else its dictation default. */
  agentId?: string
  runId?: string
  /** A language chosen for a chat not started yet (a draft), which has no agent to carry it. */
  language?: string
  onText: (text: string) => void
}) {
  const app = useApp()
  const [phase, setPhase] = useState<'idle' | 'recording' | 'sending'>('idle')
  const [ms, setMs] = useState(0)
  const take = useRef<VoiceTake>(undefined)
  const alive = useRef(true)
  useEffect(() => {
    alive.current = true
    return () => {
      alive.current = false
      take.current?.cancel() // leaving the chat drops a message not yet sent
    }
  }, [])
  useEffect(() => {
    if (phase !== 'recording') return
    const t0 = Date.now()
    const id = setInterval(() => setMs(Date.now() - t0), 250)
    return () => clearInterval(id)
  }, [phase])

  // A second click while the microphone is being opened (the permission prompt) must not open it twice.
  const opening = useRef(false)
  async function begin() {
    if (recordingBusy()) return app.notify('A recording is running: it holds the microphone.', 'error')
    if (opening.current) return
    opening.current = true
    try {
      const t = await startVoice(() => void finish())
      if (!alive.current) return t.cancel() // the chat was left while the prompt was open
      take.current = t
      setMs(0)
      setPhase('recording')
    } catch (e) {
      app.notify(captureProblem(e), 'error')
    } finally {
      opening.current = false
    }
  }

  async function finish() {
    const t = take.current
    if (!t) return
    take.current = undefined
    setPhase('sending')
    try {
      const text = await transcribeVoice(host.client, await t.stop(), { agentId, runId, language })
      if (!alive.current) return
      if (text) onText(text)
      else app.notify('No speech was heard.', 'info')
    } catch (e) {
      app.notify(refusal(e), 'error')
    } finally {
      if (alive.current) setPhase('idle')
    }
  }

  function cancel() {
    take.current?.cancel()
    take.current = undefined
    setPhase('idle')
  }

  if (phase === 'recording') {
    return (
      <span className="flex items-center gap-1" role="status" aria-label="Recording a voice message">
        <Tip side="top" label="Stop and write it out">
          <Button type="button" size="sm" variant="destructive" className="h-8 gap-1.5 px-2 tabular-nums" aria-label="Stop the voice message" onClick={() => void finish()}>
            <Square className="size-3 animate-pulse fill-current" /> {clock(ms)}
          </Button>
        </Tip>
        <Tip side="top" label="Throw it away">
          <Button type="button" size="icon" variant="ghost" className="size-8" aria-label="Cancel the voice message" onClick={cancel}>
            <X />
          </Button>
        </Tip>
      </span>
    )
  }
  if (yieldToSend && phase === 'idle') return null
  return (
    <Tip side="top" label={phase === 'sending' ? 'Writing it out…' : 'Record a voice message'}>
      <Button type="button" size="icon" variant="ghost" className="size-8" aria-label="Record a voice message" disabled={disabled || phase === 'sending'} onClick={() => void begin()}>
        {phase === 'sending' ? <Loader2 className="animate-spin" /> : <Mic />}
      </Button>
    </Tip>
  )
}
