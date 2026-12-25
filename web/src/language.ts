import { jsonOf } from './prefs'
import type { Setting } from './gen/agentmesh/v1/types_pb'
import { en, tr } from '@/lang'

/**
 * The languages the composer's chip offers for dictation. A code is an ISO-639-1 code the transcription service takes;
 * `auto` lets it detect the language (slower, and it can guess wrong on a short message). The host's `transcribe.dictation_language`
 * is the default (English); a run or one agent can have its own, which the host keeps (`SetLanguage`).
 */
export const LANGUAGES: Array<{ code: string; label: string }> = [
  { code: 'en', label: en('English') },
  { code: 'pt', label: en('Portuguese') },
  { code: 'es', label: en('Spanish') },
  { code: 'fr', label: en('French') },
  { code: 'de', label: en('German') },
  { code: 'it', label: en('Italian') },
  { code: 'ja', label: en('Japanese') },
  { code: 'zh', label: en('Chinese') },
  { code: 'auto', label: en('Auto-detect') },
]

/** The language's name, or the code itself for one the list does not have (set with `mesh language`). */
export const languageName = (code: string): string => { const l = LANGUAGES.find((x) => x.code === code); return l ? tr(l.label) : code.toUpperCase() }

/** The host's dictation default: `transcribe.dictation_language`, English until the settings arrive. */
export function dictationDefault(settings: Record<string, Setting>): string {
  const v = jsonOf(settings['transcribe.dictation_language'])
  return typeof v === 'string' && v.trim() ? v.trim().toLowerCase() : 'en'
}
