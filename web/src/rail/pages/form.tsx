import { useId, useState } from 'react'
import { create } from 'zustand'
import { Checkbox } from '@/components/ui/choice'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input, Select, Textarea } from '@/components/ui/input'
import { refusal } from '@/models'
import { Toggle } from '../parts/form'
import { Btn, Segments } from './kit'
import { t } from '@/lang'

/** The values of a form by their fields' keys. */
export class Values {
  constructor(private readonly by: Record<string, string | boolean | string[]>) {}
  raw = (k: string) => (typeof this.by[k] === 'string' ? (this.by[k] as string) : '')
  /** Without the space round it. */
  text = (k: string) => this.raw(k).trim()
  /** The lines that hold something. */
  lines = (k: string) => this.raw(k).split('\n').map((l) => l.trim()).filter(Boolean)
  /** Words with commas or spaces between them. */
  words = (k: string) => this.raw(k).split(/[\s,]+/).filter(Boolean)
  on = (k: string) => this.by[k] === true
  many = (k: string) => (Array.isArray(this.by[k]) ? (this.by[k] as string[]) : [])
}

type Options = readonly (readonly [value: string, name: string])[]
interface Common { key: string; label: string; hint?: string; locked?: boolean; /** Shown only while this holds. */ when?: (v: Values) => boolean }
export type FormField =
  | (Common & { kind: 'line' | 'secret'; value?: string; placeholder?: string; number?: boolean })
  | (Common & { kind: 'text'; value?: string; rows?: number; placeholder?: string; mono?: boolean })
  | (Common & { kind: 'segments' | 'pick'; value?: string; options: Options })
  | (Common & { kind: 'switch'; value?: boolean })
  | (Common & { kind: 'many'; value?: string[]; options: Options })
  | { kind: 'note'; text: string; link?: { label: string; url: string }; when?: (v: Values) => boolean }
export interface FormSpec {
  title: string
  /** What the title does not say. */
  about?: string
  verb: string
  danger?: boolean
  fields: FormField[]
  /** Makes the change, or throws why the values are not right yet; the dialog closes when it was taken. */
  run: (v: Values) => Promise<unknown>
}

const opened = create<{ form?: FormSpec; n: number }>(() => ({ n: 0 }))
/** Opens a form in a dialog. */
export const openForm = (form: FormSpec) => opened.setState((s) => ({ form, n: s.n + 1 }))

export function Forms() {
  const { form, n } = opened()
  return (
    <Dialog open={!!form} onOpenChange={(o) => !o && opened.setState({ form: undefined })}>
      {form && <Fields key={n} form={form} onDone={() => opened.getState().n === n && opened.setState({ form: undefined })} />}
    </Dialog>
  )
}

function Fields({ form, onDone }: { form: FormSpec; onDone: () => void }) {
  const [by, setBy] = useState<Record<string, string | boolean | string[]>>(() => Object.fromEntries(form.fields.flatMap((f) => (f.kind === 'note' ? [] : [[f.key, f.value ?? (f.kind === 'switch' ? false : f.kind === 'many' ? [] : f.kind === 'segments' || f.kind === 'pick' ? (f.options[0]?.[0] ?? '') : '')] as const]))))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const values = new Values(by)
  const set = (k: string, v: string | boolean | string[]) => setBy((s) => ({ ...s, [k]: v }))
  const shown = form.fields.filter((f) => !f.when || f.when(values))
  const first = shown.find((f) => f.kind !== 'note' && !f.locked)
  return (
    <DialogContent title={form.title} description={form.about}>
      <form
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault()
          if (busy) return
          setBusy(true)
          setError('')
          Promise.resolve().then(() => form.run(values)).then(onDone, (err: unknown) => (setError(refusal(err)), setBusy(false)))
        }}
      >
        {shown.map((f, i) => <OneField key={f.kind === 'note' ? `note-${i}` : f.key} field={f} value={f.kind === 'note' ? '' : by[f.key]!} set={(v) => f.kind !== 'note' && set(f.key, v)} first={f === first} />)}
        {error && <p role="alert" className="text-sm break-words text-destructive">{error}</p>}
        <div className="flex justify-end gap-2">
          <Btn onClick={onDone}>{t('Cancel')}</Btn>
          <Btn type="submit" main={!form.danger} danger={form.danger} disabled={busy}>{form.verb}</Btn>
        </div>
      </form>
    </DialogContent>
  )
}

function OneField({ field: f, value, set, first }: { field: FormField; value: string | boolean | string[]; set: (v: string | boolean | string[]) => void; first: boolean }) {
  const id = useId()
  if (f.kind === 'note')
    return <p className="text-sm break-words text-muted-foreground">{f.text}{f.link && <> <a href={f.link.url} target="_blank" rel="noreferrer" className="text-foreground underline underline-offset-2">{f.link.label}</a></>}</p>
  const about = f.hint ? { 'aria-describedby': `${id}-hint` } : {}
  if (f.kind === 'switch')
    return (
      <div className="flex items-center gap-4">
        <label htmlFor={id} className="flex min-w-0 flex-1 cursor-pointer flex-col text-[15px] font-medium">{f.label}{f.hint && <span id={`${id}-hint`} className="text-sm font-normal text-muted-foreground">{f.hint}</span>}</label>
        <Toggle id={id} on={value === true} onChange={set} disabled={f.locked} {...about} />
      </div>
    )
  const many = Array.isArray(value) ? value : []
  const text = typeof value === 'string' ? value : ''
  const named = f.kind === 'segments' || f.kind === 'many'
  return (
    <div className="flex flex-col gap-1.5">
      {named ? <span className="text-sm font-medium">{f.label}</span> : <label htmlFor={id} className="text-sm font-medium">{f.label}</label>}
      {f.kind === 'segments' && <Segments label={f.label} options={f.options} value={text} onPick={set} disabled={f.locked} />}
      {f.kind === 'pick' && <Select id={id} value={text} disabled={f.locked} onChange={(e) => set(e.target.value)} {...about}>{f.options.map(([v, n]) => <option key={v} value={v}>{n}</option>)}</Select>}
      {(f.kind === 'line' || f.kind === 'secret') && <Input id={id} autoFocus={first} type={f.kind === 'secret' ? 'password' : 'text'} inputMode={f.number ? 'decimal' : undefined} autoComplete="off" autoCapitalize="none" spellCheck={false} readOnly={f.locked} placeholder={f.placeholder} value={text} onChange={(e) => set(e.target.value)} {...about} />}
      {f.kind === 'text' && <Textarea id={id} autoFocus={first} rows={f.rows ?? 5} readOnly={f.locked} placeholder={f.placeholder} value={text} onChange={(e) => set(e.target.value)} className={f.mono ? 'font-mono text-[13px]' : undefined} {...about} />}
      {f.kind === 'many' && (
        <div role="group" aria-label={f.label} className="flex flex-wrap gap-x-5 gap-y-1">
          {f.options.map(([v, n]) => <label key={v} className="flex cursor-pointer items-center gap-2 text-[15px] coarse:min-h-11"><Checkbox checked={many.includes(v)} disabled={f.locked} onCheckedChange={(on) => set(on ? [...many, v] : many.filter((x) => x !== v))} />{n}</label>)}
        </div>
      )}
      {f.hint && <p id={`${id}-hint`} className="text-[13px] text-muted-foreground">{f.hint}</p>}
    </div>
  )
}
