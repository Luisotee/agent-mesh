import { useEffect, useState } from 'react'
import { archiveAgent, getAgentChanges, getAgentProgress } from '@/actions'
import { archiveAdvice, changeSummary, ignoredLines } from '@/agent-work'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { AgentWaitKind, type AgentWait } from '@/gen/agentmesh/v1/mesh_pb'
import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import { AgentState } from '@/gen/agentmesh/v1/types_pb'
import type { HostRuntime } from '@/model'
import { t } from '@/lang'
import { usePolled } from '@/polled'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))

/**
 * What an idle agent waits on (its background job, a dialog on its screen, a wait it declared, an answer, a message), read from
 * the host while it is idle or starting and shown: again when its state changes. `undefined` until read, and for any other
 * agent (a starting one has only the dialog).
 */
export function useAgentWait(host: HostRuntime, agent: Agent | undefined, active: boolean): AgentWait | undefined {
  const starting = agent?.state === AgentState.STARTING
  const idle = agent?.state === AgentState.IDLE || starting
  const id = agent?.id ?? ''
  // What was read in an earlier idle stretch is another read: the key moves on when the agent leaves idle.
  const [left, setLeft] = useState(0)
  useEffect(() => { if (!idle) setLeft((n) => n + 1) }, [idle])
  const got = usePolled(async () => (await getAgentProgress(host.client, id)).wait, `${host.info.id}/${id}/wait/${left}`, 15_000, active && idle && !agent?.archived, String(agent?.state))
  return idle && (!starting || got.value?.kind === AgentWaitKind.DIALOG) ? got.value : undefined
}

const LIVE: readonly AgentState[] = [AgentState.WORKING, AgentState.NEEDS_INPUT, AgentState.STARTING]

/** Archive's question: what the worktree holds that would be lost, and a tick to go on when something would be. */
export function ArchiveDialog({ host, agent, open, onOpenChange: setOpen }: { host: HostRuntime; agent: Agent; open: boolean; onOpenChange: (open: boolean) => void }) {
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [sure, setSure] = useState(false)
  const read = usePolled(async () => getAgentChanges(host.client, agent.id), `archive/${host.info.id}/${agent.id}`, 5_000, open)
  // The ignored files are a walk of the worktree: asked once when the dialog opens, not on its 5 s poll (a very long interval keeps the hook's shape).
  const ignoredRead = usePolled(async () => getAgentChanges(host.client, agent.id, true), `archive-ignored/${host.info.id}/${agent.id}`, 3_600_000, open)
  const advice = archiveAdvice(read.value)
  const ignored = ignoredRead.value ? ignoredLines(ignoredRead.value) : { lines: [], more: 0 }
  /** Closing forgets what was ticked and said: the next opening starts as a new question. */
  function close(next: boolean) {
    setOpen(next)
    if (!next) {
      setSure(false)
      setError('')
    }
  }
  async function confirm() {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await archiveAgent(host.client, agent.id, !!advice.warn)
      close(false)
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  return (
      <Dialog open={open} onOpenChange={close}>
        <DialogContent title={t('Archive {name}?', { name: agent.name })} description={t('Stops it and removes its worktree from the disk; its branch is kept, and a message to it (or Restore) makes the worktree again.')}>
          <div className="flex flex-col gap-3 text-sm">
            {LIVE.includes(agent.state) && <p className="text-xs text-state-needs">{agent.state === AgentState.WORKING ? t('It is working now: archiving stops it.') : t('It is busy now: archiving stops it.')}</p>}
            {read.value && <p className="text-xs text-muted-foreground">{changeSummary(read.value)}</p>}
            {ignored.lines.length > 0 && (
              <div className="text-xs">
                <p className="text-muted-foreground">{t('Ignored files that go with it, and that git has no copy of:')}</p>
                <ul aria-label={t('Ignored files that will be deleted')} className="mt-1 max-h-32 overflow-y-auto font-mono">
                  {ignored.lines.map((e) => (
                    <li key={e.path} className="flex justify-between gap-3"><span className="truncate">{e.path}</span><span className="shrink-0 text-muted-foreground">{e.size}</span></li>
                  ))}
                  {ignored.more > 0 && <li className="text-muted-foreground">{t('and {n} more', { n: ignored.more })}</li>}
                </ul>
              </div>
            )}
            {read.error && !read.value && <p role="alert" className="text-xs text-destructive">{t("Couldn't read the worktree: {error}", { error: read.error })}</p>}
            {advice.blocked && <p role="alert" className="text-xs text-destructive">{advice.blocked}</p>}
            {advice.warn && (
              <label className="flex items-start gap-2 text-xs">
                <input type="checkbox" checked={sure} onChange={(e) => setSure(e.target.checked)} className="mt-0.5" />
                <span>{t('{warn} Archive anyway.', { warn: advice.warn })}</span>
              </label>
            )}
            <p className="text-xs text-muted-foreground">{t("Ignored files in the worktree (such as `node_modules`) go with it; the ones listed in the repo's `.worktreeinclude` are copied back on restore.").split('`').map((part, i) => (i % 2 ? <code key={i} className="font-mono">{part}</code> : part))}</p>
            {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={() => close(false)}>{t('Cancel')}</Button>
              <Button variant="destructive" disabled={busy || !read.value || !!advice.blocked || (!!advice.warn && !sure)} onClick={() => void confirm()}>{t('Archive')}</Button>
            </div>
          </div>
        </DialogContent>
      </Dialog>
  )
}
