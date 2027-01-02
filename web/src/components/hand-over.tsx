import { useMemo, useState } from 'react'
import { handOverRun, resumeAgent } from '@/actions'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { useApp, useAppState, useHostState } from '@/context'
import { leadOf, repoName } from '@/derive'
import { AgentState, RunStatus, type Agent, type Run } from '@/gen/agentmesh/v1/types_pb'
import { leadChoices, leaderOf } from '@/leads'
import type { AppModel, HostRuntime } from '@/model'
import { t, tr } from '@/lang'
import { isOperator } from '@/rail/lists'
import { AgentStateIcon } from './state-icon'

const reason = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
const hostOf = (app: AppModel, hostId: string) => app.store.getState().hosts.find((h) => h.info.id === hostId)
const canHandOver = (h: HostRuntime | undefined) => !!h?.store.getState().daemon?.capabilities.includes('hand_over')

/** Brings a stopped agent back as it was, and shows it. */
export async function resume(app: AppModel, hostId: string, a: Agent): Promise<void> {
  const h = hostOf(app, hostId)
  if (!h) return
  try {
    await resumeAgent(h.client, a.id)
    app.selectAgent(hostId, a.id)
  } catch (e) {
    app.notify(reason(e), 'error')
  }
}

/** Returns a led run to its own lead, which is resumed. */
export async function giveBack(app: AppModel, h: HostRuntime, run: Run): Promise<void> {
  try {
    const res = await handOverRun(h.client, run.id, { back: true })
    if (res.notes.length > 0) app.notify(res.notes.map((n) => tr(n)).join(' '))
    if (res.lead) app.selectAgent(h.info.id, res.lead.id)
  } catch (e) {
    app.notify(reason(e), 'error')
  }
}

/** What a run's menu offers about who leads it. */
export function leadEntries(app: AppModel, hostId: string, run: Run): Array<{ label: string; onSelect: () => void; disabled?: boolean }> {
  const h = hostOf(app, hostId)
  if (!h || !canHandOver(h) || run.status !== RunStatus.OPEN || isOperator(h.store.getState(), run)) return []
  const s = h.store.getState()
  const own = leadOf(Object.values(s.agents).filter((a) => a.runId === run.id))
  return [
    ...(run.leadId ? [{ label: t('Give back to {name}', { name: own?.name ?? t('its own lead') }), onSelect: () => void giveBack(app, h, run) }] : []),
    { label: t('Hand over to…'), onSelect: () => app.openHandOver({ hostId, runId: run.id }), disabled: !leaderOf(run, s.agents) || leadChoices(s, run.id).length === 0 },
  ]
}

/** Picks the lead a run goes to: one click moves it, and "Give back" in the run's menu reverses it. */
export function HandOverDialog() {
  const app = useApp()
  const to = useAppState((s) => s.handOver)
  const host = useAppState((s) => s.hosts.find((h) => h.info.id === to?.hostId))
  const close = () => app.openHandOver(undefined)
  return (
    <Dialog open={!!to && !!host} onOpenChange={(o) => !o && close()}>
      {to && host && <LeadPicker key={`${to.hostId}/${to.runId}`} host={host} runId={to.runId} onDone={close} />}
    </Dialog>
  )
}

function LeadPicker({ host, runId, onDone }: { host: HostRuntime; runId: string; onDone: () => void }) {
  const app = useApp()
  const runs = useHostState(host, (s) => s.runs)
  const agents = useHostState(host, (s) => s.agents)
  const [query, setQuery] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const shown = useMemo(() => {
    const words = query.toLowerCase().split(/\s+/).filter(Boolean)
    return leadChoices({ runs, agents }, runId).filter((a) => {
      const text = `${a.name} ${runs[a.runId]?.title ?? ''} ${a.repo}`.toLowerCase()
      return words.every((w) => text.includes(w))
    })
  }, [runs, agents, runId, query])
  async function pick(a: Agent) {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      const res = await handOverRun(host.client, runId, { to: a.id })
      if (res.notes.length > 0) app.notify(res.notes.map((n) => tr(n)).join(' '))
      app.selectAgent(host.info.id, a.id)
      onDone()
    } catch (e) {
      setError(reason(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <DialogContent title={t('Hand over {name}', { name: runs[runId]?.title || t('this run') })} description={t("The lead you pick takes the run's agents and open work, and they keep running. You can give it back from the run's menu.")}>
      <form className="flex flex-col gap-2" onSubmit={(e) => { e.preventDefault(); if (shown[0]) void pick(shown[0]) }}>
        <Input aria-label={t('Find a lead')} autoFocus value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t('Find a lead')} />
        <ul aria-label={t('Leads')} className="flex max-h-72 flex-col overflow-y-auto">
          {shown.map((a) => (
            <li key={a.id}>
              <button type="button" disabled={busy} onClick={() => void pick(a)} className="flex w-full items-start gap-2 rounded-md px-2 py-1.5 text-left text-[13px] outline-none coarse:py-2.5 hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-60">
                <span className="mt-0.5"><AgentStateIcon hostId={host.info.id} agent={a} /></span>
                <span className="min-w-0 flex-1">
                  <span className="block truncate font-medium">{runs[a.runId]?.title || a.name}</span>
                  <span className="block truncate text-xs text-muted-foreground">{a.repo ? t('{name} in {repo}', { name: a.name, repo: repoName(a.repo) }) : a.name}</span>
                </span>
              </button>
            </li>
          ))}
        </ul>
        {shown.length === 0 && <p className="text-xs text-muted-foreground">{query ? t('No lead matches.') : t('No other lead is running on this host.')}</p>}
        {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      </form>
    </DialogContent>
  )
}

/** Whether an agent's process is gone, so it can be resumed. */
export const stopped = (a: Agent) => a.state === AgentState.EXITED || a.state === AgentState.RETIRED
