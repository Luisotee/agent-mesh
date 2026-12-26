import { toJson, type JsonValue } from '@bufbuild/protobuf'
import { ValueSchema, type Value } from '@bufbuild/protobuf/wkt'
import { repoName } from '@/derive'
import type { SettingChanged } from '@/gen/agentmesh/v1/types_pb'
import { jsonOf } from '@/prefs'
import { labelOf } from '@/settings-form'
import type { HostState } from '@/store'
import { GROUPS, LOOKS, SHOWN } from './lists'
import { en, t, tr } from '@/lang'

const COLOUR_NAME: Record<string, string> = { violet: en('Violet'), pink: en('Pink'), sky: en('Sky'), teal: en('Teal'), lime: en('Lime'), indigo: en('Indigo') }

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
    const text = typeof v === 'boolean' ? (v ? t('on') : t('off')) : typeof v === 'number' ? String(v) : v === '' ? t('none') : v === 'on' ? t('on') : v === 'off' ? t('off') : typeof v === 'string' ? (setting.schema?.choices.includes(v) ? tr(capital(v)) : item(v)) : words(v)?.length === 0 ? t('none') : words(v)?.map(item).join(', ')
    return text !== undefined && text.length <= SHORT ? text : undefined
  }
  const added = (from: string[], to: string[]) => to.filter((x) => !from.includes(x)).map(item).join(t(' and '))
  const [a, b] = [objOf(was), objOf(now)]
  const changed = [...new Set([...Object.keys(a), ...Object.keys(b)])].sort().filter((k) => JSON.stringify(a[k]) !== JSON.stringify(b[k]))
  const [lw, ln] = [words(was), words(now)]

  const line = ((): string | undefined => {
    if (set.key === SHOWN && lw && ln) {
      const [plus, minus] = [added(lw, ln), added(ln, lw)]
      return plus && minus ? t('Added {plus}, removed {minus}', { plus, minus }) : plus ? t('Added {plus}', { plus }) : minus ? t('Removed {minus}', { minus }) : undefined
    }
    const [key] = changed
    if (set.key === GROUPS) {
      if (key === undefined) return undefined
      if (b[key] === undefined) return t('Ungrouped {key}', { key })
      return a[key] === undefined ? t('Grouped {items} as {key}', { items: (words(b[key]) ?? []).map(item).join(t(' and ')), key }) : t('{key}: {value}', { key, value: word(b[key]) ?? t('changed') })
    }
    if (set.key === LOOKS) {
      if (key === undefined) return undefined
      const [x, y] = [objOf(a[key]), objOf(b[key])]
      const colour = y.colour ? (COLOUR_NAME[y.colour as string] ? tr(COLOUR_NAME[y.colour as string]!) : capital(y.colour as string)) : t('its own')
      return (x.name || '') === (y.name || '') ? t('Colour of {project}: {colour}', { project: project(key), colour }) : t('{from} renamed to {to}', { from: ownName(key), to: (y.name as string) || ownName(key) })
    }
    if (set.toDefault) return word(now) === undefined ? t('{label}: back to default', { label }) : t('{label}: {value} (default)', { label, value: word(now)! })
    if (was !== null && typeof was === 'object' && !lw || now !== null && typeof now === 'object' && !ln) {
      // One project's or one name's value, out of a setting that keeps many.
      if (key === undefined) return undefined
      if (changed.length > 1) return t('{label}: {n} changed', { label, n: changed.length })
      let value = b[key] === undefined ? t('removed') : (word(b[key]) ?? t('changed'))
      if (set.key === 'mode.projects' || set.key === 'pace.projects') value = tr(capital(value))
      return isPath(key) ? t('{label} of {project}: {value}', { label: label.replace(/ by project$/, ''), project: project(key), value }) : t('{label}, {key}: {value}', { label, key, value })
    }
    if (lw && ln) {
      const [plus, minus] = [added(lw, ln), added(ln, lw)]
      return plus && !minus && plus.length <= SHORT ? t('{label}: added {plus}', { label, plus }) : minus && !plus && minus.length <= SHORT ? t('{label}: removed {minus}', { label, minus }) : t('{label}: changed', { label })
    }
    return t('{label}: {value}', { label, value: word(now) ?? t('changed') })
  })()
  if (line === undefined) return undefined
  const full = (v: JsonValue) => (v === null ? t('not set') : typeof v === 'boolean' ? (v ? t('on') : t('off')) : (typeof v === 'string' ? v : JSON.stringify(v)).slice(0, FULL))
  return { line, full: t('{label}\nBefore: {before}\nAfter: {after}', { label, before: full(was), after: full(now) }) }
}
