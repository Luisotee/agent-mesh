import type { JsonValue } from '@bufbuild/protobuf'
import { deleteRun, renameRun, retireAgent, setSetting } from '@/actions'
import type { MenuEntry } from '@/components/ui/menu'
import { leadEntries, resume } from '@/components/hand-over'
import { useApp, useAppState } from '@/context'
import { isAlive } from './lists'
import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import { refusal } from '@/models'
import { ask } from './ask'
import { pinsOf, SHOWN, type Lead, type Project } from './lists'
import { isQuiet } from './look'
import { go, projectRoute, type Route } from './router'
import type { HostLists } from './use'
import { leadTitle } from './words'

const NONE: string[] = []
/** What a project is hidden by on this device: its folder, or `group:<name>`. */
export const hiddenKey = (p: Project) => p.key.slice(p.hostId.length + 1)

export function useProjectMenu(at: HostLists, p: Project): { entries: MenuEntry[]; settings: () => void } {
  const app = useApp()
  const hidden = useAppState((s) => s.hidden[p.hostId] ?? NONE)
  const key = hiddenKey(p)
  const { client, store } = at.host
  const save = (repos: string[]) => setSetting(client, SHOWN, repos as JsonValue).catch((e: unknown) => app.notify(refusal(e), 'error'))
  const settings = () => go({ at: 'page', page: 'project', sub: p.key })
  const off = hidden.includes(key)
  // A super project is kept in sight through its repos.
  const repos = p.repo ? [p.repo] : p.parts.map((x) => x.repo)
  const entries: MenuEntry[] = [
    ...(repos.length > 0
      ? [
          p.shown
            ? { label: 'Unpin', onSelect: () => void save(pinsOf(store.getState()).filter((r) => !repos.includes(r))) }
            : { label: 'Pin to the top', onSelect: () => (app.toggleHidden(p.hostId, key, false), void save([...pinsOf(store.getState()), ...repos])) },
        ]
      : []),
    ...(off || !isQuiet(p) ? [{ label: off ? 'Put back on the rail' : 'Remove from the rail', onSelect: () => app.toggleHidden(p.hostId, key) }] : []),
    ...(p.repo ? [{ label: 'Copy path', onSelect: () => void app.copyText(p.repo, 'path') }] : []),
    'separator',
    { label: 'Project shell', onSelect: () => go({ at: 'page', page: 'shell', sub: p.key }) },
    { label: 'Pull requests', onSelect: () => go({ at: 'page', page: 'pulls', sub: p.key }) },
    { label: 'Project settings', onSelect: settings },
  ]
  return { entries, settings }
}

const agentRoute = (hostId: string, a: Agent, view?: 'terminal' | 'changes'): Route => ({ at: 'agent', host: hostId, agent: a.id, view })

export function useLeadMenu(at: HostLists, lead: Lead): MenuEntry[] {
  const app = useApp()
  const { client, info } = at.host
  const a = lead.agent
  const title = leadTitle(lead, at.lists)
  return [
    ...(a ? [{ label: 'Terminal', onSelect: () => go(agentRoute(info.id, a, 'terminal')) }] : []),
    { label: 'Rename', onSelect: () => ask({ title: 'Rename the lead', action: 'Rename', line: { label: 'Name', value: lead.run.title || title }, run: (line) => renameRun(client, lead.run.id, line) }) },
    { label: 'Add an agent', onSelect: () => go({ at: 'new', host: info.id, run: lead.run.id }) },
    { label: 'Pull requests', onSelect: () => go({ at: 'page', page: 'pulls', sub: `${info.id}:run:${lead.run.id}` }) },
    ...leadEntries(app, info.id, lead.run),
    ...(a && !isAlive(a) ? [{ label: 'Resume', onSelect: () => void resume(app, info.id, a) }] : []),
    'separator',
    {
      label: 'Delete',
      destructive: true,
      onSelect: () =>
        ask({
          title: `Delete “${title}”?`,
          text: 'Its agents stop, and their chats are deleted. Work that is not merged keeps its branch. This can’t be undone.',
          action: 'Delete',
          danger: true,
          run: async () => {
            await deleteRun(client, lead.run.id)
            const p = at.lists.projects.find((x) => [...x.leads, ...x.earlier].includes(lead))
            go(p ? projectRoute(p) : { at: 'home' }, true)
          },
        }),
    },
  ]
}

export function useAgentMenu(at: HostLists, a: Agent): MenuEntry[] {
  const app = useApp()
  const { client, info } = at.host
  const name = at.lists.views[a.id]?.name ?? a.name
  return [
    { label: 'Terminal', onSelect: () => go(agentRoute(info.id, a, 'terminal')) },
    { label: 'Changes', onSelect: () => go(agentRoute(info.id, a, 'changes')) },
    { label: 'Details', onSelect: () => go({ at: 'page', page: 'details', sub: `${info.id}:${a.id}` }) },
    'separator',
    isAlive(a)
      ? { label: 'Stop', destructive: true, onSelect: () => ask({ title: `Stop ${name}?`, text: 'Its terminal closes. You can resume it where it was.', action: 'Stop', danger: true, run: () => retireAgent(client, a.id) }) }
      : { label: 'Resume', onSelect: () => void resume(app, info.id, a) },
  ]
}
