import { execFile } from 'node:child_process'
import type { SystemAudio } from '../shared/api.js'

/**
 * Whether and how this computer's own audio can be recorded (the other side of a call). The page asks main because main
 * knows the operating system and may run a command; it runs only the fixed ones below, never one built from the page's text.
 *
 * - Windows: the browser engine's loopback capture (WASAPI), always.
 * - macOS 14.2 or later: the same call, which Electron implements with CoreAudio's process tap; it needs
 *   `NSAudioCaptureUsageDescription` in the app's Info.plist (`electron-builder.json`) and the user's yes the first time.
 * - Linux: no loopback in the browser engine, but PulseAudio and PipeWire (through its PulseAudio server) show the default
 *   output's monitor as an input source: `pactl` names it, and the page opens it like a microphone.
 */

/** Whether a macOS version string ("14.5.1") is 14.2 or later. */
export function macSupportsTap(version: string): boolean {
  const [major = 0, minor = 0] = version.split('.').map((n) => Number.parseInt(n, 10) || 0)
  return major > 14 || (major === 14 && minor >= 2)
}

/** The description of a sink's monitor source in `pactl list sources` output, which is its label as the browser engine lists it. */
export function monitorDescription(sink: string, sources: string): string | undefined {
  for (const block of sources.split(/^Source #\d+/m)) {
    const name = /^\s*Name:\s*(.+)$/m.exec(block)?.[1]?.trim()
    if (name === `${sink}.monitor`) return /^\s*Description:\s*(.+)$/m.exec(block)?.[1]?.trim()
  }
  return undefined
}

function run(cmd: string, args: string[]): Promise<string> {
  return new Promise((resolve, reject) => {
    execFile(cmd, args, { timeout: 4000, maxBuffer: 1 << 20, env: { ...process.env, LC_ALL: 'C' } }, (err, stdout) => (err ? reject(err) : resolve(stdout)))
  })
}

export async function systemAudioSupport(platform: NodeJS.Platform = process.platform, version: string = process.getSystemVersion()): Promise<SystemAudio> {
  if (platform === 'win32') return { method: 'loopback' }
  if (platform === 'darwin') {
    return macSupportsTap(version)
      ? { method: 'loopback' }
      : { method: 'none', reason: `Recording this computer's audio needs macOS 14.2 or later (this is ${version}).` }
  }
  if (platform === 'linux') {
    try {
      const sink = (await run('pactl', ['get-default-sink'])).trim()
      if (!sink) throw new Error('no default output')
      const description = monitorDescription(sink, await run('pactl', ['list', 'sources']))
      if (!description) throw new Error(`no monitor source for ${sink}`)
      return { method: 'monitor', monitor: description }
    } catch (e) {
      const missing = (e as NodeJS.ErrnoException).code === 'ENOENT'
      return {
        method: 'none',
        reason: missing
          ? "Recording this computer's audio needs PulseAudio or PipeWire's `pactl` (install pulseaudio-utils or pipewire-pulse)."
          : `This computer has no output to record (${e instanceof Error ? e.message : String(e)}).`,
      }
    }
  }
  return { method: 'none', reason: "Recording this computer's audio is not supported on this system." }
}
