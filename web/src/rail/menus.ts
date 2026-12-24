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
import { go, projectRoute } from './router'
import type { HostLists } from './use'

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
  const place = projectRoute(p) as { host: string; project: string }
  const start = () => go({ at: 'new', host: place.host, project: place.project })
  const together = p.group || p.repo ? () => shelf.setState({ picking: { hostId: p.hostId, project: p } }) : undefined
  // The rail types a super project's name in place; without a rail, and for a project, a dialog asks.
  const rename = () =>
    p.group && matchMedia('(min-width: 768px)').matches
      ? shelf.setState({ naming: p.key })
      : ask({ title: `Rename ${p.name}`, action: 'Rename', line: { label: 'Name', value: p.name }, run: (name) => setLook(host, p, { name }) })
  const within = p.within
  const out = within && (() => ask({ title: `Take ${p.name} out of ${within.name}?`, text: within.parts.length === 2 ? `${within.name} then has one project left, so it is no longer a super project. The leads stay as they are.` : `Its own leads stay with it. A lead across ${within.name} that already runs keeps it.`, action: 'Take out', run: () => takeOut(host, p.repo) }))
  const folded = useFolded(p)
  const entries: MenuEntry[] = [
    { label: p.group ? `New lead across ${p.name}` : 'New lead', hint: 'N', onSelect: start },
    ...(p.group ? [{ label: 'Add projects…', hint: 'G', onSelect: together! }] : within ? [{ label: `Take out of ${within.name}`, hint: 'Del', onSelect: out! }] : together ? [{ label: 'Group with…', hint: 'G', onSelect: together }] : []),
    'separator',
    ...(p.repo || p.group ? [{ label: 'Rename', hint: 'F2', onSelect: rename }] : []),
    ...(p.group ? [{ label: folded ? 'Unfold' : 'Fold', hint: folded ? '→' : '←', onSelect: () => fold(p, !folded) }] : []),
    ...(repos.length > 0 && !within
      ? [
          p.shown
            ? { label: 'Unpin', onSelect: () => (app.unpin(p.hostId, repos), void save(pinsOf(store.getState()).filter((r) => !repos.includes(r)))) }
            : { label: 'Pin to the top', onSelect: () => (app.toggleHidden(p.hostId, key, false), void save([...pinsOf(store.getState()), ...repos])) },
        ]
      : []),
    ...(!within && (off || !isQuiet(p)) ? [{ label: off ? 'Show' : 'Hide', onSelect: () => app.toggleHidden(p.hostId, key) }] : []),
    ...(p.repo ? [{ label: 'Copy path', onSelect: () => void app.copyText(p.repo, 'path') }] : []),
    'separator',
    { label: 'Project shell', onSelect: () => go({ at: 'page', page: 'shell', sub: p.key }) },
    { label: 'Pull requests', onSelect: () => go({ at: 'page', page: 'pulls', sub: p.key }) },
    { label: 'Project settings', onSelect: settings },
    ...(p.group
      ? (['separator', { label: 'Split up', destructive: true, onSelect: () => ask({ title: `Split up ${p.name}?`, text: 'Its projects stand on their own again, with their leads. Nothing is deleted.', action: 'Split up', danger: true, run: () => splitUp(host, p.group!) }) }] satisfies MenuEntry[])
      : []),
  ]
  /** The menu's keys, on the focused tile. */
  const keys = (e: KeyboardEvent) => {
    if (e.ctrlKey || e.metaKey || e.altKey) return
    const act = ({ n: start, g: p.within ? undefined : together, F2: p.repo || p.group ? rename : undefined, Delete: out, ArrowLeft: p.group && !folded ? () => fold(p, true) : undefined, ArrowRight: p.group && folded ? () => fold(p, false) : undefined } as Record<string, (() => void) | undefined>)[e.key]
    if (act) (e.preventDefault(), act())
  }
  return { entries, settings, keys }
}

export const useLeadMenu = (at: HostLists, lead: Lead): MenuEntry[] => rowMenu(useApp(), at, lead.agent, lead)
export const useAgentMenu = (at: HostLists, a: Agent): MenuEntry[] => rowMenu(useApp(), at, a)
