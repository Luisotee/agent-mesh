/** The sounds of a notification, the desktop app's notes (`app/crates/client/src/chime.rs`). */
export type Chime = 'news' | 'failed' | 'needs'

const NOTES: Record<Chime, { notes: [number, number][]; loud: number; rank: number }> = {
  news: { notes: [[659.25, 0]], loud: 0.14, rank: 0 },
  failed: { notes: [[880, 0], [587.33, 0.13]], loud: 0.25, rank: 1 },
  needs: { notes: [[880, 0], [1318.5, 0.11]], loud: 0.25, rank: 2 },
}
let audio: AudioContext | undefined
let last: { at: number; rank: number } = { at: -1e9, rank: 0 }
let news = -1e9

/**
 * Plays it. A page nobody has clicked yet may not play: it is silent then. Notices that land together are heard as
 * one, the one that matters most getting through, and news speaks at most once in ten seconds.
 */
export function chime(sound: Chime): void {
  const { notes, loud, rank } = NOTES[sound]
  const now = performance.now()
  if ((now - last.at < 600 && rank <= last.rank) || (sound === 'news' && now - news < 10_000)) return
  if (typeof AudioContext === 'undefined') return
  audio ??= new AudioContext()
  void audio.resume().catch(() => {})
  if (audio.state !== 'running') return
  last = { at: now, rank }
  if (sound === 'news') news = now
  for (const [pitch, from] of notes) {
    const tone = audio.createOscillator()
    const gain = audio.createGain()
    const at = audio.currentTime + from
    tone.frequency.value = pitch
    // In over 5 ms, so it doesn't click, and dying away.
    gain.gain.setValueAtTime(0, at)
    gain.gain.linearRampToValueAtTime(loud, at + 0.005)
    gain.gain.exponentialRampToValueAtTime(0.001, at + 0.45)
    tone.connect(gain).connect(audio.destination)
    tone.start(at)
    tone.stop(at + 0.45)
  }
}
