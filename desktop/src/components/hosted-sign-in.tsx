import { useEffect, useRef, useState } from 'react'
import type { OpenedLink } from '../../shared/api'
import { Button } from '@/components/ui/button'
import { Field } from '@/components/ui/label'
import { Input } from '@/components/ui/input'
import { useApp } from '@/context'
import { takeSignInError } from '@/web/api'
import { codeOf } from '@/web/sign-in-link'
import { deviceName } from '@/web/pairing'
import { QrCode } from './qr-code'

/** How long a code works on the host's side (the pairing it seals and the relay's drop of it). */
const CODE_LIFETIME_MS = 5 * 60 * 1000

/**
 * The hosted web client's sign-in (docs/relay.md, "Pairing drops"): this browser reaches a host only through its
 * relay, end to end encrypted, and signs in with a code. Either a phone (or any signed-in app) shows a code that this
 * browser types, or this browser shows a code that the phone approves. The browser never scans: the phone scans.
 */
export function HostedSignIn({ onDone, opened }: { onDone?: () => void; opened?: OpenedLink }) {
  const app = useApp()
  const signIn = app.api.browserSignIn!
  const fromLink = opened ? codeOf(opened.link) : undefined
  const [mode, setMode] = useState<'show' | 'enter'>(fromLink ? 'enter' : 'show')
  const [relay, setRelay] = useState(fromLink?.relay ?? signIn.defaultRelay)
  const [pastedForeign, setPastedForeign] = useState<{ link: string; relay: string } | undefined>(undefined)
  const [error, setError] = useState(() => takeSignInError() ?? '')
  const [busy, setBusy] = useState(false)

  async function add(link: string) {
    setBusy(true)
    setError('')
    try {
      await app.addHost({ name: '', kind: 'pair', link, deviceName: deviceName() })
      onDone?.()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  function submit(text: string) {
    const t = text.trim()
    if (!t) return
    // A raw pairing link signs in as is (redeem reads it directly) — but a link someone sent would sign this
    // browser in to their host, so it gets the same warning and second confirm as a pasted code link.
    if (t.startsWith('agentmesh://pair')) {
      if (pastedForeign?.link !== t) {
        let linkRelay = ''
        try {
          linkRelay = new URL(t).searchParams.get('r') ?? ''
        } catch {
          linkRelay = ''
        }
        setPastedForeign({ link: t, relay: linkRelay })
        return
      }
      setPastedForeign(undefined)
      void add(t)
      return
    }
    // A pasted full link (the QR code's `#pair=<code>&r=<relay>`) signs in as is; a typed code rides this relay.
    const parsed = codeOf(t)
    if (parsed) {
      // A pasted link for another relay than this build's default signs this browser in to whoever made it:
      // show the same warning an opened link gets, and sign in only on a second confirm.
      if (parsed.relay && parsed.relay !== signIn.defaultRelay) {
        if (pastedForeign?.link !== t) {
          setPastedForeign({ link: t, relay: parsed.relay })
          if (parsed.relay !== relay) setRelay(parsed.relay)
          return
        }
        setPastedForeign(undefined)
        if (parsed.relay !== relay) setRelay(parsed.relay)
        void add(t)
        return
      }
      setPastedForeign(undefined)
      if (parsed.relay && parsed.relay !== relay) setRelay(parsed.relay)
      void add(t)
      return
    }
    setPastedForeign(undefined)
    void add(`#${new URLSearchParams({ pair: t, r: relay })}`)
  }

  return (
    <div className="flex flex-col gap-3">
      <p className="text-[13px] text-muted-foreground">
        This page reaches your agent-mesh hosts through a relay, encrypted end to end: the relay can't read what passes. Sign in with a code from a device that is already signed in (the phone app's or the desktop app's "Sign in a browser", or <code className="font-mono">mesh pair-browser</code> on the host).
      </p>
      {fromLink && (
        <p role="note" className="rounded-md border border-state-needs p-2 text-xs">
          This page was opened with a sign-in code for the relay {fromLink.relay}. Sign in only if the code came from your own phone or computer just now: a code someone sent you would sign this browser in to their host.
        </p>
      )}
      {pastedForeign && !fromLink && (
        <p role="note" className="rounded-md border border-state-needs p-2 text-xs">
          You pasted a sign-in{pastedForeign.relay ? ` for the relay ${pastedForeign.relay}` : ' link'}. Sign in only if it came from your own phone or computer just now: a code or link someone sent you would sign this browser in to their host. Press Sign in again to confirm.
        </p>
      )}
      <div role="tablist" className="flex flex-wrap gap-1">
        {(
          [
            ['show', 'Show a code'],
            ['enter', 'Enter a code'],
          ] as const
        ).map(([m, label]) => (
          <Button key={m} role="tab" aria-selected={mode === m} variant={mode === m ? 'secondary' : 'ghost'} size="sm" onClick={() => setMode(m)}>
            {label}
          </Button>
        ))}
      </div>
      {mode === 'show' && <ShowCode relay={relay} onLink={(link) => void add(link)} onError={setError} />}
      {mode === 'enter' && <EnterCode initial={fromLink?.code} busy={busy} onCode={submit} />}
      <details className="text-xs text-muted-foreground">
        <summary className="cursor-pointer coarse:py-3">Relay</summary>
        <Field label="Relay address" hint="The relay your hosts use (meshd --relay-url). A code this browser shows must be approved by a host on the same relay.">
          <Input value={relay} onChange={(e) => setRelay(e.target.value.trim())} spellCheck={false} />
        </Field>
      </details>
      {error && <p role="alert" className="text-xs break-words text-destructive">{error}</p>}
    </div>
  )
}

function EnterCode({ initial, busy, onCode }: { initial?: string; busy: boolean; onCode: (text: string) => void }) {
  const [code, setCode] = useState(initial ?? '')
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault()
        onCode(code)
      }}
      className="flex flex-col gap-3"
    >
      <Field label="Code" hint="16 letters and digits, as the other device shows them — or paste the full sign-in link. A code works once, for 5 minutes.">
        <Input required autoFocus value={code} onChange={(e) => setCode(e.target.value)} placeholder="XXXX-XXXX-XXXX-XXXX" autoComplete="off" spellCheck={false} className="font-mono uppercase" />
      </Field>
      <Button type="submit" disabled={busy}>Sign in</Button>
    </form>
  )
}

/** This browser's own code, as a QR code a phone scans: waits on the relay until a phone approves it, or it expires. */
function ShowCode({ relay, onLink, onError }: { relay: string; onLink: (link: string) => void; onError: (e: string) => void }) {
  const app = useApp()
  const signIn = app.api.browserSignIn!
  const [code, setCode] = useState<{ code: string; link: string; until: number }>()
  const [round, setRound] = useState(0)
  // The latest callbacks, so a re-render of the parent doesn't make a new code.
  const cb = useRef({ onLink, onError })
  cb.current = { onLink, onError }
  useEffect(() => {
    let live = true
    void (async () => {
      try {
        const c = await signIn.newCode()
        const link = await signIn.browserLink(c, relay)
        if (!live) return
        const until = Date.now() + CODE_LIFETIME_MS
        setCode({ code: c, link, until })
        while (live && Date.now() < until) {
          const got = await signIn.readCode(c, relay, 25)
          if (got && live) return cb.current.onLink(got)
        }
        if (live) setCode(undefined)
      } catch (e) {
        if (live) cb.current.onError(e instanceof Error ? e.message : String(e))
      }
    })()
    return () => {
      live = false
    }
  }, [signIn, relay, round])
  if (!code) return <Button variant="secondary" onClick={() => setRound((r) => r + 1)}>Show a new code</Button>
  return (
    <div className="flex flex-col items-center gap-2">
      <QrCode text={code.link} label="This browser's sign-in code" />
      <p className="font-mono text-lg tracking-wider">{code.code}</p>
      <p className="text-xs text-muted-foreground">
        On your phone, open agent-mesh, then the host's "Sign in a browser", and scan this code (or type it). Approve it only if you are the one using this browser. It works for 5 minutes.
      </p>
    </div>
  )
}
