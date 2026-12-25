import { ChevronDown, ChevronRight } from 'lucide-react'
import { useEffect, useState } from 'react'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { refusal } from '@/models'
import { Btn, Group, Nothing, Problem, RowsSkeleton, Tag } from './kit'
import { t } from '@/lang'

export interface Version { id: string; by: string; /** How long ago. */ at: string; deleted?: boolean; diff: string; restore?: () => Promise<unknown> }

/** What a stored text was before: each version, who wrote it, what it changed, and going back to one. */
export function HistoryDialog({ name, read, onClose, onRestored }: { name: string; read: () => Promise<Version[]>; onClose: () => void; onRestored: () => void }) {
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={t('History of {name}', { name })} className="w-[min(42rem,calc(100vw-2rem))]"><Versions read={read} onRestored={() => (onRestored(), onClose())} /></DialogContent>
    </Dialog>
  )
}

function Versions({ read, onRestored }: { read: () => Promise<Version[]>; onRestored: () => void }) {
  const [versions, setVersions] = useState<Version[]>()
  const [open, setOpen] = useState<string>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    let live = true
    read().then((v) => live && setVersions(v), (e: unknown) => live && setError(refusal(e)))
    return () => void (live = false)
    // Read once, when the dialog opens.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  return (
    <>
      {error && <Problem why={error} />}
      {!versions ? !error && <RowsSkeleton label={t("Reading the versions")} /> : (
        <Group className="shrink-0 bg-background">
          {versions.length === 0 && <Nothing>{t('No version yet')}</Nothing>}
          {versions.map((v, i) => (
            <li key={v.id} className="flex flex-col">
              <div className="flex min-h-12 items-center gap-2 py-1.5 pr-2 pl-1">
                <button type="button" aria-expanded={open === v.id} aria-label={t('Changes of version {id}', { id: v.id })} onClick={() => setOpen(open === v.id ? undefined : v.id)} className="flex min-h-9 min-w-0 flex-1 cursor-pointer items-center gap-2 rounded-[10px] px-2 text-left text-sm hover:bg-soft">
                  {open === v.id ? <ChevronDown aria-hidden className="size-4 shrink-0 text-muted-foreground" /> : <ChevronRight aria-hidden className="size-4 shrink-0 text-muted-foreground" />}
                  <span className="shrink-0 font-semibold tabular-nums">#{v.id}</span>
                  <span className="min-w-0 truncate text-muted-foreground">{[v.at, v.by].filter(Boolean).join(', ')}</span>
                </button>
                {v.deleted && <Tag tone="need">{t('Deleted')}</Tag>}
                {i === 0 && <Tag>{t('Current')}</Tag>}
                {i > 0 && !v.deleted && v.restore && <Btn disabled={busy} aria-label={t('Restore version {id}', { id: v.id })} onClick={() => { setBusy(true); setError(''); void v.restore!().then(onRestored, (e: unknown) => (setError(refusal(e)), setBusy(false))) }}>{t('Restore')}</Btn>}
              </div>
              {open === v.id && <Diff text={v.diff} />}
            </li>
          ))}
        </Group>
      )}
    </>
  )
}

/** A unified diff: added and removed lines in colour, and still marked by their sign. */
const Diff = ({ text }: { text: string }) => (
  <pre className="max-h-64 overflow-auto px-4 pb-3 font-mono text-[12.5px] leading-[18px] break-words whitespace-pre-wrap">
    {text.split('\n').filter((l) => !l.startsWith('+++') && !l.startsWith('---')).map((l, i) => (
      <span key={i} className={l.startsWith('+') ? 'block text-state-done' : l.startsWith('-') ? 'block text-needtx' : 'block text-muted-foreground'}>{l || ' '}</span>
    ))}
  </pre>
)
