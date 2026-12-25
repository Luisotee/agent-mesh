import { Plus, Puzzle } from 'lucide-react'
import { installPlugin, listPlugins, removePlugin } from '@/actions'
import type { Plugin } from '@/gen/agentmesh/v1/plugin_pb'
import type { HostRuntime } from '@/model'
import { ask } from '../ask'
import { openForm } from './form'
import { Blank, Btn, Column, Group, More, Page, Problem, Row, RowsSkeleton, Tag, usePageHost, useRead, useReadOnly, useUnreached } from './kit'
import { t, tn } from '@/lang'

const count = (n: number, text: string) => n > 0 && <Tag>{text}</Tag>

export function PluginsPage() {
  const host = usePageHost()
  const unreached = useUnreached(host)
  const locked = useReadOnly(host)
  const plugins = useRead(host, 'plugins', () => listPlugins(host.client).then((r) => r.plugins))
  const install = () => openForm({
    title: t('Install a plugin'), verb: t('Install'),
    fields: [
      { key: 'source', label: t('Source'), kind: 'line', placeholder: t('Git URL, or a folder on the host') },
      { key: 'ref', label: t('Version'), kind: 'line', placeholder: t('Branch, tag or commit'), hint: t('Empty: the default branch.') },
    ],
    run: async (v) => {
      if (!v.text('source')) throw new Error(t('Enter a git URL or a folder.'))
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
  const remove = () => ask({ title: t('Remove “{name}”?', { name: p.name }), text: t('Agents started from now on go without it.'), action: t('Remove'), danger: true, run: () => removePlugin(host.client, p.name).then(onDone) })
  return (
    <Row
      icon={Puzzle} name={p.name}
      lines={[p.description, p.source && p.commit ? t('{source} at {commit}', { source: p.source, commit: p.commit.slice(0, 7) }) : p.source, ...p.warnings]}
      wrong={p.error ? t('Not loaded: {why}', { why: p.error }) : undefined}
      chips={<>{p.builtin && <Tag>{t('Built in')}</Tag>}{count(p.skills.length, tn('{n} skill', '{n} skills', p.skills.length))}{count(p.profiles.length, tn('{n} profile', '{n} profiles', p.profiles.length))}</>}
      actions={!p.builtin && !locked && <More of={p.name} entries={[{ label: t('Remove'), destructive: true, onSelect: remove }]} />}
    />
  )
}
