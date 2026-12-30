import { useEffect, useRef, useState } from 'react'
import type { OpenedLink } from '../../shared/api'
import { QrCode } from '@/components/qr-code'
import { Input, Textarea } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { useApp } from '@/context'
import { refusal } from '@/models'
import { takeSignInError } from '@/web/api'
import { deviceName } from '@/web/pairing'
import { codeOf } from '@/web/sign-in-link'
import { Btn, Segments } from './pages/kit'
import { t } from '@/lang'

/** How long a code works on the host's side (the pairing it seals and the relay's drop of it). */
const CODE_LIFETIME_MS = 5 * 60 * 1000

const Failed = ({ why }: { why: string }) => (why ? <p role="alert" className="text-sm break-words text-destructive">{why}</p> : null)
const Beware = ({ children }: { children: React.ReactNode }) => <p role="note" className="rounded-xl bg-needbg px-3.5 py-2.5 text-sm text-needtx">{children}</p>
const Code = ({ children }: { children: string }) => <code className="rounded-md bg-soft px-1.5 py-0.5 font-mono text-[0.9em] text-foreground">{children}</code>

/**
 * The hosted page's sign-in (docs/relay.md, "Pairing drops"): the browser reaches a host only through its relay, end to end
 * encrypted. It types a code another device shows, or shows one that another device approves; it never scans.
 */
export function HostedSignIn({ onDone, opened }: { onDone?: () => void; opened?: OpenedLink }) {
  const app = useApp()
  const signIn = app.api.browserSignIn!
  const fromLink = opened ? codeOf(opened.link) : undefined
  const [mode, setMode] = useState(fromLink ? 'enter' : 'show')
  const [relay, setRelay] = useState(fromLink?.relay ?? signIn.defaultRelay)
  const [foreign, setForeign] = useState<{ link: string; relay: string }>()
  const [error, setError] = useState(() => takeSignInError() ?? '')
  const [busy, setBusy] = useState(false)

  function add(link: string) {
    setBusy(true)
    setError('')
    app.addHost({ link, deviceName: deviceName() }).then(() => onDone?.(), (e: unknown) => setError(refusal(e))).finally(() => setBusy(false))
  }
  function submit(text: string) {
    const t = text.trim()
    if (!t) return
    // A link someone sent would sign this browser in to their host: a raw pairing link, and one for another relay than
    // this page's, sign in only on a second press.
    const raw = t.startsWith('agentmesh://pair')
    const parsed = raw ? undefined : codeOf(t)
    let other = parsed?.relay && parsed.relay !== signIn.defaultRelay ? parsed.relay : ''
    if (raw) {
      try {
        other = new URL(t).searchParams.get('r') ?? ''
      } catch {
        other = ''
      }
    }
    if (parsed?.relay && parsed.relay !== relay) setRelay(parsed.relay)
    if ((raw || other) && foreign?.link !== t) return setForeign({ link: t, relay: other })
    setForeign(undefined)
    add(raw || parsed ? t : `#${new URLSearchParams({ pair: t, r: relay })}`)
  }

  return (
    <div className="flex flex-col gap-5">
      {fromLink && <Beware>{t('This page was opened with a sign-in code for the relay {relay}. Sign in only if it came from your own device just now: a code someone sent you signs this browser in to their host.', { relay: fromLink.relay })}</Beware>}
      {foreign && !fromLink && <Beware>{foreign.relay ? t('This is a sign-in for the relay {relay}. Sign in only if it came from your own device just now: one someone sent you signs this browser in to their host. Press Sign in again to go on.', { relay: foreign.relay }) : t('This is a sign-in link. Sign in only if it came from your own device just now: one someone sent you signs this browser in to their host. Press Sign in again to go on.')}</Beware>}
      {!fromLink && <p className="text-muted-foreground">{t('On your computer, open agent-mesh, choose Phone, then “iPhone or browser”, and scan its code with this device’s camera. Or use a code here.')}</p>}
      <Segments label={t("How to sign in")} options={[['show', t('Show a code')], ['enter', t('Enter a code')]]} value={mode} onPick={setMode} />
      {mode === 'show' ? <ShowCode relay={relay} onLink={add} onError={setError} /> : <EnterCode initial={fromLink?.code} busy={busy} onCode={submit} />}
      <Failed why={error} />
      <details className="text-sm text-muted-foreground">
        <summary className="cursor-pointer coarse:py-3">{t('Relay')}</summary>
        <div className="pt-2"><Field label={t("Relay address")} hint={t('The relay your computer uses. Leave it unless you run your own.')}><Input value={relay} onChange={(e) => setRelay(e.target.value.trim())} autoCapitalize="none" spellCheck={false} /></Field></div>
      </details>
    </div>
  )
}

function EnterCode({ initial, busy, onCode }: { initial?: string; busy: boolean; onCode: (text: string) => void }) {
  const [code, setCode] = useState(initial ?? '')
  return (
    <form className="flex flex-col gap-4" onSubmit={(e) => (e.preventDefault(), onCode(code))}>
      <Field label={t("Code")} hint={t('Get it from a computer or phone that already uses agent-mesh: open Hosts, its list of your computers, and choose to show a browser code. Or run mesh pair-browser on your computer. A full link works too.')}>
        <Input required autoFocus value={code} onChange={(e) => setCode(e.target.value)} placeholder="XXXX-XXXX-XXXX-XXXX" autoComplete="off" autoCapitalize="characters" spellCheck={false} className="h-12 font-mono text-lg placeholder:text-base" />
      </Field>
      <Btn main type="submit" disabled={busy} className="h-11">{busy ? t('Signing in…') : t('Sign in')}</Btn>
    </form>
  )
}

/** This browser's own code: it waits on the relay until another device approves it, or it expires. */
function ShowCode({ relay, onLink, onError }: { relay: string; onLink: (link: string) => void; onError: (e: string) => void }) {
  const signIn = useApp().api.browserSignIn!
  const [code, setCode] = useState<{ code: string; link: string }>()
  const [over, setOver] = useState(false)
  const [round, setRound] = useState(0)
  // The latest callbacks, so that the parent drawing again makes no new code.
  const cb = useRef({ onLink, onError })
  cb.current = { onLink, onError }
  useEffect(() => {
    let live = true
    setOver(false)
    void (async () => {
      try {
        const c = await signIn.newCode()
        const link = await signIn.browserLink(c, relay)
        if (!live) return
        const until = Date.now() + CODE_LIFETIME_MS
        setCode({ code: c, link })
        while (live && Date.now() < until) {
          const got = await signIn.readCode(c, relay, 25)
          if (got && live) return cb.current.onLink(got)
        }
        if (live) setOver(true)
      } catch (e) {
        if (live) setOver(true)
        if (live) cb.current.onError(refusal(e))
      }
    })()
    return () => void (live = false)
  }, [signIn, relay, round])
  if (over) return <Btn onClick={() => (onError(''), setRound((r) => r + 1))} className="self-start">{t('Show a new code')}</Btn>
  return (
    <div className="flex flex-col items-center gap-4">
      {code ? <QrCode text={code.link} label={t("This browser’s sign-in code")} className="size-[min(260px,70vw)] rounded-xl" /> : <Skeleton className="size-[min(260px,70vw)] rounded-xl" />}
      <p className="min-h-7 font-mono text-xl select-all">{code?.code}</p>
      <p className="text-center text-sm text-muted-foreground">{t('On a computer or phone that already uses agent-mesh, open Hosts, its list of your computers, and enter this code, or scan this with the phone app. It works for 5 minutes.')}</p>
    </div>
  )
}

/** The page a host serves itself: its link is made on that computer. */
export function ServedSignIn() {
  const app = useApp()
  const [link, setLink] = useState('')
  const [error, setError] = useState(() => takeSignInError() ?? '')
  const [busy, setBusy] = useState(false)
  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(e) => {
        e.preventDefault()
        setBusy(true)
        setError('')
        app.addHost({ link: link.trim(), deviceName: deviceName() }).catch((err: unknown) => setError(refusal(err))).finally(() => setBusy(false))
      }}
    >
      <p className="text-muted-foreground">{t('On your computer, open agent-mesh, choose Phone, then “iPhone or browser”, and scan its code with this device’s camera.')}</p>
      <p className="text-sm text-muted-foreground">{t('No window there? Run `mesh pair --web` in a terminal and open the link it prints here, or paste it below. It works once.').split('`').map((part, i) => (i % 2 ? <Code key={i}>{part}</Code> : part))}</p>
      <Field label={t('Sign-in link')}><Textarea required autoFocus rows={3} value={link} onChange={(e) => setLink(e.target.value)} placeholder={`${location.origin}/#pair=amp_…`} autoCapitalize="none" spellCheck={false} className="font-mono text-[13px]" /></Field>
      <Failed why={error} />
      <Btn main type="submit" disabled={busy} className="h-11">{busy ? t('Signing in…') : t('Sign in')}</Btn>
    </form>
  )
}
