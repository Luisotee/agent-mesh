import { MessageCircle, QrCode } from 'lucide-react'
import { useMemo, useState } from 'react'
import { cliChoiceLabel, cliChoices, cliName, cliUnavailable, firstUsableCli } from '@/cli'
import { Button } from '@/components/ui/button'
import { ConfirmDialog } from '@/components/ui/confirm'
import { Select } from '@/components/ui/input'
import { useApp, useAppState, useHostState } from '@/context'
import type { HostRuntime } from '@/model'
import { canPair } from './pair-panel'
import { NewRunDialog } from './spawn-dialogs'

/** What the main pane shows with nothing open: the next steps for this host, not a bare instruction. */
export function EmptyPane({ host }: { host: HostRuntime }) {
  const app = useApp()
  const empty = useHostState(host, (s) => Object.keys(s.agents).length === 0)
  const mayPair = useHostState(host, () => canPair(host.store))
  const setupError = useAppState((s) => (s.setupError?.hostId === host.info.id ? s.setupError.message : undefined))
  const settings = useHostState(host, (s) => s.settings)
  const daemon = useHostState(host, (s) => s.daemon)
  const setupKind = useHostState(host, (s) => Object.values(s.agents).find((a) => s.runs[a.runId ?? '']?.setup)?.kind)
  const choices = useMemo(() => cliChoices(settings, daemon), [settings, daemon])
  const [picked, setPicked] = useState('')
  const effective = picked && choices.find((c) => c.kind === picked && !cliUnavailable(c)) ? picked : (setupKind && choices.find((c) => c.kind === setupKind && !cliUnavailable(c)) ? setupKind : firstUsableCli(choices) ?? '')
  const [confirming, setConfirming] = useState(false)
  const [busy, setBusy] = useState(false)
  async function setup(kind = effective) {
    setBusy(true)
    await app.openSetup(host.info.id, kind)
    setBusy(false)
  }
  function startSetup() {
    if (setupKind && effective && effective !== setupKind) {
      setConfirming(true)
      return
    }
    void setup()
  }
  return (
    <div className="flex flex-1 flex-col items-center justify-center gap-4 p-8 text-center">
      <p className="max-w-md text-sm text-muted-foreground">
        {empty
          ? `Nothing is running on ${host.info.name} yet. The setup assistant helps connect your repos, other machines and your phone; or start a run yourself.`
          : 'Pick an agent in a run to see it here.'}
      </p>
      {setupError && <p role="alert" className="max-w-md text-xs text-destructive">{setupError}</p>}
      <div className="flex flex-wrap items-center justify-center gap-2">
        <Select aria-label="Setup assistant runs on" title="The CLI the setup assistant runs on" className="w-auto" disabled={busy} value={effective} onChange={(e) => setPicked(e.target.value)}>
          {choices.map((c) => (
            <option key={c.kind} value={c.kind} disabled={!!cliUnavailable(c)}>
              {cliChoiceLabel(c)}
            </option>
          ))}
        </Select>
        <Button disabled={busy || !effective} onClick={startSetup}>
          <MessageCircle /> {busy ? 'Starting…' : 'Set up with the assistant'}
        </Button>
        <ConfirmDialog
          open={confirming}
          onOpenChange={setConfirming}
          title={`Restart setup on ${cliName(effective)}?`}
          description={`This restarts setup on ${cliName(effective)}; the current setup chat ends.`}
          action="Restart setup"
          run={async () => { await setup(effective) }}
        />
        {empty && <NewRunDialog host={host} label="Start your first run" variant="outline" />}
        {mayPair && (
          <Button variant="outline" onClick={() => app.openPairing(true)}>
            <QrCode /> Pair your phone
          </Button>
        )}
      </div>
      {!effective && <p role="status" className="max-w-md text-xs text-muted-foreground">No agent CLI can start on this host yet: install one (Claude Code, agy, OpenCode, Copilot, Codex or Cursor) and log in to it.</p>}
    </div>
  )
}
