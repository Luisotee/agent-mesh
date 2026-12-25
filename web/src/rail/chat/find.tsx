import { ChevronDown, ChevronUp, X } from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type RefObject } from 'react'
import { create } from 'zustand'
import type { Item } from '@/transcript'
import { IconButton } from '../parts/bits'
import { t } from '@/lang'

/** The agent whose chat is being searched. */
export const finding = create<{ agent?: string }>(() => ({}))

/** Every text an item holds, the name of its tools too. */
const textOf = (v: unknown): string => (typeof v === 'string' ? `${v}\n` : Array.isArray(v) ? v.map(textOf).join('') : v && typeof v === 'object' ? Object.entries(v).map(([k, x]) => (k === '$typeName' || k === 'id' || k === '$unknown' ? '' : textOf(x))).join('') : '')

/** Finds words in the messages that are loaded, the newest first: Enter goes to the older ones. */
export function Find({ items, scroller, more, onMore, reveal }: { items: Item[]; scroller: RefObject<HTMLElement | null>; more: boolean; onMore: () => void; /** Draws every message held. */ reveal: () => void }) {
  const [words, setWords] = useState('')
  const [n, setN] = useState(0)
  const field = useRef<HTMLInputElement>(null)
  const texts = useMemo(() => items.map((i) => textOf(i).toLowerCase()), [items])
  const q = words.trim().toLowerCase()
  const found = useMemo(() => (q ? items.filter((_, i) => texts[i]!.includes(q)).map((i) => i.id).reverse() : []), [items, texts, q])
  const at = Math.min(n, found.length - 1)
  const id = found[at]
  useEffect(() => reveal(), [reveal])
  useEffect(() => {
    const row = id && scroller.current?.querySelector(`[data-row~="${CSS.escape(id)}"]`)
    if (!row) return
    void row.scrollIntoView({ block: 'center' })
    row.setAttribute('data-found', '')
    return () => row.removeAttribute('data-found')
  }, [id, scroller])
  const close = () => finding.setState({ agent: undefined })
  const step = (by: number) => found.length > 0 && setN((at + by + found.length) % found.length)
  return (
    <div role="search" className="absolute top-2 right-3 left-3 z-10 flex h-12 items-center gap-1 rounded-[14px] border bg-popover pr-1.5 pl-3.5 shadow-lg shadow-black/25 md:left-auto md:w-[420px]">
      <input ref={field} autoFocus aria-label={t("Find in this chat")} placeholder={t("Find in this chat")} value={words} onChange={(e) => (setWords(e.target.value), setN(0))} onKeyDown={(e) => {
        if (e.key === 'Enter') (e.preventDefault(), step(e.shiftKey ? -1 : 1))
        if (e.key === 'Escape') (e.preventDefault(), e.stopPropagation(), close())
      }} className="min-w-0 flex-1 bg-transparent text-[14.5px] outline-none placeholder:text-muted-foreground max-md:text-base" />
      <span role="status" className="shrink-0 text-[13px] text-muted-foreground tabular-nums">{!q ? '' : found.length === 0 ? t('No match') : t('{index} of {total}', { index: at + 1, total: found.length })}</span>
      {more && q && <button type="button" title={t("Only the messages loaded are searched")} onClick={onMore} className="ml-1 h-8 shrink-0 cursor-pointer rounded-lg bg-soft px-2.5 text-[13px] font-semibold hover:bg-hover coarse:h-11">{t('Load earlier')}</button>}
      <IconButton icon={ChevronUp} label={t("Older match")} size={16} disabled={found.length === 0} onClick={() => step(1)} className="size-8" />
      <IconButton icon={ChevronDown} label={t("Newer match")} size={16} disabled={found.length === 0} onClick={() => step(-1)} className="size-8" />
      <IconButton icon={X} label={t("Close")} size={16} onClick={close} className="size-8" />
    </div>
  )
}
