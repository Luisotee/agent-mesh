import { Download } from 'lucide-react'
import { useState } from 'react'
import { updateDaemon } from '@/actions'
import { Button } from '@/components/ui/button'
import { useHostState } from '@/context'
import type { HostRuntime } from '@/model'
import { t, tr } from '@/lang'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))

/** "Later" is kept per version, so the next release asks again and a reloaded app doesn't nag about the same one. */
const DISMISSED_KEY = 'update-dismissed'
const dismissed = (v: string) => { try { return localStorage.getItem(DISMISSED_KEY) === v } catch { return false } }

/**
 * A newer release is out (`Hello.latest_version`, filled from the host's last check): offers to install it now. meshd
 * downloads the signed release, verifies it, installs it and restarts itself under its service manager; the app
 * reconnects by itself, and its terminals keep running. Only a released, service-managed host ever reports one.
 */
export function UpdateBanner({ host }: { host: HostRuntime }) {
  const version = useHostState(host, (s) => s.daemon?.version ?? '')
  const latest = useHostState(host, (s) => s.daemon?.latestVersion ?? '')
  const available = useHostState(host, (s) => s.daemon?.updateAvailable === true)
  const [skipped, setSkipped] = useState('')
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState('')
  const [error, setError] = useState('')
  if (!available || !latest || latest === skipped || dismissed(latest)) return null
  function later() {
    setSkipped(latest)
    try { localStorage.setItem(DISMISSED_KEY, latest) } catch { /* no storage: this window only */ }
  }
  async function go() {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      const r = await updateDaemon(host.client, { force: true })
      if (r.installing) {
        setNote(tr(r.message) || t('{version} is installing: the host restarts itself and the app reconnects.', { version: latest }))
      } else {
        setError(tr(r.lastError) || tr(r.message) || t('The host did not start the update.'))
      }
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div role="status" className="flex items-center gap-3 border-b bg-state-working/10 px-4 py-2 text-xs">
      <Download className="size-4 shrink-0" />
      <span className="min-w-0 flex-1 truncate">
        {error || note || t('agent-mesh {latest} is available (this host runs {version}).', { latest, version })}
      </span>
      <a href={`https://github.com/Luisotee/agent-mesh/releases/tag/v${latest}`} target="_blank" rel="noreferrer" className="shrink-0 text-foreground underline underline-offset-2">{t('Release notes')}</a>
      <Button size="sm" variant="outline" disabled={busy || !!note} onClick={() => void go()}>
        {busy ? t('Starting…') : t('Update now')}
      </Button>
      <Button size="sm" variant="ghost" onClick={later}>
        {t('Later')}
      </Button>
    </div>
  )
}
