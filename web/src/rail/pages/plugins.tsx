import { Plus, Puzzle } from 'lucide-react'
import { installPlugin, listPlugins, removePlugin } from '@/actions'
import type { Plugin } from '@/gen/agentmesh/v1/plugin_pb'
import type { HostRuntime } from '@/model'
import { ask } from '../ask'
import { openForm } from './form'
import { Blank, Btn, Column, Group, More, Page, Problem, Row, RowsSkeleton, Tag, usePageHost, useRead, useReadOnly, useUnreached } from './kit'
import { t } from '@/lang'

const count = (n: number, one: string) => n > 0 && <Tag>{n} {one}{n === 1 ? '' : 's'}</Tag>

export function PluginsPage() {
  const host = usePageHost()
  const unreached = useUnreached(host)
  const locked = useReadOnly(host)
  const plugins = useRead(host, 'plugins', () => listPlugins(host.client).then((r) => r.plugins))
  const install = () => openForm({
    title: 'Install a plugin', verb: 'Install',
    fields: [
      { key: 'source', label: 'Source', kind: 'line', placeholder: 'Git URL, or a folder on the host' },
      { key: 'ref', label: 'Version', kind: 'line', placeholder: 'Branch, tag or commit', hint: 'Empty: the default branch.' },
    ],
    run: async (v) => {
      if (!v.text('source')) throw new Error('Enter a git URL or a folder.')
      await installPlugin(host.client, v.text('source'), v.text('ref'))
      plugins.again()
    },
  })
  const add = !locked && <Btn main icon={Plus} onClick={install}>{t('Install plugin')}</Btn>
  const list = plugins.value
  const empty = list?.length === 0 && !plugins.error
  return (
    <Page id="plugins" hosts actions={!empty && !unreached && add}>
      {unreached ?? (empty ? <Blank icon={Puzzle} action={add}>{t('No plugin')}</Blank> : (
        <Column>
          {plugins.error && <Problem why={plugins.error} onRetry={plugins.again} />}
          {list ? <Group>{list.map((p) => <PluginRow key={p.name} host={host} p={p} locked={locked} onDone={plugins.again} />)}</Group> : !plugins.error && <RowsSkeleton label={t("Reading the plugins")} />}
        </Column>
      ))}
    </Page>
  )
}

function PluginRow({ host, p, locked, onDone }: { host: HostRuntime; p: Plugin; locked: boolean; onDone: () => void }) {
  const remove = () => ask({ title: `Remove “${p.name}”?`, text: 'Agents started from now on go without it.', action: 'Remove', danger: true, run: () => removePlugin(host.client, p.name).then(onDone) })
  return (
    <Row
      icon={Puzzle} name={p.name}
      lines={[p.description, p.source && `${p.source}${p.commit ? ` at ${p.commit.slice(0, 7)}` : ''}`, ...p.warnings]}
      wrong={p.error ? `Not loaded: ${p.error}` : undefined}
      chips={<>{p.builtin && <Tag>{t('Built in')}</Tag>}{count(p.skills.length, 'skill')}{count(p.profiles.length, 'profile')}</>}
      actions={!p.builtin && !locked && <More of={p.name} entries={[{ label: 'Remove', destructive: true, onSelect: remove }]} />}
    />
  )
}
