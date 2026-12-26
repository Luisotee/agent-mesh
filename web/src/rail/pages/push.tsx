import { BellRing, MonitorSmartphone } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useApp, useHostState } from '@/context'
import type { HostRuntime } from '@/model'
import { askIdle, idleAccess, type IdleAccess } from '@/web/presence'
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

/**
 * Lets the browser say the user is at the computer while the page is behind, so the phone waits. Asked only by this
 * button, and nothing where the browser can't.
 */
export function IdleRow() {
  const [access, setAccess] = useState<IdleAccess>('unsupported') // lang:ok: type
  const { busy, act } = useAct()
  const look = () => void idleAccess().then(setAccess)
  useEffect(look, [])
  if (access === 'unsupported' || !matchMedia('(pointer: fine)').matches) return null // lang:ok: a media query
  return (
    <Row
      icon={MonitorSmartphone}
      name={t('Notice when I am at this computer')}
      lines={[t('Your phone then waits while you work in other programs too. The host is told only that you are here.')]}
      wrong={access === 'denied' ? t('Blocked for this site: allow it in the browser’s settings.') : undefined}
      actions={access === 'granted' ? <span className="text-sm text-muted-foreground">{t('On')}</span> : <Btn disabled={busy || access === 'denied'} onClick={() => act(() => askIdle().finally(look))}>{t('Turn on')}</Btn>}
    />
  )
}
