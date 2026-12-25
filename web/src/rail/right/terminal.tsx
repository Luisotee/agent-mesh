import { Maximize2 } from 'lucide-react'
import { Suspense, lazy, useEffect, useState } from 'react'
import { Skeleton } from '@/components/ui/skeleton'
import { isLead } from '@/derive'
import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import { leadAgents, type Lead } from '../lists'
import { go } from '../router'
import type { HostLists } from '../use'
import { Head, Nothing, Pill } from './parts'
import { showRight } from './state'
import { t } from '@/lang'

const TerminalView = lazy(() => import('@/components/terminal-view').then((t) => ({ default: t.TerminalView })))

/** A terminal beside the chat: the open agent's, or another's of the same lead. */
export function SideTerminal({ at, lead, open, middle }: { at: HostLists; lead?: Lead; open: Agent; /** The chat's place shows the open agent's terminal already. */ middle: boolean }) {
  const [picked, setPicked] = useState(open.id)
  useEffect(() => setPicked(open.id), [open.id])
  const agents = (lead ? leadAgents(lead) : [open]).filter((a) => a.terminalId || a.id === picked)
  const agent = agents.find((a) => a.id === picked) ?? agents[0]
  const full = () => {
    showRight(undefined)
    if (agent) go({ at: 'agent', host: at.host.info.id, agent: agent.id, view: 'terminal' })
  }
  return (
    <>
      <Head title={t('Terminal')}>{agent && <Pill onClick={full}><Maximize2 aria-hidden /> {t('Full size')}</Pill>}</Head>
      {agents.length > 1 && <div className="flex shrink-0 flex-wrap gap-2">{agents.map((a) => <Pill key={a.id} on={a === agent} onClick={() => setPicked(a.id)}>{isLead(a) && a === lead?.agent ? t('Lead') : (at.lists.views[a.id]?.name ?? a.name)}</Pill>)}</div>}
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden rounded-[14px] bg-term p-1.5">
        {!agent?.terminalId ? <div className="p-3"><Nothing>{t('No terminal to show')}</Nothing></div>
          : middle && agent.id === open.id ? <div className="p-3"><Nothing>{t('Its terminal is open in the middle')}</Nothing></div>
          : <Suspense fallback={<Skeleton className="m-2 h-40 rounded-xl" />}><TerminalView key={agent.id} host={at.host} agentId={agent.id} active /></Suspense>}
      </div>
    </>
  )
}
