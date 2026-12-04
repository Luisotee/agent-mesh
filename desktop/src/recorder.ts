import { Code, ConnectError } from '@connectrpc/connect'
import { addRecordingFile, addRecordingSegment, discardRecording, finishRecording, startRecording, transcribeAudio, type MeshClient } from './actions'
import { RecordingTrack } from './gen/agentmesh/v1/voice_pb'
import { refusal } from './models'
import type { RecorderApi, SystemAudio } from '../shared/api'

/**
 * Audio capture for the voice-message button and the Record button, with the browser engine's own recorder: the
 * microphone through `getUserMedia`, and what the machine plays (the other side of a call, in any app): through
 * `getDisplayMedia` on Windows and macOS 14.2 or later (main grants it as loopback only while a recording runs:
 * electron/recorder.ts), and on Linux as the default output's monitor source opened like a microphone (electron/system-audio.ts).
 * Light on purpose: no audio graph, no decoding; one Opus `MediaRecorder` per track at 24 kbit/s (about 11 MB an hour),
 * and the recording is cut into segments of ten minutes that are sent as they close, so nothing big is held or uploaded
 * at once and the host can transcribe while the meeting goes on.
 */

const SEGMENT_MS = 10 * 60_000
const BITRATE = 24_000
const VOICE_MAX_MS = 15 * 60_000
/** The host takes at most 10 MB of audio a call: 24 kbit/s stays far under it for either limit above. */
export const MAX_AUDIO = 10 << 20

const MIMES = ['audio/webm;codecs=opus', 'audio/webm', 'audio/ogg;codecs=opus']
const mimeType = (): string => MIMES.find((t) => MediaRecorder.isTypeSupported(t)) ?? ''
const extOf = (type: string): string => (type.includes('ogg') ? 'ogg' : 'webm')

const micStream = (): Promise<MediaStream> =>
  navigator.mediaDevices.getUserMedia({ audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true, autoGainControl: true } })

/** What a refused microphone or capture says, as a sentence the user can act on. */
export function captureProblem(e: unknown): string {
  const name = e instanceof DOMException ? e.name : ''
  if (name === 'NotAllowedError' || name === 'SecurityError') return 'The microphone is blocked: allow it for the app in the system settings.'
  if (name === 'NotFoundError' || name === 'OverconstrainedError') return 'No microphone was found.'
  if (name === 'NotReadableError') return 'The microphone is in use by another app.'
  return e instanceof Error ? e.message : String(e)
}

// ── a voice message ────────────────────────────────────────────────────────────────────────────────────────────────

export interface VoiceTake {
  /** Ends the recording and returns its audio. */
  stop(): Promise<{ blob: Blob; name: string }>
  /** Ends it and throws the audio away. */
  cancel(): void
}

/** Records the microphone until `stop()`; `onLimit` is called when the longest message (15 minutes) is reached. */
export async function startVoice(onLimit: () => void): Promise<VoiceTake> {
  const stream = await micStream()
  const type = mimeType()
  const rec = new MediaRecorder(stream, { ...(type ? { mimeType: type } : {}), audioBitsPerSecond: BITRATE })
  const chunks: Blob[] = []
  rec.ondataavailable = (e) => {
    if (e.data.size) chunks.push(e.data)
  }
  rec.start()
  const limit = setTimeout(onLimit, VOICE_MAX_MS)
  const release = () => {
    clearTimeout(limit)
    for (const t of stream.getTracks()) t.stop()
  }
  return {
    stop: () =>
      new Promise((resolve) => {
        const done = () => {
          release()
          resolve({ blob: new Blob(chunks, { type: rec.mimeType }), name: `voice.${extOf(rec.mimeType)}` })
        }
        if (rec.state === 'inactive') return done()
        rec.onstop = done
        rec.stop()
      }),
    cancel: () => {
      rec.onstop = null
      if (rec.state !== 'inactive') rec.stop()
      release()
    },
  }
}

/** A voice message's text, from the host's transcription service. */
export async function transcribeVoice(client: MeshClient, take: { blob: Blob; name: string }, opts: { language?: string; agentId?: string; runId?: string } = {}): Promise<string> {
  if (take.blob.size === 0) throw new Error('Nothing was recorded.')
  if (take.blob.size > MAX_AUDIO) throw new Error('That message is too long to send: keep it under 15 minutes.')
  const res = await transcribeAudio(client, take.name, new Uint8Array(await take.blob.arrayBuffer()), opts)
  return res.text.trim()
}

// ── a recording ────────────────────────────────────────────────────────────────────────────────────────────────────

export interface RecordingSnapshot {
  phase: 'idle' | 'starting' | 'recording' | 'finishing'
  /** The host the recording goes to. */
  hostId: string
  startedAt: number
  /** Whether the machine's own audio is captured too. */
  system: boolean
  /** Segments closed but not yet on the host. */
  pending: number
  /** Segments that could not be sent after their retries: the transcript has a gap there. */
  failed: number
  /** Why the last of them could not be sent, in full. */
  error: string
}

const IDLE: RecordingSnapshot = { phase: 'idle', hostId: '', startedAt: 0, system: false, pending: 0, failed: 0, error: '' }
let snapshot: RecordingSnapshot = IDLE
const listeners = new Set<() => void>()
const publish = (next: RecordingSnapshot) => {
  snapshot = next
  for (const l of listeners) l()
}

/** For `useSyncExternalStore`: the recorder lives in this module, not in a component, so it survives a tab switch. */
export const subscribeRecording = (cb: () => void) => {
  listeners.add(cb)
  return () => listeners.delete(cb)
}
export const recordingSnapshot = (): RecordingSnapshot => snapshot

interface Track {
  kind: RecordingTrack
  /** What to stop at the end: the capture's whole stream. */
  source: MediaStream
  /** Only the audio, for the recorder. */
  audio: MediaStream
  recorder?: MediaRecorder
  rotate?: ReturnType<typeof setTimeout>
  index: number
}

interface Live {
  client: MeshClient
  api: RecorderApi
  id: string
  startedAt: number
  tracks: Track[]
  tick: ReturnType<typeof setInterval>
  uploads: Promise<void>
  stopListening: () => void
}

let live: Live | undefined

const pad = (n: number) => String(n).padStart(2, '0')
/** `12:34`, or `1:02:03` past an hour. */
export function clock(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000))
  const h = Math.floor(s / 3600)
  return h > 0 ? `${h}:${pad(Math.floor(s / 60) % 60)}:${pad(s % 60)}` : `${pad(Math.floor(s / 60))}:${pad(s % 60)}`
}

/** What the machine plays, as a track, by the way main says this system has (`SystemAudio`). */
async function systemStream(how: SystemAudio): Promise<{ source: MediaStream; audio: MediaStream }> {
  if (how.method === 'monitor') return monitorStream(how.monitor ?? '')
  if (how.method === 'none') throw new Error(how.reason ?? "This system's audio can't be recorded.")
  // The loopback capture. The video the API insists on is stopped at once (it is never used): on Windows that is thought to be
  // safe, but it is unverified on a real machine, so a track that died with it is asked for again below with a video kept.
  const first = await navigator.mediaDevices.getDisplayMedia({ audio: true, video: true })
  for (const t of first.getVideoTracks()) t.stop()
  const a = first.getAudioTracks()[0]
  if (a && a.readyState === 'live') return { source: first, audio: new MediaStream([a]) }
  for (const t of first.getTracks()) t.stop()
  // Stopping the video ended the audio on this system: ask again for a video that costs nothing (1×1, 1 frame a second) and keep it.
  const second = await navigator.mediaDevices.getDisplayMedia({ audio: true, video: { width: 1, height: 1, frameRate: 1 } })
  const b = second.getAudioTracks()[0]
  if (!b || b.readyState !== 'live') {
    for (const t of second.getTracks()) t.stop()
    // On macOS an audio track that is born ended means the capture was not allowed (or the Info.plist lacks the usage text).
    throw new Error(
      /Mac/i.test(navigator.userAgent)
        ? "The computer's audio was not allowed: turn on agent-mesh under System Settings → Privacy & Security → Screen & System Audio Recording, then try again."
        : 'This system gave no audio to record.',
    )
  }
  return { source: second, audio: new MediaStream([b]) }
}

/** Linux: the default output's monitor source, an input like a microphone, found by its description among the audio inputs. */
async function monitorStream(description: string): Promise<{ source: MediaStream; audio: MediaStream }> {
  const inputs = (await navigator.mediaDevices.enumerateDevices()).filter((d) => d.kind === 'audioinput')
  const dev = inputs.find((d) => d.label === description) ?? inputs.find((d) => description && d.label.includes(description)) ?? inputs.find((d) => /^monitor of /i.test(d.label))
  if (!dev) throw new Error(`No audio input named "${description}" was found: this computer's output has no monitor the app can open.`)
  const source = await navigator.mediaDevices.getUserMedia({ audio: { deviceId: { exact: dev.deviceId }, channelCount: 1, echoCancellation: false, noiseSuppression: false, autoGainControl: false } })
  return { source, audio: source }
}

const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms))

async function upload(l: Live, kind: RecordingTrack, index: number, startMs: number, blob: Blob): Promise<void> {
  const data = new Uint8Array(await blob.arrayBuffer())
  const name = `segment.${extOf(blob.type)}`
  for (let i = 0; ; i++) {
    try {
      await addRecordingSegment(l.client, l.id, kind, index, startMs, name, data)
      return
    } catch (e) {
      if (i >= 5 || live !== l && i >= 2) throw e
      await sleep(Math.min(30_000, 1000 * 2 ** i))
    }
  }
}

function enqueue(l: Live, kind: RecordingTrack, index: number, startMs: number, blob: Blob): void {
  publish({ ...snapshot, pending: snapshot.pending + 1 })
  l.uploads = l.uploads.then(() =>
    upload(l, kind, index, startMs, blob).then(
      () => publish({ ...snapshot, pending: snapshot.pending - 1 }),
      (e: unknown) => publish({ ...snapshot, pending: snapshot.pending - 1, failed: snapshot.failed + 1, error: refusal(e) }),
    ),
  )
}

/** Starts a recorder on the track; after SEGMENT_MS the next one starts first and this one closes, so no audio falls between. */
function beginSegment(l: Live, t: Track): void {
  const type = mimeType()
  const rec = new MediaRecorder(t.audio, { ...(type ? { mimeType: type } : {}), audioBitsPerSecond: BITRATE })
  const chunks: Blob[] = []
  const index = t.index++
  const startMs = Date.now() - l.startedAt
  rec.ondataavailable = (e) => {
    if (e.data.size) chunks.push(e.data)
  }
  rec.onstop = () => {
    const blob = new Blob(chunks, { type: rec.mimeType })
    if (blob.size > 0) enqueue(l, t.kind, index, startMs, blob)
  }
  rec.start()
  t.recorder = rec
  t.rotate = setTimeout(() => {
    beginSegment(l, t)
    rec.stop()
  }, SEGMENT_MS)
}

const stopTrack = (t: Track): Promise<void> =>
  new Promise((resolve) => {
    clearTimeout(t.rotate)
    const rec = t.recorder
    if (!rec || rec.state === 'inactive') return resolve()
    const closed = rec.onstop
    rec.onstop = (ev) => {
      closed?.call(rec, ev)
      resolve()
    }
    rec.stop()
  })

/** Whether a recording is running or starting in this window. */
export const recordingBusy = (): boolean => snapshot.phase !== 'idle'

export interface StartResult {
  /** Set when the machine's audio could not be captured and only the microphone is recorded. */
  warning?: string
}

/**
 * Starts a recording on a host: the microphone, and the machine's audio when `system`. Throws when nothing can be
 * recorded (the microphone is refused, the host refuses the recording).
 */
export async function startMeeting(opts: { client: MeshClient; hostId: string; api: RecorderApi; title: string; system: boolean; systemAudio: SystemAudio }): Promise<StartResult> {
  if (snapshot.phase !== 'idle') throw new Error('A recording is already running.')
  publish({ ...IDLE, phase: 'starting', hostId: opts.hostId, system: opts.system })
  opts.api.state({ phase: 'arming' })
  const tracks: Track[] = []
  const warnings: string[] = []
  try {
    const mic = await micStream()
    tracks.push({ kind: RecordingTrack.MIC, source: mic, audio: mic, index: 0 })
    if (opts.system) {
      try {
        const sys = await systemStream(opts.systemAudio)
        tracks.push({ kind: RecordingTrack.SYSTEM, source: sys.source, audio: sys.audio, index: 0 })
      } catch (e) {
        warnings.push(`This computer's audio could not be captured (${captureProblem(e)}): only the microphone is recorded.`)
      }
    }
    const started = await startRecording(opts.client, opts.title.trim(), tracks.map((t) => t.kind))
    const id = started.recording?.id
    if (!id) throw new Error('The host started no recording.')
    const startedAt = Date.now()
    const l: Live = {
      client: opts.client,
      api: opts.api,
      id,
      startedAt,
      tracks,
      uploads: Promise.resolve(),
      tick: setInterval(() => opts.api.state({ phase: 'recording', label: `Recording ${clock(Date.now() - startedAt)}` }), 1000),
      stopListening: opts.api.onStopRequest(() => void stopMeeting()),
    }
    live = l
    for (const t of tracks) beginSegment(l, t)
    publish({ ...IDLE, phase: 'recording', hostId: opts.hostId, startedAt, system: tracks.length > 1 })
    opts.api.state({ phase: 'recording', label: 'Recording 00:00' })
    return warnings.length ? { warning: warnings.join(' ') } : {}
  } catch (e) {
    for (const t of tracks) for (const s of t.source.getTracks()) s.stop()
    opts.api.state({ phase: 'idle' })
    publish(IDLE)
    throw e
  }
}

export interface FinishResult {
  /** Segments that could not be sent: the transcript has a gap there. */
  failed: number
  /** Why the last of them could not, in full. */
  error: string
}

/** Ends the recording: closes the last segments, waits for every upload, and has the host merge and interpret it. */
export async function stopMeeting(): Promise<FinishResult | undefined> {
  const l = live
  if (!l || snapshot.phase === 'finishing') return undefined
  publish({ ...snapshot, phase: 'finishing' })
  clearInterval(l.tick)
  l.stopListening()
  try {
    await Promise.all(l.tracks.map(stopTrack))
    for (const t of l.tracks) for (const s of t.source.getTracks()) s.stop()
    await l.uploads
    const { failed, error } = snapshot
    await finishRecording(l.client, l.id)
    return { failed, error }
  } finally {
    live = undefined
    l.api.state({ phase: 'idle' })
    publish(IDLE)
  }
}

// ── an audio file ──────────────────────────────────────────────────────────────────────────────────────────────────────

/** The most of a file sent in one call (the host takes 10 MB). */
const IMPORT_CHUNK = 8 << 20

/**
 * Sends an audio file the user already has (a meeting recorded elsewhere) through the same pipeline as a recording: the
 * host assembles it from chunks, cuts it into ten-minute segments (it needs ffmpeg for a file over 10 MB or one the transcription
 * service does not read: the host says so when it lacks it), transcribes them, and opens an agent on the transcript.
 * `onProgress` gets the bytes sent so far.
 */
export async function importAudio(client: MeshClient, file: File, title: string, onProgress: (sent: number, total: number) => void): Promise<void> {
  if (file.size === 0) throw new Error('That file is empty.')
  const started = await startRecording(client, title.trim(), [RecordingTrack.MIXED])
  const id = started.recording?.id
  if (!id) throw new Error('The host started no recording.')
  try {
    let offset = 0
    do {
      const end = Math.min(file.size, offset + IMPORT_CHUNK)
      const data = new Uint8Array(await file.slice(offset, end).arrayBuffer())
      for (let i = 0; ; i++) {
        try {
          await addRecordingFile(client, id, RecordingTrack.MIXED, file.name, offset, data, end >= file.size)
          break
        } catch (e) {
          // A refusal (the file needs ffmpeg, the host says so) is not retried; a lost answer or a dropped link is.
          if (i >= 3 || (e instanceof ConnectError && e.code !== Code.Unavailable && e.code !== Code.DeadlineExceeded && e.code !== Code.Unknown)) throw e
          await sleep(1000 * 2 ** i)
        }
      }
      offset = end
      onProgress(offset, file.size)
    } while (offset < file.size)
    // The host cuts a long file in the background and refuses to finish until it is done: ask again for up to ten minutes.
    for (let i = 0; ; i++) {
      try {
        await finishRecording(client, id)
        return
      } catch (e) {
        if (i >= 200 || !(e instanceof ConnectError && e.code === Code.FailedPrecondition && /still cutting/.test(e.message))) throw e
        await sleep(3000)
      }
    }
  } catch (e) {
    await discardRecording(client, id).catch(() => {})
    throw e
  }
}
