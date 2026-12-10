import { useEffect, useState } from 'react'
import { Button } from '@/components/ui/button'
import { useHostState } from '@/context'
import type { HostRuntime } from '@/model'
import { disablePush, enablePush, pushState, sendTestPush, type PushState } from '@/web/push'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))

/**
 * "Notify this browser" (the web client's Settings › Notifications): the host pushes what it marks `notify` to this
 * browser while the page is closed. Off until the user turns it on here, one browser at a time.
 */
export function BrowserNotify({ host }: { host: HostRuntime }) {
  const key = useHostState(host, (s) => s.daemon?.vapidPublicKey ?? '')
  const [state, setState] = useState<PushState>()
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState('')
  const [error, setError] = useState('')
  useEffect(() => {
    void pushState(key).then(setState, () => setState('unsupported'))
  }, [key])
  async function run(act: () => Promise<unknown>, done = '') {
    setBusy(true)
    setError('')
    setNote('')
    try {
      await act()
      setNote(done)
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
      setState(await pushState(key).catch(() => 'unsupported' as const))
    }
  }
  return (
    <div className="grid items-start gap-x-6 gap-y-2 border-b px-4 py-3 md:grid-cols-[minmax(0,1fr)_minmax(0,20rem)]" data-setting="web.push">
      <div className="flex min-w-0 flex-col gap-1">
        <span className="text-[13px] font-medium">Notify this browser</span>
        <p className="text-xs text-muted-foreground">
          What the host marks to notify comes to this browser with the page closed. It goes through your browser's push service (Google's, Apple's or Mozilla's), which sees when a push is sent and how big it is, and never what it says: that is encrypted for this browser. Off until you turn it on, here only.
          {state === 'unsupported' && ' This browser has no web push (on an iPhone or iPad, add the app to the Home Screen first).'}
          {state === 'blocked' && ' Notifications are blocked for this site: allow them in the browser\'s site settings first.'}
          {state !== 'unsupported' && !key && ' This host has no push key, so it can\'t push to a browser (its log says why).'}
        </p>
      </div>
      <div className="flex min-w-0 flex-col items-start gap-1.5 md:items-end">
        <div className="flex gap-2">
          {state === 'on' ? (
            <>
              <Button size="sm" variant="ghost" disabled={busy} onClick={() => void run(() => sendTestPush(host.client), 'A test notification was sent.')}>Send a test</Button>
              <Button size="sm" variant="secondary" disabled={busy} onClick={() => void run(() => disablePush(host.client))}>Turn off</Button>
            </>
          ) : (
            <Button size="sm" disabled={busy || !state || state === 'unsupported' || state === 'blocked' || !key} onClick={() => void run(() => enablePush(host.client, key))}>Turn on</Button>
          )}
        </div>
        {note && <p role="status" className="text-xs text-muted-foreground">{note}</p>}
        {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      </div>
    </div>
  )
}
