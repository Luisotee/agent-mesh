import { BellRing } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useApp, useHostState } from '@/context'
import type { HostRuntime } from '@/model'
import { disablePush, enablePush, pushState, sendTestPush, type PushState } from '@/web/push'
import { Btn, Row, useAct } from './kit'
import { en, t, tr } from '@/lang'

const WHY: Partial<Record<PushState, string>> = {
  unsupported: en('This browser has no web push. On an iPhone or iPad, add the page to the Home Screen first.'),
  blocked: en('Notifications are blocked for this site: allow them in the browser’s settings.'),
}

/** Notifications of a computer in this browser while the page is closed: off until the user turns them on here. */
export function PushRow({ host }: { host: HostRuntime }) {
  const key = useHostState(host, (s) => s.daemon?.vapidPublicKey ?? '')
  // Each computer of the hosted page pushes through a registration of its own.
  const own = useApp().api.browserSignIn ? host.info.id : ''
  const [state, setState] = useState<PushState>() // lang:ok: type
  const { busy, act } = useAct()
  const look = () => pushState(key, own).catch(() => 'unsupported' as const).then(setState)
  useEffect(() => void look(), [key])
  const run = (call: () => Promise<unknown>, done?: string) => act(() => call().finally(look), done)
  return (
    <Row
      icon={BellRing}
      name={t('Notify this browser')}
      lines={[t('With the page closed too. The browser’s push service sees when one is sent, never what it says.')]}
      wrong={state && (WHY[state] ? tr(WHY[state]) : key ? undefined : t('{name} can’t push to a browser: its log says why.', { name: host.info.name }))}
      actions={
        state === 'on'
          ? <><Btn disabled={busy} onClick={() => run(() => sendTestPush(host.client), t('A test notification was sent'))}>{t('Send a test')}</Btn><Btn disabled={busy} onClick={() => run(() => disablePush(host.client, key, own))}>{t('Turn off')}</Btn></>
          : <Btn disabled={busy || state !== 'off' || !key} onClick={() => run(() => enablePush(host.client, key, own))}>{t('Turn on')}</Btn>
      }
    />
  )
}
