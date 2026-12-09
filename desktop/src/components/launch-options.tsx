import { SlidersHorizontal } from 'lucide-react'
import { useState } from 'react'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/choice'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Field } from '@/components/ui/label'
import { Tip } from '@/components/ui/tooltip'
import { LAUNCH_FLAGS, joinArgs, splitArgs } from '@/launch-flags'
import type { HostRuntime } from '@/model'
import { StartFrom } from './start-from'

/**
 * An agent's launch options: extra arguments for its CLI, as toggles for the common flags and a field for the rest. The host
 * refuses a flag it sets itself (the model, the session, the permission mode), and its words show here. `onApply` gets the new
 * list; for a live agent that restarts it in the same conversation, for a draft it is what the first message starts with.
 */
export function LaunchOptions({ kind, value, applyLabel = 'Done', note, remember, base, disabled, onApply }: {
  kind: string
  /** The arguments now in force. */
  value: string[]
  applyLabel?: string
  /** A line under the field: what applying does. */
  note?: string
  /** A draft in a project: whether to keep the list for that project's next agents. */
  remember?: { on: boolean; set(on: boolean): void }
  /** A draft in a repo: the ref its worktree starts from (a branch, or a pull request's head); empty is the default branch. */
  base?: { host: HostRuntime; repo: string; value: string; set(v: string): void }
  disabled?: boolean
  onApply(args: string[]): Promise<void> | void
}) {
  const [open, setOpen] = useState(false)
  const flags = LAUNCH_FLAGS[kind] ?? []
  const [toggled, setToggled] = useState<string[]>([])
  const [text, setText] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  // The checkbox is the dialog's own until Apply: Cancel leaves the draft's choice as it was.
  const [keep, setKeep] = useState(false)
  const show = (v: boolean) => {
    if (v) {
      setKeep(remember?.on ?? false)
      setToggled(value.filter((a) => flags.some((f) => f.flag === a)))
      setText(joinArgs(value.filter((a) => !flags.some((f) => f.flag === a))))
      setError('')
    }
    setOpen(v)
  }
  async function apply() {
    const rest = splitArgs(text)
    if (!rest) return setError('A quote is not closed')
    setBusy(true)
    setError('')
    try {
      await onApply([...toggled, ...rest])
      remember?.set(keep)
      setOpen(false)
    } catch (e) {
      setError(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <>
      <Tip side="top" label={value.length > 0 ? `Launch options: ${joinArgs(value)}` : 'Launch options'}>
        <Button type="button" size="icon" variant="ghost" className="relative size-8" aria-label="Launch options" disabled={disabled} onClick={() => show(true)}>
          <SlidersHorizontal />
          {value.length > 0 && <span aria-hidden className="absolute top-1.5 right-1.5 size-1.5 rounded-full bg-identity" />}
        </Button>
      </Tip>
      <Dialog open={open} onOpenChange={show}>
        <DialogContent title="Launch options" description={`Extra arguments for ${kind}'s command line. The host sets the model, the session and the permission mode itself, and refuses those.`}>
          <form
            className="flex flex-col gap-3"
            onSubmit={(e) => {
              e.preventDefault()
              // The dialog is a portal inside the composer's form in the React tree: its submit must not send the draft.
              e.stopPropagation()
              void apply()
            }}
          >
            {flags.map((f) => (
              <label key={f.flag} className="flex items-center gap-2 text-sm">
                <Checkbox checked={toggled.includes(f.flag)} onCheckedChange={(on) => setToggled((cur) => (on ? [...cur, f.flag] : cur.filter((x) => x !== f.flag)))} />
                <span>{f.label}</span>
                <code className="text-xs text-muted-foreground">{f.flag}</code>
              </label>
            ))}
            <Field label="Other arguments" hint={'Quote an argument with a space: --add-dir "/my repo"'}>
              <Input value={text} onChange={(e) => setText(e.target.value)} placeholder="--add-dir /path/to/repo" spellCheck={false} />
            </Field>
            {base && (
              <Field label="Start from" hint="A branch or ref, or pick a pull request. Empty: the repo's default branch.">
                <StartFrom host={base.host} repo={base.repo} value={base.value} set={base.set} />
              </Field>
            )}
            {remember && (
              <label className="flex items-center gap-2 text-sm">
                <Checkbox checked={keep} onCheckedChange={(on) => setKeep(!!on)} />
                <span>Use these for every {kind} agent in this project</span>
              </label>
            )}
            {note && <p className="text-xs text-muted-foreground">{note}</p>}
            {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
            <div className="flex justify-end gap-2">
              <Button type="button" variant="ghost" onClick={() => setOpen(false)}>Cancel</Button>
              <Button type="submit" disabled={busy}>{applyLabel}</Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>
    </>
  )
}
