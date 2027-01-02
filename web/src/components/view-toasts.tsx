import { Eye, X } from 'lucide-react'
import { lazy, Suspense } from 'react'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { useApp, useAppState } from '@/context'
import type { ViewRequestRow } from '@/model'
import { t } from '@/lang'

const TerminalView = lazy(() => import('./terminal-view').then((t) => ({ default: t.TerminalView })))

/** What a request asks to show, in words: "Fix's chat", "the settings". */
export function describeView(r: ViewRequestRow, agentName: (hostId: string, id: string) => string | undefined, runTitle: (hostId: string, id: string) => string | undefined): string {
  const v = r.request
  switch (v.view) {
    case 'agent':
      return t("{name}'s chat", { name: agentName(r.hostId, v.target) ?? t('an agent') })
    case 'terminal':
      return t("{name}'s terminal", { name: agentName(r.hostId, v.target) ?? t('an agent') })
    case 'messages':
      return t("{name}'s messages", { name: agentName(r.hostId, v.target) ?? t('an agent') })
    case 'plan':
      return t("{name}'s plan", { name: agentName(r.hostId, v.target) ?? t('an agent') })
    case 'pr':
      return t('pull request {pr}', { pr: /\/pull\/(\d+)/.exec(v.target)?.[1] ? '#' + /\/pull\/(\d+)/.exec(v.target)![1] : v.target })
    case 'pair':
      return t('the screen that pairs a device')
    case 'run': {
      const title = runTitle(r.hostId, v.target) ?? ''
      return title ? t('the run {title}', { title }) : t('the run')
    }
    default: {
      const which = v.key || v.target
      return which ? t('the settings ({which})', { which }) : t('the settings')
    }
  }
}

/**
 * What an agent or the CLI asked the app to show (`OpenView`): a toast naming who asks and what, with Open and Dismiss. The
 * app never switches the user's view by itself for an agent unless they turned `app.open_views` on (and then not while they type).
 */
export function ViewToasts() {
  const app = useApp()
  const rows = useAppState((s) => s.viewRequests)
  const hosts = useAppState((s) => s.hosts)
  if (rows.length === 0) return null
  const lookup = (hostId: string) => hosts.find((h) => h.info.id === hostId)?.store.getState()
  return (
    <div role="region" aria-label={t('Requests to show a view')} className="pointer-events-none fixed right-4 bottom-4 z-50 flex flex-col gap-2 max-sm:right-3 max-sm:bottom-[calc(0.75rem+max(env(safe-area-inset-bottom),var(--keyboard-inset,0px)))] max-sm:left-3">
      {rows.map((r) => (
        <div key={r.id} role="status" className="pointer-events-auto flex w-80 items-start gap-2 rounded-lg border bg-popover p-3 text-sm shadow-lg max-sm:w-full">
          <Eye className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden />
          <p className="min-w-0 flex-1 text-[13px]">
            <span className="font-medium">{r.request.from || t('An agent')}</span>{t(' wants to show you {what}.', { what: describeView(r, (h, id) => lookup(h)?.agents[id]?.name, (h, id) => lookup(h)?.runs[id]?.title) })}
          </p>
          <div className="flex shrink-0 gap-1">
            <Button size="sm" onClick={() => app.openViewRequest(r.id)}>{t('Open')}</Button>
            <Button size="icon" variant="ghost" className="size-7" aria-label={t('Dismiss')} onClick={() => app.dismissViewRequest(r.id)}><X className="size-3.5" /></Button>
          </div>
        </div>
      ))}
    </div>
  )
}

/**
 * An account-login terminal an agent started and brought the user to (`mesh open-view --view terminal` naming it):
 * the pane the host validated, already running — the user just signs in here. Starting a login stays the device's.
 */
export function LoginTerminalDialog() {
  const app = useApp()
  const loginView = useAppState((s) => s.loginView)
  const hosts = useAppState((s) => s.hosts)
  const host = loginView ? hosts.find((h) => h.info.id === loginView.hostId) : undefined
  const close = () => app.store.setState({ loginView: undefined })
  return (
    <Dialog open={!!loginView && !!host} onOpenChange={(o) => !o && close()}>
      <DialogContent
        className="w-[min(48rem,calc(100vw-2rem))]"
        title={t('Sign in')}
        description={t('An agent started this sign-in on the host and brought you to it: follow what it shows to finish logging in.')}
      >
        {host && loginView && (
          <div className="h-72 min-h-0">
            <Suspense><TerminalView key={loginView.terminalId} host={host} loginId={loginView.terminalId} active /></Suspense>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}
