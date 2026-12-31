import { useState } from 'react'
import { setSetting } from '@/actions'
import { useApp, useHostState } from '@/context'
import { t } from '@/lang'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { tell, useReadOnly } from './pages/kit'
import { Action } from './parts/bits'

export const TRUST = 'agents.trusted'

/** Asked once, until the user answers either way: whether leads may do what else waits for a press (`agents.trusted`). */
export function TrustCard({ host, className }: { host: HostRuntime; className?: string }) {
  const app = useApp()
  const readOnly = useReadOnly(host)
  const asks = useHostState(host, (s) => !!s.settings[TRUST] && !s.settings[TRUST].isSet)
  const [busy, setBusy] = useState(false)
  if (!asks || readOnly) return null
  const answer = (yes: boolean) => {
    setBusy(true)
    void tell(app, () => setSetting(host.client, TRUST, yes)).then(() => setBusy(false))
  }
  return (
    <section aria-labelledby="trust-card" className={cn('flex w-full flex-col rounded-2xl bg-card px-4 py-5 text-left sm:px-5', className)}>
      <h2 id="trust-card" className="text-[17px] leading-tight font-bold">{t('Trust my agents?')}</h2>
      <p className="mt-1.5 text-sm text-muted-foreground">{t('Leads you talk to then do by themselves what else waits for a press of yours, such as letting a program use a stored secret.')}</p>
      <p className="mt-1.5 text-sm text-muted-foreground">{t('They also send, share, invite and delete in your connected accounts. You can turn that off alone in Settings.')}</p>
      <p className="mt-1.5 text-sm text-muted-foreground">{t('A day has a limit, and Activity lists what they did.')}</p>
      <div className="mt-4 flex items-center justify-end gap-2">
        <Action disabled={busy} onClick={() => answer(false)}>{t('Not now')}</Action>
        <Action fill="accent" disabled={busy} onClick={() => answer(true)}>{t('Trust my agents')}</Action>
      </div>
    </section>
  )
}
