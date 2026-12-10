import { useState } from 'react'
import { Button } from '@/components/ui/button'
import { Field } from '@/components/ui/label'
import { Textarea } from '@/components/ui/input'
import { useApp } from '@/context'
import { takeSignInError } from '@/web/api'
import { deviceName } from '@/web/pairing'

/**
 * The browser's first screen: signing this browser in to the host that served the page. A link from `mesh pair --web`
 * opens the page already signed in; this form is for one that was copied instead (or that did not work).
 */
export function WebSignIn() {
  const app = useApp()
  const [link, setLink] = useState('')
  // Why the link the page was opened with failed, once.
  const [error, setError] = useState(() => takeSignInError() ?? '')
  const [busy, setBusy] = useState(false)
  async function submit(e: React.FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await app.addHost({ name: '', kind: 'pair', link: link.trim(), deviceName: deviceName() })
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <form onSubmit={submit} className="flex flex-col gap-3">
      <p className="text-[13px] text-muted-foreground">
        This browser is not signed in to this agent-mesh host. On the machine where meshd runs, make a sign-in link with <code className="font-mono">mesh pair --web</code> and open it here, or paste it below. The link works once, for a few minutes; the host lists this browser among its paired devices, where you can revoke it.
      </p>
      <Field label="Sign-in link">
        <Textarea required autoFocus value={link} onChange={(e) => setLink(e.target.value)} placeholder="http://127.0.0.1:47600/#pair=amp_…" spellCheck={false} />
      </Field>
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      <Button type="submit" disabled={busy}>Sign in</Button>
    </form>
  )
}
