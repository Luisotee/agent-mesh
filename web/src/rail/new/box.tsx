import { FileText, Paperclip, X } from 'lucide-react'
import { useCallback, useEffect, useRef, useState, type ReactNode, type RefObject } from 'react'
import { attachName, attachProblem, imagesUnsupported, isImagePath, pastedFiles, thumbnail } from '@/attachments'
import { MarkdownField } from '@/components/ui/markdown-field'
import { VoiceButton } from '@/components/voice-button'
import { loadDraft, saveDraft } from '@/layout'
import type { HostRuntime } from '@/model'
import { cn } from '@/lib/utils'
import { IconButton } from '../parts/bits'

/** A file for a message whose agent is not there yet: it goes up when the agent starts. */
export interface Tile { key: string; file: File; name: string; url: string }

export interface Box {
  text: string
  setText: (next: string | ((cur: string) => string)) => void
  files: Tile[]
  setFiles: (next: Tile[] | ((cur: Tile[]) => Tile[])) => void
  /** Why the last file was not taken. */
  problem: string
  attach: (files: File[]) => void
}

/** What is being written, kept on this device under `key` until it is sent. */
export function useBox(key: string): Box {
  const [text, setTextNow] = useState(() => loadDraft('new', key))
  const [files, setFiles] = useState<Tile[]>([])
  const [problem, setProblem] = useState('')
  useEffect(() => {
    setTextNow(loadDraft('new', key))
    setFiles([])
  }, [key])
  const setText = useCallback((next: string | ((cur: string) => string)) => setTextNow((cur) => {
    const v = typeof next === 'function' ? next(cur) : next
    saveDraft('new', key, v)
    return v
  }), [key])
  const attach = useCallback((added: File[]) => {
    setProblem('')
    for (const file of added) {
      const why = attachProblem(file)
      if (why) {
        setProblem(why)
        continue
      }
      const name = attachName(file)
      const tile = { key: `${name}-${file.size}-${Math.random()}`, file, name, url: '' }
      setFiles((cur) => [...cur, tile])
      if (isImagePath(name)) void thumbnail(file).then((url) => setFiles((cur) => cur.map((f) => (f.key === tile.key ? { ...f, url } : f))))
    }
  }, [])
  return { text, setText, files, setFiles, problem, attach }
}

/** The box of a first message: its text, its files, what it starts with, and the button that starts it. */
export function MessageBox({ box, host, kind, label, placeholder, chips, send, onSend, language, runId, field }: { box: Box; host: HostRuntime; /** The CLI it will run on, for whether it takes files. */ kind: string; label: string; placeholder: string; chips?: ReactNode; send: ReactNode; onSend: () => void; language?: string; runId?: string; field?: RefObject<HTMLTextAreaElement | null> }) {
  const input = useRef<HTMLInputElement>(null)
  const noFiles = kind ? imagesUnsupported(kind) : ''
  return (
    <div
      className="flex flex-col rounded-[22px] border-[1.5px] border-input bg-card transition-colors focus-within:border-muted-foreground/60 md:rounded-[16px]"
      onDragOver={(e) => !noFiles && e.dataTransfer.types.includes('Files') && e.preventDefault()}
      onDrop={(e) => {
        if (noFiles || e.dataTransfer.files.length === 0) return
        e.preventDefault()
        box.attach([...e.dataTransfer.files])
      }}
    >
      {box.files.length > 0 && (
        <ul aria-label="Attachments" className="flex shrink-0 gap-2 overflow-x-auto px-3 pt-3 pb-1">
          {box.files.map((f) => (
            <li key={f.key} className="relative shrink-0">
              {f.url ? <img src={f.url} alt={f.name} className="size-12 rounded-lg object-cover" /> : <span title={f.name} className="flex h-12 max-w-44 items-center gap-1.5 rounded-lg bg-soft px-2.5 text-xs"><FileText className="size-4 shrink-0" /><span className="truncate">{f.name}</span></span>}
              <button type="button" aria-label={`Remove ${f.name}`} onClick={() => box.setFiles((cur) => cur.filter((x) => x.key !== f.key))} className="absolute -top-2 -right-2 grid size-6 cursor-pointer place-items-center rounded-full bg-popover shadow after:absolute after:-inset-2"><X className="size-3.5" /></button>
            </li>
          ))}
        </ul>
      )}
      <MarkdownField
        ref={field}
        aria-label={label}
        data-composer=""
        className="min-h-14 shrink-0 rounded-none border-0 bg-transparent px-4 pt-3.5 pb-2 text-base leading-6 shadow-none placeholder:text-muted-foreground focus-visible:ring-0 md:min-h-16"
        value={box.text}
        placeholder={placeholder}
        onValueChange={box.setText}
        onSend={onSend}
        onPaste={(e) => {
          const files = pastedFiles(e.clipboardData)
          if (files.length === 0 || noFiles) return
          e.preventDefault()
          box.attach(files)
        }}
      />
      <input ref={input} type="file" multiple hidden onChange={(e) => { const files = [...(e.target.files ?? [])]; e.target.value = ''; box.attach(files) }} />
      <div role="toolbar" aria-label="Message tools" className={cn('flex flex-wrap items-center gap-0.5 p-2 pt-0', !chips && 'justify-end')}>
        {chips && <div className="flex min-w-0 flex-1 items-center gap-0.5 overflow-x-auto [scrollbar-width:none] max-md:basis-full">{chips}</div>}
        <span className="flex items-center gap-0.5 max-md:ml-auto">
          <VoiceButton host={host} runId={runId} language={language} onText={(t) => box.setText((cur) => (cur && !/\s$/.test(cur) ? `${cur} ${t}` : cur + t))} />
          <IconButton icon={Paperclip} label={noFiles || 'Attach files'} disabled={!!noFiles} onClick={() => input.current?.click()} />
          {send}
        </span>
      </div>
      {box.problem && <p role="alert" className="px-4 pb-3 text-sm text-destructive">{box.problem}</p>}
    </div>
  )
}
