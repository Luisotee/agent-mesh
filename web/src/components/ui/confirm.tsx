import { useState } from 'react'
import { Button } from './button'
import { Dialog, DialogContent } from './dialog'
import { t, tr } from '@/lang'

/** A yes-or-no question before something that can't be taken back (Stop, Retire): the action's failure shows in it. */
export function ConfirmDialog({ open, onOpenChange, title, description, action, run, notes }: { open: boolean; onOpenChange: (open: boolean) => void; title: string; description: string; action: string; run: () => Promise<unknown>; notes?: (res: unknown) => string[] }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  // What the action left undone (a warning from the host): shown in place of the question, until the user closes it.
  const [left, setLeft] = useState<string[]>([]) // lang:ok: generic type
  async function go() {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      const lines = notes ? notes(await run()) : []
      if (lines.length > 0) {
        setLeft(lines)
        return
      }
      onOpenChange(false)
    } catch (e) {
      setError(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Dialog open={open} onOpenChange={(o) => { onOpenChange(o); if (!o) { setError(''); setLeft([]) } }}>
      <DialogContent title={title} description={description}>
        {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
        {left.length > 0 ? (
          <div role="status" className="grid gap-2 text-xs">
            <p>{t('Done, with work left undone (nothing was refused):')}</p>
            <ul className="list-disc pl-4">{left.map((l) => <li key={l}>{tr(l)}</li>)}</ul>
            <div className="flex justify-end"><Button variant="ghost" onClick={() => onOpenChange(false)}>{t('Close')}</Button></div>
          </div>
        ) : (
          <div className="flex justify-end gap-2">
            <Button variant="ghost" onClick={() => onOpenChange(false)}>{t('Cancel')}</Button>
            <Button variant="destructive" disabled={busy} onClick={() => void go()}>{action}</Button>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}
