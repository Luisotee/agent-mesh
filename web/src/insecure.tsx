import { createRoot } from 'react-dom/client'
import { t } from './lang'

/** agent-mesh's own hosted page (`relay.HostedWebURL`), which reaches a host through its relay. */
const HOSTED = 'https://agent-mesh.luisotee.com/app/'

/**
 * Over plain HTTP at any address but the computer's own, a browser gives a page no `crypto` to sign in and send with, and
 * the host refuses its calls: the page says so, and where to go, instead of staying blank. `hosted`: it is no host's own page.
 */
export function saidInsecure(root: HTMLElement, hosted = false): boolean {
  if (window.isSecureContext) return false
  const ways: [string, string][] = hosted
    ? [[t('Open it over HTTPS:'), `https://${location.hostname}${location.pathname}`]]
    : [[t('On that computer, open:'), `http://localhost${location.port && `:${location.port}`}/`], [t('On any other device, open this and sign in with a code:'), HOSTED]]
  createRoot(root).render(
    <main className="mx-auto flex min-h-dvh max-w-lg flex-col justify-center gap-4 p-6 text-[15px] leading-[23px]">
      <h1 className="text-xl font-bold">{t('agent-mesh can’t run at this address')}</h1>
      <p>{t('A browser runs it only over HTTPS, or on the computer it is installed on.')}</p>
      {ways.map(([say, url]) => (
        <p key={url}>{say}<br /><a href={url} className="font-semibold break-all underline">{url}</a></p>
      ))}
    </main>,
  )
  return true
}
