import { useState } from 'react'
import { create } from 'zustand'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { refusal } from '@/models'
import { Action } from './parts/bits'
import { t } from '@/lang'

/** A question over the page: a yes or no before something is lost, or one line of text. */
interface Question {
  title: string
  text?: string
  /** The action's name, on its button. */
  action: string
  danger?: boolean
  /** Asks for a line of text, starting from this one. */
  line?: { label: string; value: string }
  run(line: string): Promise<unknown>
}

const asked = create<{ q?: Question }>(() => ({}))
export const ask = (q: Question) => asked.setState({ q })

export function Asked() {
  const q = asked((s) => s.q)
  return (
    <Dialog open={!!q} onOpenChange={(o) => !o && asked.setState({ q: undefined })}>
      {q && <Form key={q.title + q.line?.value} q={q} />}
    </Dialog>
  )
}

function Form({ q }: { q: Question }) {
  const [line, setLine] = useState(q.line?.value ?? '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const close = () => asked.setState({ q: undefined })
  return (
    <DialogContent title={q.title} description={q.text} className="rounded-2xl">
      <form
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault()
          if (busy || (q.line && !line.trim())) return
          setBusy(true)
          q.run(line.trim()).then(close, (err: unknown) => (setError(refusal(err)), setBusy(false)))
        }}
      >
        {q.line && <Input aria-label={q.line.label} autoFocus value={line} onChange={(e) => setLine(e.target.value)} onFocus={(e) => e.target.select()} className="h-11 rounded-xl text-[15px]" />}
        {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        <div className="flex justify-end gap-2">
          <Action onClick={close}>{t('Cancel')}</Action>
          <Action type="submit" fill={q.danger ? 'danger' : 'accent'} disabled={busy || (!!q.line && !line.trim())}>{q.action}</Action>
        </div>
      </form>
    </DialogContent>
  )
}
