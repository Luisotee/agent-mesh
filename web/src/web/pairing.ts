import { createClient, type Transport } from '@connectrpc/connect'
import { PairingService } from '../gen/agentmesh/v1/pairing_pb'
import type { WebHost } from './host'
import { t } from '@/lang'

/**
 * The one-time pairing token (`amp_...`) in what a person pasted: the token itself, the web link `mesh pair --web`
 * prints (`http://127.0.0.1:47600/#pair=amp_...`), or a pairing link (`agentmesh://pair?...&t=amp_...`).
 */
export function pairingToken(input: string): string | undefined {
  return /amp_[A-Za-z0-9_-]{16,}/.exec(input)?.[0]
}

/** What a sign-in is called in the host's device list. */
export function deviceName(ua: string = navigator.userAgent): string {
  // lang:ok: OS and browser names
  const os = /Android/.test(ua) ? 'Android' : /iPhone|iPad/.test(ua) ? 'iOS' : /Windows/.test(ua) ? 'Windows' : /Mac OS X/.test(ua) ? 'macOS' : /Linux/.test(ua) ? 'Linux' : ''
  // lang:ok: OS and browser names
  const browser = /Edg\//.test(ua) ? 'Edge' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : 'Browser'
  return `${browser}${os ? ` on ${os}` : ''}`
}

/**
 * Redeems a pairing token with the host and keeps the device token it gets. The pairing service needs no token (the
 * one-time token is the credential): `transport` is a token-free one to the page's own origin, which `api.ts` makes, so
 * that file stays the one place the web client reaches the network.
 */
export async function signIn(host: WebHost, transport: Transport, input: string, name: string = deviceName()): Promise<void> {
  const token = pairingToken(input)
  if (!token) throw new Error(t('That is not a pairing link: it has no pairing token (amp_…). Make one with `mesh pair --web`.'))
  const svc = createClient(PairingService, transport)
  const res = await svc.redeemPairing({ token, deviceName: name })
  host.signedIn(res.deviceToken, res.hostName)
}
