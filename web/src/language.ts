import { jsonOf } from './prefs'
import type { Setting } from './gen/agentmesh/v1/types_pb'

/**
 * The languages the composer's chip offers for dictation. A code is an ISO-639-1 code the transcription service takes;
 * `auto` lets it detect the language (slower, and it can guess wrong on a short message). The host's `transcribe.dictation_language`
 * is the default (English); a run or one agent can have its own, which the host keeps (`SetLanguage`).
 */
export const LANGUAGES: Array<{ code: string; label: string }> = [
  { code: 'en', label: 'English' },
  { code: 'pt', label: 'Portuguese' },
  { code: 'es', label: 'Spanish' },
  { code: 'fr', label: 'French' },
  { code: 'de', label: 'German' },
  { code: 'it', label: 'Italian' },
  { code: 'ja', label: 'Japanese' },
  { code: 'zh', label: 'Chinese' },
  { code: 'auto', label: 'Auto-detect' },
]

/** The language's name, or the code itself for one the list does not have (set with `mesh language`). */
export const languageName = (code: string): string => LANGUAGES.find((l) => l.code === code)?.label ?? code.toUpperCase()

/** What the chip shows: `EN`, `PT`, or `Auto`. */
export const languageShort = (code: string): string => (code === 'auto' ? 'Auto' : code.slice(0, 2).toUpperCase())

/** The host's dictation default: `transcribe.dictation_language`, English until the settings arrive. */
export function dictationDefault(settings: Record<string, Setting>): string {
  const v = jsonOf(settings['transcribe.dictation_language'])
  return typeof v === 'string' && v.trim() ? v.trim().toLowerCase() : 'en'
}

/** The language in force for an agent: its own, else its run's, else the host's default. */
export const effectiveLanguage = (agent: string | undefined, run: string | undefined, host: string): string => agent || run || host
