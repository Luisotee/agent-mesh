import { Loader2, Square } from 'lucide-react'
import { useEffect, useState, useSyncExternalStore } from 'react'
import { useApp } from '@/context'
import type { AppModel } from '@/model'
import { refusal } from '@/models'
import { clock, recordingSnapshot, stopMeeting, subscribeRecording } from '@/recorder'
import { t } from '@/lang'

export const useRecorder = () => useSyncExternalStore(subscribeRecording, recordingSnapshot)

export function stopRecording(app: AppModel): void {
  stopMeeting().then((r) => {
    if (!r) return
    app.notify(r.failed === 0 ? t('Recording sent. An agent opens on its transcript shortly.') : t('Recording sent, but {n} of its parts could not be: the transcript has a gap there. {error}', { n: r.failed, error: r.error }), r.failed === 0 ? 'info' : 'error')
  }, (e: unknown) => app.notify(refusal(e), 'error'))
}

/** How long it has run. It alone is drawn again each second. */
export function Elapsed({ since }: { since: number }) {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 500)
    return () => clearInterval(id)
  }, [])
  return <span className="tabular-nums">{clock(now - since)}</span>
}

/** The title bar's word of a running recording, on every screen: its time, and stopping it. */
export function RecordingPill() {
  const app = useApp()
  const snap = useRecorder()
  if (snap.phase !== 'recording' && snap.phase !== 'finishing') return null
  const finishing = snap.phase === 'finishing'
  return (
    <button type="button" aria-label={t("Stop recording")} title={t("Stop recording")} disabled={finishing} onClick={() => stopRecording(app)} className="flex h-[34px] shrink-0 cursor-pointer items-center gap-[7px] rounded-[10px] bg-soft px-[11px] text-sm font-bold hover:bg-hover disabled:opacity-60 coarse:h-11">
      {finishing ? <><Loader2 aria-hidden className="size-4 animate-spin motion-reduce:animate-none" />{t('Sending')}</> : <><Square aria-hidden className="size-3.5 fill-destructive text-destructive" /><Elapsed since={snap.startedAt} /></>}
    </button>
  )
}
