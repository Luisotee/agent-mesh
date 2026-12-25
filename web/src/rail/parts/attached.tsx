import { FileText, X } from 'lucide-react'
import { cn } from '@/lib/utils'
import { bytes } from '../new/where'
import { t } from '@/lang'

/** The files of a message being written, each by its name and size. */
export function Attached({ files, onRemove }: { files: { key: string; name: string; /** Not known of one taken back from the queue. */ size?: number; url: string; /** Still going up. */ pending?: boolean }[]; onRemove: (key: string) => void }) {
  if (files.length === 0) return null
  return (
    <ul aria-label={t('Attachments')} className="flex shrink-0 gap-2 overflow-x-auto px-3 pt-3 pb-1">
      {files.map((f) => (
        <li key={f.key} className="relative shrink-0">
          <span title={f.name} className={cn('flex h-12 max-w-56 items-center gap-2 rounded-lg bg-soft pr-3 text-xs', !f.url && 'pl-2.5', f.pending && 'opacity-50')}>
            {f.url ? <img src={f.url} alt="" className="size-12 shrink-0 rounded-lg object-cover" /> : <FileText aria-hidden className="size-4 shrink-0" />}
            <span className="min-w-0">
              <span className="block truncate font-semibold">{f.name}</span>
              {f.size !== undefined && <span className="block text-muted-foreground">{bytes(f.size)}</span>}
            </span>
          </span>
          <button type="button" aria-label={t('Remove {name}', { name: f.name })} onClick={() => onRemove(f.key)} className="absolute -top-2 -right-2 grid size-6 cursor-pointer place-items-center rounded-full bg-popover shadow after:absolute after:-inset-2">
            <X className="size-3.5" />
          </button>
        </li>
      ))}
    </ul>
  )
}
