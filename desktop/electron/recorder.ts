import { BrowserWindow, dialog, nativeImage, desktopCapturer, type Session } from 'electron'
import type { RecorderState } from '../shared/api.js'

// A 16×16 red dot, the taskbar's overlay while a recording runs (Windows draws it over the app's icon).
const DOT =
  'iVBORw0KGgoAAAANSUhEUgAAABAAAAAQCAYAAAAf8/9hAAAANElEQVR4nGNgGLTgjpraf2RMtkaSDCKkmaAhFBlArGachgwDAwY+Fog1BK9mfAYRrZHuAACyP/ERwMCq/wAAAABJRU5ErkJggg=='

/**
 * What main knows of the page's recorder: the page says its phase (`recorder:state`), and main uses it for three things only:
 * system-audio capture is granted while a recording is starting or running and never otherwise, the taskbar shows a red dot
 * and the elapsed time (the indicator when the window is not in front), and closing the window that would quit the app asks
 * first instead of throwing the recording away.
 */
export class Recorder {
  private state: RecorderState = { phase: 'idle' }
  private closing = false

  /** Whether the page is starting or running a recording: the one time screen capture is allowed. */
  get active(): boolean {
    return this.state.phase !== 'idle'
  }

  get recording(): boolean {
    return this.state.phase === 'recording'
  }

  /** The page's word on its phase, with a short label ("Recording 12:34") for the taskbar. */
  set(s: RecorderState, win: BrowserWindow | undefined): void {
    this.state = s
    if (!win || win.isDestroyed()) return
    win.setTitle(s.phase === 'recording' ? `● ${s.label ?? 'Recording'} — agent-mesh` : 'agent-mesh')
    // Windows only; elsewhere a no-op.
    win.setOverlayIcon(s.phase === 'recording' ? nativeImage.createFromDataURL(`data:image/png;base64,${DOT}`) : null, s.phase === 'recording' ? 'Recording' : '')
    if (s.phase === 'idle' && this.closing) {
      this.closing = false
      win.close()
    }
  }

  /**
   * The window is closing and the app would quit: with a recording running, ask. "Stop and save" has the page stop it
   * (it uploads the last segment and finishes it) and the window closes when the page says it is idle.
   * Returns true when the close must wait.
   */
  holdClose(win: BrowserWindow): boolean {
    if (!this.recording || this.closing) return this.closing
    const choice = dialog.showMessageBoxSync(win, {
      type: 'question',
      buttons: ['Keep recording', 'Stop and save'],
      defaultId: 0,
      cancelId: 0,
      title: 'A recording is running',
      message: 'A recording is running.',
      detail: 'Quitting now would lose what has not been sent. Stop and save it first?',
    })
    if (choice === 0) return true
    this.closing = true
    win.webContents.send('recorder:stop')
    // The page has half a minute to send what is left and say it is idle; after that the window closes anyway.
    setTimeout(() => {
      if (!this.closing || win.isDestroyed()) return
      this.closing = false
      this.state = { phase: 'idle' }
      win.close()
    }, 30_000)
    return true
  }

  /**
   * The page asks for the screen's audio (`getDisplayMedia({ audio: true })`): granted as `loopback` (what the machine
   * plays: WASAPI on Windows, CoreAudio's tap on macOS 14.2 or later) only while a recording starts or runs, with the first
   * screen as the video the call needs (the page stops it). Linux has no loopback in the browser engine: the page records
   * the output's monitor source as an input instead (`system-audio.ts`), so a request there is refused.
   */
  install(ses: Session): void {
    ses.setDisplayMediaRequestHandler((request, callback) => {
      if (!this.active || !request.audioRequested || process.platform === 'linux') return callback(null)
      desktopCapturer.getSources({ types: ['screen'] }).then(
        (sources) => (sources[0] ? callback({ video: sources[0], audio: 'loopback' }) : callback(null)),
        () => callback(null),
      )
    })
  }
}
