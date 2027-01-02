import type { JsonValue } from '@bufbuild/protobuf'
import type { KeyboardEvent } from 'react'
import { setSetting } from '@/actions'
import type { MenuEntry } from '@/components/ui/menu'
import { useApp, useAppState } from '@/context'
import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import { ask } from './ask'
import { rowMenu } from './entries'
import { fold, setLook, shelf, splitUp, takeOut, tell, useFolded } from './groups'
import { pinsOf, SHOWN, type Lead, type Project } from './lists'
import { isQuiet } from './look'
import { go, newRoute } from './router'
import type { HostLists } from './use'
import { t } from '@/lang'

const NONE: string[] = []
/** What a project is hidden by on this device: its folder, or `group:<name>`. */
export const hiddenKey = (p: Project) => p.key.slice(p.hostId.length + 1)

export function useProjectMenu(at: HostLists, p: Project): { entries: MenuEntry[]; settings: () => void; keys: (e: KeyboardEvent) => void } {
  const app = useApp()
  const hidden = useAppState((s) => s.hidden[p.hostId] ?? NONE)
  const key = hiddenKey(p)
  const { host } = at
  const { client, store } = host
  const save = (repos: string[]) => tell(app, setSetting(client, SHOWN, repos as JsonValue))
  const settings = () => go({ at: 'page', page: 'project', sub: p.key })
  const off = hidden.includes(key)
  // A super project is kept in sight through its repos.
  const repos = p.repo ? [p.repo] : p.parts.map((x) => x.repo)
  const start = () => go(newRoute(p))
  const together = !p.general && (p.group || p.repo) ? () => shelf.setState({ picking: { hostId: p.hostId, project: p } }) : undefined
  // The rail types a super project's name in place; without a rail, and for a project, a dialog asks.
  const rename = () =>
    p.group && matchMedia('(min-width: 768px)').matches
      ? shelf.setState({ naming: p.key })
      : ask({ title: t('Rename {name}', { name: p.name }), action: t('Rename'), line: { label: t('Name'), value: p.name }, run: (name) => setLook(host, p, { name }) })
  const within = p.within
  const out = within && (() => ask({ title: t('Take {name} out of {group}?', { name: p.name, group: within.name }), text: within.parts.length === 2 ? t('{group} then has one project left, so it is no longer a super project. The leads stay as they are.', { group: within.name }) : t('Its own leads stay with it. A lead across {group} that already runs keeps it.', { group: within.name }), action: t('Take out'), run: () => takeOut(host, p.repo) }))
  const folded = useFolded(p)
  // General has no repo, and is always in its place.
  const entries: MenuEntry[] = p.general ? [{ label: t('New lead'), hint: 'N', onSelect: start }] : [
    { label: p.group ? t('New lead across {name}', { name: p.name }) : t('New lead'), hint: 'N', onSelect: start },
    ...(p.group ? [{ label: t('Add projects…'), hint: 'G', onSelect: together! }] : within ? [{ label: t('Take out of {group}', { group: within.name }), hint: 'Del', /* lang:ok: key name */ onSelect: out! }] : together ? [{ label: t('Group with…'), hint: 'G', onSelect: together }] : []),
    'separator',
    ...(p.repo || p.group ? [{ label: t('Rename'), hint: 'F2', onSelect: rename }] : []),
    ...(p.group ? [{ label: folded ? t('Unfold') : t('Fold'), hint: folded ? '→' : '←', onSelect: () => fold(p, !folded) }] : []),
    ...(repos.length > 0 && !within
      ? [
          p.shown
            ? { label: t('Unpin'), onSelect: () => (app.unpin(p.hostId, repos), void save(pinsOf(store.getState()).filter((r) => !repos.includes(r)))) }
            : { label: t('Pin to the top'), onSelect: () => (app.toggleHidden(p.hostId, key, false), void save([...pinsOf(store.getState()), ...repos])) },
        ]
      : []),
    ...(!within && (off || !isQuiet(p)) ? [{ label: off ? t('Show') : t('Hide'), onSelect: () => app.toggleHidden(p.hostId, key) }] : []),
    ...(p.repo ? [{ label: t('Copy path'), onSelect: () => void app.copyText(p.repo, t('path')) }] : []),
    'separator',
    { label: t('Project shell'), onSelect: () => go({ at: 'page', page: 'shell', sub: p.key }) },
    { label: t('Pull requests'), onSelect: () => go({ at: 'page', page: 'pulls', sub: p.key }) },
    { label: t('Project settings'), onSelect: settings },
    ...(p.group
      ? (['separator', { label: t('Split up'), destructive: true, onSelect: () => ask({ title: t('Split up {name}?', { name: p.name }), text: t('Its projects stand on their own again, with their leads. Nothing is deleted.'), action: t('Split up'), danger: true, run: () => splitUp(host, p.group!) }) }] satisfies MenuEntry[])
      : []),
  ]
  /** The menu's keys, on the focused tile. */
  const keys = (e: KeyboardEvent) => {
    if (e.ctrlKey || e.metaKey || e.altKey) return
    const act = ({ n: start, g: p.within ? undefined : together, F2: !p.general && (p.repo || p.group) ? rename : undefined, Delete: out, ArrowLeft: p.group && !folded ? () => fold(p, true) : undefined, ArrowRight: p.group && folded ? () => fold(p, false) : undefined } as Record<string, (() => void) | undefined>)[e.key]
    if (act) (e.preventDefault(), act())
  }
  return { entries, settings, keys }
}

export const useLeadMenu = (at: HostLists, lead: Lead): MenuEntry[] => rowMenu(useApp(), at, lead.agent, lead)
export const useAgentMenu = (at: HostLists, a: Agent): MenuEntry[] => rowMenu(useApp(), at, a)
