import { useState } from 'react'
import type { OpenedLink } from '../../shared/api'
import { clearModelHold } from '@/actions'
import { accountName } from '@/accounts'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Field } from '@/components/ui/label'
import { Input, Select, Textarea } from '@/components/ui/input'
import { useApp, useHostState } from '@/context'
import type { HostRuntime } from '@/model'
import { HostedSignIn } from './hosted-sign-in'
import { holdModel, holdText, type HoldRow } from '@/usage'

/**
 * The add-a-host dialog, opened by the sidebar's + menu (`open`); a link the page was opened with (`opened`) opens it filled
 * in, and `onClose` tells the app it was dealt with.
 */
export function AddHostDialog({ open: asked, onOpenChange, opened, onClose }: { open: boolean; onOpenChange: (open: boolean) => void; opened?: OpenedLink; onClose?: () => void }) {
  const open = asked || !!opened
  const setOpen = (o: boolean) => {
    onOpenChange(o)
    if (!o) onClose?.()
  }
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent title="Add a host" description="A host is a machine running meshd, the agent-mesh daemon.">
        <HostedSignIn opened={opened} onDone={() => setOpen(false)} />
      </DialogContent>
    </Dialog>
  )
}

/** Forgets a host on this device (its saved token goes); the daemon, its runs and agents are untouched. */
export function RemoveHostDialog({ host, open, onOpenChange: setOpen }: { host: HostRuntime; open: boolean; onOpenChange: (open: boolean) => void }) {
  const app = useApp()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function remove() {
    setBusy(true)
    setError('')
    try {
      await app.removeHost(host.info.id)
      setOpen(false)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      setBusy(false)
    }
  }
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent title={`Remove ${host.info.name}?`} description="The app forgets this host and the token it saved for it. The daemon, its runs and its agents are not touched, and you can add the host again. This app's device stays in the daemon's list until you revoke it there (the host's Pair a device screen, or mesh revoke-device).">
        {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
        <Button variant="destructive" disabled={busy} onClick={() => void remove()}>Remove host</Button>
      </DialogContent>
    </Dialog>
  )
}

/**
 * The models a host is not starting now, because one hit a limit (or Claude's canary on it failed): one row each with when
 * it is free again, and a button that lifts the hold early — for a limit that turned out not to be one. Lifting one the
 * host needs again just holds it again at the next use.
 */
export function HoldsDialog({ host, holds, open, onOpenChange, onLifted }: {
  host: HostRuntime
  holds: HoldRow[]
  open: boolean
  onOpenChange: (open: boolean) => void
  /** After a lift: read the usage again, so the rows (and the footer) follow. */
  onLifted: () => void
}) {
  const accounts = useHostState(host, (s) => s.accounts)
  const [lifting, setLifting] = useState('')
  const [error, setError] = useState('')
  async function lift(h: HoldRow) {
    setLifting(h.kind + ' ' + h.model + ' ' + h.account)
    setError('')
    try {
      // "" in the hold is the implicit default account; an empty request would lift it on every account.
      await clearModelHold(host.client, h.kind, h.model, h.account || 'default')
      onLifted()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setLifting('')
    }
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent title="Models held at a limit" description={`${host.info.name} starts nothing on these until the time shown, or until you lift the hold.`}>
        {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
        <ul className="flex flex-col gap-2">
          {holds.map((h) => (
            <li key={`${h.kind} ${h.model} ${h.account}`} className="flex items-center gap-2 text-xs">
              <span className="min-w-0 flex-1 truncate" title={h.about}>
                {holdModel(h)}
                {h.account && <span className="text-muted-foreground"> · {accountName(accounts, h.kind, h.account)}</span>}
              </span>
              <span className="shrink-0 text-muted-foreground">{holdText(h)}</span>
              <Button size="sm" variant="outline" disabled={lifting !== ''} onClick={() => void lift(h)}>Lift</Button>
            </li>
          ))}
        </ul>
        {holds.length === 0 && <p className="text-xs text-muted-foreground">Nothing is held now.</p>}
      </DialogContent>
    </Dialog>
  )
}
