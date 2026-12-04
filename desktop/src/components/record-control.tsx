import { AudioLines, FileAudio, Loader2 } from 'lucide-react'
import { useEffect, useRef, useState, useSyncExternalStore } from 'react'
import { discardRecording, finishRecording, listRecordings } from '@/actions'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Popover } from '@/components/ui/popover'
import { Tip } from '@/components/ui/tooltip'
import { useApp, useSelectedHost } from '@/context'
import { RecordingState, type Recording } from '@/gen/agentmesh/v1/voice_pb'
import { refusal } from '@/models'
import { captureProblem, clock, importAudio, recordingSnapshot, startMeeting, stopMeeting, subscribeRecording } from '@/recorder'
import type { SystemAudio } from '../../shared/api'

const STILL_MS = 25 * 60_000

/**
 * The Record button, in the sidebar's foot: a recording of a meeting, an interview or a note. It is a pill that says "Record"
 * beside a waveform (an icon alone in the folded sidebar). While it runs the button is a red pill with a pulsing dot and the time
 * (click to stop); the host transcribes as it goes, and a finished recording opens an agent on the transcript.
 * The popover starts one (with an optional title as a hint) and lists the host's unfinished or failed recordings.
 */
export function RecordControl({ compact }: { compact?: boolean }) {
  const app = useApp()
  const host = useSelectedHost()
  const snap = useSyncExternalStore(subscribeRecording, recordingSnapshot)
  const [now, setNow] = useState(Date.now())
  const [title, setTitle] = useState('')
  // How this computer's own audio can be recorded (main knows: Windows, macOS 14.2+, Linux with pactl); nothing until it answers.
  const [sys, setSys] = useState<SystemAudio>({ method: 'none' })
  const [system, setSystem] = useState(true)
  const [importing, setImporting] = useState<{ sent: number; total: number }>()
  const fileInput = useRef<HTMLInputElement>(null)
  const [busy, setBusy] = useState(false)
  const [open, setOpen] = useState(false)
  const [rows, setRows] = useState<Recording[]>([])
  const running = snap.phase === 'recording'
  useEffect(() => {
    if (!running) return
    const id = setInterval(() => setNow(Date.now()), 500)
    return () => clearInterval(id)
  }, [running])
  useEffect(() => {
    void app.api.recorder.systemAudio().then(setSys, () => {})
  }, [app.api.recorder])
  useEffect(() => {
    if (!open || !host) return
    let live = true
    // One still being captured (by this or another device) changes every few minutes: only one still for longer than a segment and its retries is unfinished.
    const still = (r: Recording) => r.state !== RecordingState.RECORDING || !r.updatedAt || Date.now() - Number(r.updatedAt.seconds) * 1000 > STILL_MS
    void listRecordings(host.client).then((r) => live && setRows(r.recordings.filter(still)), () => {})
    return () => { live = false }
  }, [open, host, busy])

  const fail = (e: unknown) => app.notify(refusal(e), 'error')

  async function start() {
    if (!host || busy) return
    setBusy(true)
    try {
      const r = await startMeeting({ client: host.client, hostId: host.info.id, api: app.api.recorder, title, system: system && sys.method !== 'none', systemAudio: sys })
      setTitle('')
      setOpen(false)
      if (r.warning) app.notify(r.warning, 'info')
    } catch (e) {
      app.notify(e instanceof DOMException ? captureProblem(e) : refusal(e), 'error')
    } finally {
      setBusy(false)
    }
  }

  async function stop() {
    try {
      const r = await stopMeeting()
      if (!r) return
      app.notify(
        r.failed > 0
          ? `Recording sent, but ${r.failed} part${r.failed === 1 ? '' : 's'} could not be: the transcript has a gap there${r.error ? ` (${r.error})` : ''}. An agent opens on it shortly.`
          : 'Recording sent. An agent opens on its transcript shortly.',
        r.failed > 0 ? 'error' : 'info',
      )
    } catch (e) {
      fail(e)
    }
  }

  async function importFile(file: File) {
    if (!host || importing) return
    setImporting({ sent: 0, total: file.size })
    try {
      await importAudio(host.client, file, title || file.name.replace(/\.[^.]+$/, ''), (sent, total) => setImporting({ sent, total }))
      setTitle('')
      setOpen(false)
      app.notify('Audio file sent. An agent opens on its transcript shortly.', 'info')
    } catch (e) {
      fail(e)
    } finally {
      setImporting(undefined)
    }
  }

  if (snap.phase === 'recording' || snap.phase === 'finishing') {
    const finishing = snap.phase === 'finishing'
    return (
      <Tip side="top" label={finishing ? 'Sending the last of it…' : 'Stop the recording'}>
        <Button type="button" size="sm" variant="destructive" className="h-8 gap-1.5 rounded-full px-3 tabular-nums" aria-label="Stop the recording" disabled={finishing} onClick={() => void stop()}>
          {finishing ? <Loader2 className="animate-spin" /> : <span aria-hidden className="size-2 shrink-0 animate-pulse rounded-full bg-current motion-reduce:animate-none" />}
          {!compact && (finishing ? 'Sending' : clock(now - snap.startedAt))}
          {!compact && snap.pending > 0 && !finishing && <span className="text-xs opacity-80">· {snap.pending} sending</span>}
        </Button>
      </Tip>
    )
  }

  return (
    <Popover
      side="top"
      onOpenChange={setOpen}
      className="w-80"
      trigger={
        <Button type="button" size={compact ? 'icon' : 'sm'} variant={compact ? 'ghost' : 'outline'} className={compact ? undefined : 'h-8 gap-1.5 rounded-full px-3'} aria-label="Record a meeting or a note" disabled={!host || snap.phase === 'starting'}>
          {snap.phase === 'starting' ? <Loader2 className="animate-spin" /> : <AudioLines />}
          {!compact && 'Record'}
        </Button>
      }
    >
      <form
        className="flex flex-col gap-2"
        onSubmit={(e) => {
          e.preventDefault()
          void start()
        }}
      >
        <p className="text-xs text-muted-foreground">Record a meeting, an interview or a note. An agent reads the transcript afterwards; the audio is deleted once it is transcribed.</p>
        <Input aria-label="Title (optional)" placeholder="Title (optional hint: what it is about)" value={title} onChange={(e) => setTitle(e.target.value)} maxLength={120} />
        {sys.method !== 'none' ? (
          <label className="flex items-center gap-2 text-xs">
            <input type="checkbox" checked={system} onChange={(e) => setSystem(e.target.checked)} /> Also record this computer's audio (the other side of a call)
          </label>
        ) : (
          sys.reason && <p className="text-xs text-muted-foreground">{sys.reason}</p>
        )}
        <Button type="submit" size="sm" disabled={busy || !!importing}>
          <AudioLines /> {busy ? 'Starting…' : 'Start recording'}
        </Button>
        <input
          ref={fileInput}
          type="file"
          hidden
          accept="audio/*,.m4a,.mp3,.wav,.flac,.ogg,.opus,.webm,.mp4"
          onChange={(e) => {
            const f = e.target.files?.[0]
            e.target.value = ''
            if (f) void importFile(f)
          }}
        />
        <Button type="button" size="sm" variant="outline" disabled={busy || !!importing} aria-label="Import an audio file" onClick={() => fileInput.current?.click()}>
          {importing ? <Loader2 className="animate-spin" /> : <FileAudio />}
          {importing ? `Sending ${Math.round((importing.sent / importing.total) * 100)}%` : 'Import an audio file'}
        </Button>
        {rows.length > 0 && (
          <ul aria-label="Unfinished recordings" className="flex flex-col gap-1 border-t pt-2">
            {rows.map((r) => (
              <li key={r.id} className="flex items-start gap-1 text-xs">
                {/* The reason a recording failed is shown whole: wrapped, never cut to a line. */}
                <span className="min-w-0 flex-1 break-words">
                  {r.title || 'Untitled'} <span className={r.state === RecordingState.FAILED ? 'text-destructive' : 'text-muted-foreground'}>· {stateWord(r)}</span>
                </span>
                {r.state !== RecordingState.TRANSCRIBING && (
                  <Button type="button" size="sm" variant="outline" className="h-6 px-2" onClick={() => host && void finishRecording(host.client, r.id).then(() => setRows((l) => l.filter((x) => x.id !== r.id)), fail)}>
                    {r.state === RecordingState.FAILED ? 'Retry' : 'Finish'}
                  </Button>
                )}
                <Button type="button" size="sm" variant="ghost" className="h-6 px-2" onClick={() => host && void discardRecording(host.client, r.id).then(() => setRows((l) => l.filter((x) => x.id !== r.id)), fail)}>
                  Discard
                </Button>
              </li>
            ))}
          </ul>
        )}
      </form>
    </Popover>
  )
}

function stateWord(r: Recording): string {
  switch (r.state) {
    case RecordingState.FAILED:
      return r.error || 'failed'
    case RecordingState.TRANSCRIBING:
      return 'transcribing'
    default:
      return `${r.segments} part${r.segments === 1 ? '' : 's'}, not finished`
  }
}
