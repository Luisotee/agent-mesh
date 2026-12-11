import { useEffect, useState } from 'react'
import type { UpdateStatus } from '../../shared/api'
import { Button } from '@/components/ui/button'
import { useApp } from '@/context'

const say = (e: unknown) => (e instanceof Error ? e.message : String(e))

/**
 * The app's own version and update: the version it runs, a Check for updates button on Electron (the same
 * verified check the automatic one runs), and a restart or download link once one is found. The browser hides
 * the check (it has no updater) and the version when it doesn't know it.
 */
export function AppUpdate() {
  const app = useApp()
  const updater = app.api.update
  const electron = app.api.platform === 'electron'
  const [status, setStatus] = useState<UpdateStatus | undefined>(undefined)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    if (!updater) return
    let live = true
    void updater.status().then((s) => live && setStatus(s), () => {})
    return () => {
      live = false
    }
  }, [updater])

  async function check() {
    if (busy || !updater) return
    setBusy(true)
    setError('')
    try {
      setStatus(await updater.check())
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }

  async function restart() {
    if (!updater) return
    setError('')
    try {
      await updater.restart()
    } catch (e) {
      setError(say(e))
    }
  }

  if (!updater) return null

  const version = status?.version ?? ''
  if (!electron && !version) return null
  // The browser and a dev copy have no check to run: a version line only, and no "up to date" they can't know.
  const canCheck = electron && (status?.canCheck ?? false)
  const found = status?.downloaded ?? status?.available
  return (
    <div className="rounded-lg border bg-card px-4 py-3" data-setting="app.version">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <span className="text-[13px] font-medium">App {version ? `version ${version}` : 'version unknown'}</span>
        {canCheck && (
          <Button size="sm" variant="outline" disabled={busy || status?.checking} onClick={() => void check()}>
            {busy || status?.checking ? 'Checking…' : 'Check for updates'}
          </Button>
        )}
        {electron && status?.downloaded && (
          <Button size="sm" onClick={() => void restart()}>
            Restart to update
          </Button>
        )}
        {electron && !status?.downloaded && status?.url && (
          <Button size="sm" variant="outline" onClick={() => app.api.openExternal(status.url!)}>
            Download {found ?? 'update'}
          </Button>
        )}
      </div>
      {(electron || error || status?.error) && (
        <p className="mt-1 text-xs text-muted-foreground" role="status">
          {error || status?.error || (status?.downloaded
            ? `${status.downloaded} is downloaded and installs when the app quits.`
            : status?.available
              ? status.url
                ? `Version ${status.available} is out.`
                : `Version ${status.available} is available.`
              : status
                ? status.canCheck ? 'Up to date.' : "This copy doesn't check for updates."
                : 'Reading the version…')}
        </p>
      )}
    </div>
  )
}
