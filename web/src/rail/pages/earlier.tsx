import { History } from 'lucide-react'
import { useEffect } from 'react'
import { useApp } from '@/context'
import { rowMenu } from '../entries'
import type { Lead } from '../lists'
import { href } from '../router'
import { leadTitle } from '../words'
import { ago, Blank, Column, Group, More, Problem, Row, RowsSkeleton } from './kit'
import { ProjectPage, type Of } from './of'
import { t } from '@/lang'

export const EarlierPage = ({ sub }: { sub?: string }) => <ProjectPage id="history" sub={sub}>{(of) => <Body {...of} />}</ProjectPage>

/** The project's runs that are over: each opens its lead's chat. */
function Body({ at, project: p }: Of) {
  useEffect(() => at.host.readOlderRuns(), [at.host])
  const more = !at.olderFailed && (at.reading || at.older > 0)
  if (p.earlier.length === 0 && !more && !at.olderFailed) return <Blank icon={History}>{t('No earlier run here')}</Blank>
  return (
    <Column>
      {p.earlier.length > 0 && <Group>{p.earlier.map((l) => <RunRow key={l.run.id} at={at} l={l} />)}</Group>}
      {more && <RowsSkeleton />}
      {at.olderFailed && <Problem why={t('Couldn’t read the older runs')} onRetry={at.host.readOlderRuns} />}
    </Column>
  )
}

function RunRow({ at, l }: { at: Of['at']; l: Lead }) {
  const app = useApp()
  const title = leadTitle(l, at.lists)
  const to = l.agent && href({ at: 'agent', host: at.host.info.id, agent: l.agent.id })
  return <Row icon={History} name={to ? <a href={to} className="hover:underline">{title}</a> : title} lines={[ago(at.host, l.last || l.created)]} actions={l.agent && <More of={title} entries={rowMenu(app, at, l.agent, l)} />} />
}
