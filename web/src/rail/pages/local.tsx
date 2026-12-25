import type { JsonValue } from '@bufbuild/protobuf'
import { ArrowDown, ArrowUp, Folder, Plus, X } from 'lucide-react'
import { setSetting } from '@/actions'
import { VendorIcon } from '@/components/vendor-icon'
import { useHostState } from '@/context'
import { repoName } from '@/derive'
import { LocalEngineState as S, type LocalEngine } from '@/gen/agentmesh/v1/mesh_pb'
import { hostLocalEngines } from '@/local-engines'
import type { HostRuntime } from '@/model'
import { jsonOf } from '@/prefs'
import { IconButton } from '../parts/bits'
import { Toggle } from '../parts/form'
import { useLists } from '../use'
import { Btn, Group, MenuButton, Nothing, Pick, Row, Section, Tag, useAct, useReadOnly } from './kit'
import { en, t, tr } from '@/lang'

const names = (v: unknown): string[] => (Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : [])
const STATE: Partial<Record<S, string>> = { [S.UP]: en('running'), [S.STARTING]: en('starting'), [S.ASLEEP]: en('asleep'), [S.STOPPED]: en('off'), [S.FOUND]: en('found'), [S.DOWN]: en('down') }

/** The model servers on a computer, and which projects come first on them. */
export function LocalModels({ host }: { host: HostRuntime }) {
  const engines = useHostState(host, (s) => hostLocalEngines(s.daemon)) ?? []
  const settings = useHostState(host, (s) => s.settings)
  const projects = useLists().find((h) => h.host === host)?.lists.projects ?? []
  const readOnly = useReadOnly(host)
  const { busy, act } = useAct()
  const set = (key: string, v: JsonValue) => act(() => setSetting(host.client, key, v))
  const off = names(jsonOf(settings['local.off']))
  const order = names(jsonOf(settings['local.order']))
  const preferRaw = jsonOf(settings['local.prefer'])
  const prefer = typeof preferRaw === 'string' ? preferRaw : ''
  const localModels: string[] = []
  for (const e of engines) {
    if (e.state === S.FOUND) continue
    for (const m of e.models) {
      const id = m.catalogModel || m.id
      if (id && !localModels.includes(id)) localModels.push(id)
    }
  }
  const add = (e: LocalEngine) => {
    const now = jsonOf(settings['local.engines'])
    set('local.engines', { ...(now && typeof now === 'object' && !Array.isArray(now) ? (now as Record<string, JsonValue>) : {}), [e.name]: { url: e.url } })
  }
  // The computer knows a project by its folder; the name shown may be the user's own.
  const is = (p: { repo: string }, at: string) => !!p.repo && (p.repo === at || repoName(p.repo) === at)
  const nameOf = (at: string) => projects.find((p) => is(p, at))?.name ?? at
  const swap = (i: number, to: number) => set('local.order', order.map((x, n) => (n === i ? order[to]! : n === to ? order[i]! : x)))
  const free = projects.filter((p) => !order.some((at) => is(p, at) || (p.group && p.name === at)))
  return (
    <>
      <Section name={t('Local models')}>
        <Group>
          {engines.length === 0 && <Nothing>{t('No engine found on this computer')}</Nothing>}
          {engines.map((e) => (
            <Row
              key={e.name}
              mark={<VendorIcon decorative vendor="local" className="size-[18px]" />}
              name={e.name}
              chips={<><Tag tone={e.state === S.DOWN ? 'need' : undefined}>{tr(STATE[e.state] ?? en('unknown'))}</Tag>{e.slots > 0 && <Tag>{t('{busy} of {slots} agents', { busy: e.busy, slots: e.slots })}</Tag>}{e.swappingTo && <Tag>{t('Swapping to {name}', { name: e.swappingTo })}</Tag>}</>}
              lines={[
                e.models.map((m) => [m.id, m.loaded && e.models.length > 1 && t('loaded'), m.context > 0n && `${m.context >= 1000n ? `${m.context / 1000n}k` : m.context}`, m.images && t('images')].filter(Boolean).join(' ')).join(', '),
                e.excludes.length > 0 && t('Shares GPU with {names}', { names: e.excludes.join(', ') }),
                ...e.holds.map((h) => t('In use: {by}', { by: [h.holder, h.why].filter(Boolean).join(', ') })),
                e.keptFor && t('Others wait for {who}', { who: e.keptFor }),
                e.state !== S.DOWN && e.state !== S.UP && e.reason,
              ]}
              wrong={e.state === S.DOWN ? e.reason : undefined}
              actions={e.state === S.FOUND ? <Btn icon={Plus} aria-label={t('Add {name}', { name: e.name })} disabled={busy || readOnly} onClick={() => add(e)}>{t('Add')}</Btn> : <Toggle aria-label={t('{name} on', { name: e.name })} on={!off.includes(e.name)} disabled={busy || readOnly} onChange={(on) => set('local.off', [...off.filter((n) => n !== e.name), ...(on ? [] : [e.name])])} />}
            />
          ))}
        </Group>
        {localModels.length >= 2 && (
          <Group>
            <Row
              mark={<VendorIcon decorative vendor="local" className="size-[18px]" />}
              name={t('Default local model')}
              actions={
                <Pick
                  label={t('Default local model')}
                  value={prefer || t('Automatic')}
                  disabled={busy || readOnly}
                  entries={[
                    { label: t('Automatic'), onSelect: () => set('local.prefer', '') },
                    ...localModels.map((id) => ({ label: id, onSelect: () => set('local.prefer', id) })),
                  ]}
                />
              }
            />
          </Group>
        )}
      </Section>
      <Section
        name={t('First on local models')}
        action={!readOnly && <MenuButton label={t("Add a project to the order")} disabled={busy || free.length === 0} entries={free.map((p) => ({ label: p.name, onSelect: () => set('local.order', [...order, p.group ? p.name : p.repo]) }))} className="inline-flex h-[34px] cursor-pointer items-center gap-[7px] rounded-[10px] bg-soft px-[13px] text-[14.5px] font-medium hover:bg-hover disabled:opacity-45 coarse:h-11"><Plus aria-hidden className="size-4" />{t('Add')}</MenuButton>}
      >
        <Group>
          {order.length === 0 && <Nothing>{t('No order: whoever asks first')}</Nothing>}
          {order.map((at, i) => (
            <Row
              key={at}
              icon={Folder}
              name={nameOf(at)}
              chips={<Tag>{i + 1}</Tag>}
              actions={!readOnly && <>
                <IconButton icon={ArrowUp} label={t('Move {name} up', { name: nameOf(at) })} disabled={busy || i === 0} onClick={() => swap(i, i - 1)} />
                <IconButton icon={ArrowDown} label={t('Move {name} down', { name: nameOf(at) })} disabled={busy || i === order.length - 1} onClick={() => swap(i, i + 1)} />
                <IconButton icon={X} label={t('Take {name} out of the order', { name: nameOf(at) })} disabled={busy} onClick={() => set('local.order', order.filter((x) => x !== at))} />
              </>}
            />
          ))}
        </Group>
        {localModels.length >= 2 && (
          <Group>
            <Row
              mark={<VendorIcon decorative vendor="local" className="size-[18px]" />}
              name={t('Default local model')}
              actions={
                <Pick
                  label={t('Default local model')}
                  value={prefer || t('Automatic')}
                  disabled={busy || readOnly}
                  entries={[
                    { label: t('Automatic'), onSelect: () => set('local.prefer', '') },
                    ...localModels.map((id) => ({ label: id, onSelect: () => set('local.prefer', id) })),
                  ]}
                />
              }
            />
          </Group>
        )}
      </Section>
    </>
  )
}
