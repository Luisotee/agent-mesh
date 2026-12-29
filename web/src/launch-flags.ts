/**
 * The launch options an agent can carry (`mesh spawn --launch`): extra command-line arguments for its CLI. The toggles the
 * apps offer are flags the daemon accepts (`settings/launchargs.go` refuses the ones it sets itself: the model, the session,
 * the permission mode and the like); anything else is typed as text. Android has the same list (`LaunchFlags.kt`).
 * `--chrome` is the user's browser on every CLI except copilot: claude keeps its native flag, while agy, opencode,
 * codex and cursor get the `browse` MCP server instead (the daemon strips the flag before argv:
 * `daemon/internal/daemon/browser.go`).
 */
import { en } from '@/lang'

export interface LaunchFlag {
  flag: string
  label: string
}

export const LAUNCH_FLAGS: Record<string, LaunchFlag[]> = {
  claude: [{ flag: '--chrome', label: en('Your Chrome (Claude in Chrome)') }],
  agy: [
    { flag: '--chrome', label: en('Your browser (browse)') },
    { flag: '--sandbox', label: en('Run in Antigravity’s sandbox') },
  ],
  opencode: [
    { flag: '--chrome', label: en('Your browser (browse)') },
    { flag: '--print-logs', label: en('Print logs to stderr') },
  ],
  copilot: [],
  codex: [{ flag: '--chrome', label: en('Your browser (browse)') }],
  cursor: [{ flag: '--chrome', label: en('Your browser (browse)') }],
}

/** Splits typed text into arguments like a shell does for quotes: `--add-dir "/a b"` is two arguments. Undefined for an unclosed quote. */
export function splitArgs(text: string): string[] | undefined {
  const out: string[] = []
  let cur = ''
  let open = false
  let quote = ''
  for (let i = 0; i < text.length; i++) {
    const c = text[i]!
    if (quote) {
      if (c === quote) quote = ''
      else if (c === '\\' && quote === '"' && i + 1 < text.length) cur += text[++i]
      else cur += c
    } else if (c === '"' || c === "'") {
      quote = c
      open = true
    } else if (/\s/.test(c)) {
      if (open || cur) out.push(cur)
      cur = ''
      open = false
    } else {
      cur += c
      open = true
    }
  }
  if (quote) return undefined
  if (open || cur) out.push(cur)
  return out
}

/** The arguments as text a person can edit: an argument with a space or a quote is quoted. */
export const joinArgs = (args: readonly string[]): string => args.map((a) => (a === '' || /[\s"'\\]/.test(a) ? `"${a.replace(/(["\\])/g, '\\$1')}"` : a)).join(' ')

/** `launch.projects`: a project's folder, then a CLI's, then its arguments, read from the setting's value. */
export function projectLaunch(value: unknown, repo: string, kind: string): string[] | undefined {
  const v = value && typeof value === 'object' ? (value as Record<string, unknown>)[repo] : undefined
  const list = v && typeof v === 'object' ? (v as Record<string, unknown>)[kind] : undefined
  return Array.isArray(list) ? list.filter((a): a is string => typeof a === 'string') : undefined
}

/** `launch.projects` with one project's list for a CLI set (an empty list is stored: it means none, not the host's). */
export function withProjectLaunch(value: unknown, repo: string, kind: string, args: string[]): Record<string, Record<string, string[]>> {
  const all: Record<string, Record<string, string[]>> = value && typeof value === 'object' ? { ...(value as Record<string, Record<string, string[]>>) } : {}
  all[repo] = { ...(all[repo] ?? {}), [kind]: args }
  return all
}
