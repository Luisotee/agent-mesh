import { toJson, type JsonValue } from '@bufbuild/protobuf'
import { ValueSchema, type Value } from '@bufbuild/protobuf/wkt'
import { repoName } from '@/derive'
import type { SettingChanged } from '@/gen/agentmesh/v1/types_pb'
import { jsonOf } from '@/prefs'
import { labelOf } from '@/settings-form'
import type { HostState } from '@/store'
import { GROUPS, LOOKS, SHOWN } from './lists'

/** A changed setting in words: what it is now, and in full what it was (`app/crates/client/src/changes.rs`). */

/** The longest value a line says; a longer one is in the full text. */
const SHORT = 40
const FULL = 400
type Obj = { [key: string]: JsonValue | undefined }
/** A project's name: a repo's folder, or a super project's key. */
const isPath = (s: string) => /^[/~]|^.:\\|^group:/.test(s)
const ownName = (key: string) => (key.startsWith('group:') ? key.slice(6) : repoName(key))
const capital = (s: string) => s.charAt(0).toUpperCase() + s.slice(1)
const objOf = (v: JsonValue | undefined): Obj => (v && typeof v === 'object' && !Array.isArray(v) ? v : {})
const words = (v: JsonValue | undefined): string[] | undefined => (Array.isArray(v) && v.every((x) => typeof x === 'string') ? (v as string[]) : undefined)
const read = (v?: Value): JsonValue => (v ? toJson(ValueSchema, v) : null) as JsonValue

/** What a change made of its setting, and its full before and after; nothing for one with nothing to see, or of a setting the host no longer has. */
export function said(s: HostState, set: SettingChanged): { line: string; full: string } | undefined {
  const setting = s.settings[set.key]
  if (!setting) return undefined
  const label = labelOf(setting)
  const [now, was] = [read(set.value), read(set.previous)]
  const looks = objOf(jsonOf(s.settings[LOOKS]) as JsonValue)
  const project = (repo: string) => (objOf(looks[repo]).name as string) || ownName(repo)
  const item = (v: string) => (isPath(v) ? project(v) : v)
  /** A value of a few words; nothing for one that needs more. */
  const word = (v: JsonValue | undefined): string | undefined => {
    const text = typeof v === 'boolean' ? (v ? 'on' : 'off') : typeof v === 'number' ? String(v) : v === '' ? 'none' : typeof v === 'string' ? (setting.schema?.choices.includes(v) ? capital(v) : item(v)) : words(v)?.length === 0 ? 'none' : words(v)?.map(item).join(', ')
    return text !== undefined && text.length <= SHORT ? text : undefined
  }
  const added = (from: string[], to: string[]) => to.filter((x) => !from.includes(x)).map(item).join(' and ')
  const [a, b] = [objOf(was), objOf(now)]
  const changed = [...new Set([...Object.keys(a), ...Object.keys(b)])].sort().filter((k) => JSON.stringify(a[k]) !== JSON.stringify(b[k]))
  const [lw, ln] = [words(was), words(now)]

  const line = ((): string | undefined => {
    if (set.key === SHOWN && lw && ln) {
      const [plus, minus] = [added(lw, ln), added(ln, lw)]
      return plus && minus ? `Added ${plus}, removed ${minus}` : plus ? `Added ${plus}` : minus ? `Removed ${minus}` : undefined
    }
    const [key] = changed
    if (set.key === GROUPS) {
      if (key === undefined) return undefined
      if (b[key] === undefined) return `Ungrouped ${key}`
      return a[key] === undefined ? `Grouped ${(words(b[key]) ?? []).map(item).join(' and ')} as ${key}` : `${key}: ${word(b[key]) ?? 'changed'}`
    }
    if (set.key === LOOKS) {
      if (key === undefined) return undefined
      const [x, y] = [objOf(a[key]), objOf(b[key])]
      return (x.name || '') === (y.name || '') ? `Colour of ${project(key)}: ${y.colour ? capital(y.colour as string) : 'its own'}` : `${ownName(key)} renamed to ${(y.name as string) || ownName(key)}`
    }
    if (set.toDefault) return word(now) === undefined ? `${label}: back to default` : `${label}: ${word(now)} (default)`
    if (was !== null && typeof was === 'object' && !lw || now !== null && typeof now === 'object' && !ln) {
      // One project's or one name's value, out of a setting that keeps many.
      if (key === undefined) return undefined
      if (changed.length > 1) return `${label}: ${changed.length} changed`
      let value = b[key] === undefined ? 'removed' : (word(b[key]) ?? 'changed')
      if (set.key === 'mode.projects' || set.key === 'pace.projects') value = capital(value)
      return isPath(key) ? `${label.replace(/ by project$/, '')} of ${project(key)}: ${value}` : `${label}, ${key}: ${value}`
    }
    if (lw && ln) {
      const [plus, minus] = [added(lw, ln), added(ln, lw)]
      return plus && !minus && plus.length <= SHORT ? `${label}: added ${plus}` : minus && !plus && minus.length <= SHORT ? `${label}: removed ${minus}` : `${label}: changed`
    }
    return `${label}: ${word(now) ?? 'changed'}`
  })()
  if (line === undefined) return undefined
  const full = (v: JsonValue) => (v === null ? 'not set' : typeof v === 'boolean' ? (v ? 'on' : 'off') : (typeof v === 'string' ? v : JSON.stringify(v)).slice(0, FULL))
  return { line, full: `${label}\nBefore: ${full(was)}\nAfter: ${full(now)}` }
}
