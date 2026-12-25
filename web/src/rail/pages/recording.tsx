import { AudioLines, Loader2, Mic, Square, Upload } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { discardRecording, finishRecording, listProjects, listRecordings, nameRecordingSpeakers, reopenRecording } from '@/actions'
import { Markdown } from '@/components/markdown'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { useApp, useAppState, useHostState } from '@/context'
import { RecordingState, type Recording } from '@/gen/agentmesh/v1/voice_pb'
import type { HostRuntime } from '@/model'
import { jsonOf } from '@/prefs'
import { refusal } from '@/models'
import { captureProblem, importAudio, recordingStream, startMeeting } from '@/recorder'
import { groupsOf } from '@/sidebar'
import { ask } from '../ask'
import { GROUPS } from '../lists'
import { Elapsed, stopRecording, useRecorder } from '../recording'
import { go } from '../router'
import { openForm } from './form'
import { ago, Blank, Btn, Column, Group, More, Page, Problem, Row, RowsSkeleton, Section, Tag, useAct, usePageHost, useRead, useReadOnly, useUnreached } from './kit'
import { t } from '@/lang'

/** A part is sent every ten minutes: one that says nothing for much longer is not being recorded any more. */
const STILL_MS = 25 * 60_000

export function RecordingPage() {
  const host = usePageHost()
  return <Page id="recording" hosts><Body key={host.info.id} host={host} /></Page>
}

function Body({ host }: { host: HostRuntime }) {
  const unreached = useUnreached(host)
  const locked = useReadOnly(host)
  const snap = useRecorder()
  // A running recording can be stopped from here whatever the picked computer is doing.
  if (unreached && snap.phase === 'idle') return <>{unreached}</>
  if (locked) return <Blank icon={AudioLines}>{t('This browser may only look at the computer')}</Blank>
  return (
    <Column>
      <Recorder host={host} />
      <Recordings host={host} />
    </Column>
  )
}

/** What starts a recording, or the one that runs. */
function Recorder({ host }: { host: HostRuntime }) {
  const app = useApp()
  const snap = useRecorder()
  const to = useAppState((s) => s.hosts.find((h) => h.info.id === snap.hostId))
  const [title, setTitle] = useState('')
  const [sending, setSending] = useState<number>()
  const file = useRef<HTMLInputElement>(null)
  const fail = (e: unknown) => app.notify(e instanceof DOMException ? captureProblem(e) : refusal(e), 'error')
  const card = 'flex flex-col gap-[18px] rounded-[14px] bg-card p-5'
  if (snap.phase === 'recording' || snap.phase === 'finishing') {
    const finishing = snap.phase === 'finishing'
    const elsewhere = to && to.info.id !== host.info.id ? to : undefined
    const words = [elsewhere && `To ${elsewhere.info.name}`, snap.pending > 0 && `${snap.pending} part${snap.pending === 1 ? '' : 's'} to send`, snap.failed > 0 && `${snap.failed} lost`].filter(Boolean).join(', ')
    return (
      <div className={card}>
        <div className="flex items-center gap-3.5">
          {finishing ? <Loader2 aria-hidden className="size-5 animate-spin motion-reduce:animate-none" /> : <span aria-hidden className="size-3.5 shrink-0 rounded-full bg-destructive" />}
          <span role="timer" className="text-[34px] leading-10 font-bold"><Elapsed since={snap.startedAt} /></span>
          <span className="min-w-0 flex-1 text-muted-foreground">{finishing ? 'Sending the rest' : words}</span>
          {!finishing && <Btn main icon={Square} aria-label={t("Stop recording")} onClick={() => stopRecording(app)}>{t('Stop')}</Btn>}
        </div>
        {!finishing && <Level />}
        {snap.error && <p role="alert" className="text-sm text-needtx">{snap.error}</p>}
      </div>
    )
  }
  const busy = snap.phase === 'starting' || sending !== undefined
  const start = () => startMeeting({ client: host.client, hostId: host.info.id, title }).then(() => setTitle(''), fail)
  const send = (f: File) => {
    setSending(0)
    importAudio(host.client, f, title || f.name.replace(/\.[^.]+$/, ''), (sent, total) => setSending(Math.round((sent / total) * 100)))
      .then(() => (setTitle(''), app.notify('File sent. An agent opens on its transcript shortly.')), fail)
      .finally(() => setSending(undefined))
  }
  return (
    <form className={card} onSubmit={(e) => (e.preventDefault(), void (busy || start()))}>
      <input aria-label={t("Title")} placeholder={t("What it is about (optional)")} value={title} maxLength={120} onChange={(e) => setTitle(e.target.value)} className="h-11 w-full rounded-[11px] bg-background px-3.5 text-base outline-none focus-visible:ring-2 focus-visible:ring-ring" />
      <div className="flex flex-wrap items-center gap-2.5">
        <p className="min-w-52 flex-1 text-sm text-muted-foreground">{t('A browser records your microphone only. The desktop app records the computer’s sound too.')}</p>
        <input ref={file} type="file" hidden accept="audio/*,.m4a,.mp3,.wav,.flac,.ogg,.opus,.webm,.mp4" onChange={(e) => { const f = e.target.files?.[0]; e.target.value = ''; if (f) send(f) }} />
        <Btn icon={Upload} disabled={busy} onClick={() => file.current?.click()}>{sending === undefined ? 'Import a file…' : `Sending ${sending}%`}</Btn>
        <Btn main icon={Mic} type="submit" disabled={busy}>{snap.phase === 'starting' ? 'Starting' : 'Record'}</Btn>
      </div>
    </form>
  )
}

/** How loud the microphone is, drawn on the bar itself: nothing here renders again while it moves. */
function Level() {
  const bar = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const stream = recordingStream()
    if (!stream || typeof AudioContext === 'undefined') return
    const audio = new AudioContext()
    const meter = audio.createAnalyser()
    meter.fftSize = 512
    audio.createMediaStreamSource(stream).connect(meter)
    void audio.resume()
    const wave = new Float32Array(meter.fftSize)
    const id = setInterval(() => {
      meter.getFloatTimeDomainData(wave)
      const peak = wave.reduce((m, v) => Math.max(m, Math.abs(v)), 1e-4)
      // From -54 dB up, as in the desktop app.
      if (bar.current) bar.current.style.scale = `${Math.min(1, Math.max(0, 1 + (20 * Math.log10(peak)) / 54))} 1`
    }, 100)
    return () => {
      clearInterval(id)
      void audio.close()
    }
  }, [])
  return (
    <div className="flex items-center gap-3">
      <Mic aria-hidden className="size-[18px] shrink-0 text-muted-foreground" />
      <span className="shrink-0 text-[15px]">{t('Microphone')}</span>
      <div aria-hidden className="h-2 flex-1 overflow-hidden rounded bg-track"><div ref={bar} className="h-full origin-left scale-x-0 rounded bg-state-done transition-[scale] duration-100 ease-linear motion-reduce:transition-none" /></div>
    </div>
  )
}

/** What the host still works on, and the recordings that agents were opened on. */
function Recordings({ host }: { host: HostRuntime }) {
  const snap = useRecorder()
  const runs = useHostState(host, (s) => Object.keys(s.runs).length)
  const [quick, setQuick] = useState(false)
  const epoch = `${snap.phase}/${runs}`
  // One the host works on changes by itself; otherwise only another device can add one.
  const unfinished = useRead(host, 'recordings/unfinished', () => listRecordings(host.client).then((r) => r.recordings), epoch, quick ? 15_000 : 60_000)
  // An older host does not know the question, and answers with the unfinished ones.
  const opened = useRead(host, 'recordings/opened', () => listRecordings(host.client, { opened: true }).then((r) => r.recordings.filter((x) => x.state === RecordingState.DONE)), epoch)
  // Another device may still be recording it.
  const open = (unfinished.value ?? []).filter((r) => r.state !== RecordingState.RECORDING || !r.updatedAt || Date.now() - Number(r.updatedAt.seconds) * 1000 > STILL_MS)
  useEffect(() => setQuick(open.length > 0), [open.length])
  const again = () => (unfinished.again(), opened.again())
  const error = unfinished.error || opened.error
  return (
    <>
      {open.length > 0 && <Section name="In progress" count={open.length}><Group>{open.map((r) => <Unfinished key={r.id} host={host} r={r} onDone={again} />)}</Group></Section>}
      {error && <Problem why={error} onRetry={again} />}
      {!opened.value ? !opened.error && <RowsSkeleton />
        : opened.value.length > 0 && <Section name="Recordings" count={opened.value.length}><Group>{opened.value.map((r) => <Opened key={r.id} host={host} r={r} />)}</Group></Section>}
    </>
  )
}

function Unfinished({ host, r, onDone }: { host: HostRuntime; r: Recording; onDone: () => void }) {
  const { busy, act } = useAct()
  const title = r.title || 'Untitled'
  if (r.state === RecordingState.TRANSCRIBING) {
    return <Row icon={AudioLines} name={title} lines={[`${r.transcribed} of ${r.segments} parts`]} chips={<Tag>{t('Transcribing')}</Tag>} actions={<Loader2 aria-hidden className="size-4 animate-spin motion-reduce:animate-none" />} />
  }
  const failed = r.state === RecordingState.FAILED
  // What to do about it before why.
  const [why, next] = r.error.split('\nnext: ')
  const discard = () => ask({ title: r.title ? `Discard “${r.title}”?` : 'Discard the recording?', text: 'Its audio and what was transcribed of it are deleted.', action: 'Discard', danger: true, run: () => discardRecording(host.client, r.id).then(onDone) })
  return (
    <Row
      icon={AudioLines} name={title}
      lines={failed ? (next ? [next] : []) : [`Stopped after ${r.segments} part${r.segments === 1 ? '' : 's'}`]} wrong={failed ? why || 'Failed' : undefined}
      actions={<>
        <Btn onClick={discard}>{t('Discard…')}</Btn>
        <Btn disabled={busy} onClick={() => act(() => finishRecording(host.client, r.id).then(onDone))}>{failed ? 'Retry' : 'Finish'}</Btn>
      </>}
    />
  )
}

/** A transcript's own words, and the lines about it at its top. */
function parts(transcript: string): { head: string; text: string } {
  const at = transcript.startsWith('---\n') ? transcript.indexOf('\n---\n', 4) : -1
  return at < 0 ? { head: '', text: transcript } : { head: transcript.slice(4, at), text: transcript.slice(at + 5) }
}
/** The labels of a transcript, in the order they speak. */
const speakersOf = (transcript: string): string[] => parts(transcript).head.split('\n').map((l) => /^speakers: \[(.*)\]$/.exec(l)?.[1]).find((x) => x !== undefined)?.split(', ').filter(Boolean) ?? []

function Opened({ host, r }: { host: HostRuntime; r: Recording }) {
  const app = useApp()
  const known = useHostState(host, (s) => !!s.agents[r.agentId])
  const [text, setText] = useState<string>()
  const fail = (e: unknown) => app.notify(refusal(e), 'error')
  const read = () => listRecordings(host.client, { opened: true, runId: r.runId }).then((a) => a.recordings[0]?.transcript ?? '')
  const toAgent = (agent: string) => go({ at: 'agent', host: host.info.id, agent })
  const place = r.openedIn === 'the recordings scratch project' ? 'No project' : r.openedIn
  const reopen = () => listProjects(host.client, '', true).then((a) => {
    const groups = Object.keys(groupsOf(jsonOf(host.store.getState().settings[GROUPS])))
    openForm({
      title: `Open “${r.title}” elsewhere`, about: 'A new agent there gets the transcript.', verb: 'Open',
      fields: [{ key: 'to', label: 'Project', kind: 'pick', options: [['', 'Choose a project'], ...groups.map((g) => [`group:${g}`, `${g} (super project)`] as const), ...a.projects.map((p) => [p.path, p.name] as const)] }],
      run: async (v) => {
        const to = v.text('to')
        if (!to) throw new Error('Choose a project.')
        const got = await reopenRecording(host.client, r.runId, to.startsWith('group:') ? { group: to.slice(6) } : { project: to })
        toAgent(got.agentId)
      },
    })
  }, fail)
  const speakers = () => read().then((t) => {
    const labels = speakersOf(t)
    if (labels.length === 0) return app.notify('The transcript names no speaker.')
    openForm({
      title: 'Name the speakers', verb: 'Save', fields: labels.map((label) => ({ key: label, label, kind: 'line' as const })),
      run: async (v) => {
        const names = Object.fromEntries(labels.map((l) => [l, v.text(l)]).filter(([, n]) => n))
        if (Object.keys(names).length === 0) throw new Error('Enter a name.')
        await nameRecordingSpeakers(host.client, r.runId, names)
      },
    })
  }, fail)
  return (
    <>
      <Row
        icon={AudioLines} name={r.title || 'Untitled'} lines={[[ago(Number(r.startedAt?.seconds ?? 0n) * 1000), place].filter(Boolean).join(', ')]}
        actions={<>
          <Btn aria-label={`Transcript of ${r.title}`} onClick={() => read().then((t) => setText(parts(t).text.replaceAll('\n[', '\n\n[')), fail)}>{t('Transcript')}</Btn>
          {known && <Btn aria-label={`Open ${r.title}`} onClick={() => toAgent(r.agentId)}>{t('Open')}</Btn>}
          <More of={r.title} entries={[{ label: 'Open in another project…', onSelect: () => void reopen() }, { label: 'Name the speakers…', onSelect: () => void speakers() }]} />
        </>}
      />
      {text !== undefined && (
        <Dialog open onOpenChange={(o) => !o && setText(undefined)}>
          <DialogContent title={r.title || 'Transcript'} className="w-[min(48rem,calc(100vw-2rem))]"><div className="max-h-[70dvh] overflow-y-auto"><Markdown breaks className="text-[15px] leading-[23px]">{text}</Markdown></div></DialogContent>
        </Dialog>
      )}
    </>
  )
}
