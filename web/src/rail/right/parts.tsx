import type { ComponentProps, ReactNode } from 'react'
import { cn } from '@/lib/utils'

/** The panel's one heading line. */
export const Head = ({ title, note, children }: { title: string; note?: string; children?: ReactNode }) => (
  <header className="flex min-h-8 shrink-0 items-center gap-2">
    <h2 className="text-lg font-bold">{title}</h2>
    <span className="min-w-0 flex-1 truncate text-[13.5px] opacity-70">{note}</span>
    {children}
  </header>
)

/** A panel's small button, as its chips and its foot have them. */
export const Pill = ({ on, className, ...rest }: { on?: boolean } & ComponentProps<'button'>) => (
  <button type="button" aria-pressed={on} {...rest} className={cn('flex h-[30px] shrink-0 cursor-pointer items-center gap-1.5 rounded-[10px] px-3 text-[13.5px] font-semibold coarse:h-11 [&_svg]:size-[15px]', on ? 'bg-tone text-ink' : 'bg-soft hover:bg-hover', className)} />
)

export const Nothing = ({ children }: { children: ReactNode }) => <p className="text-[13.5px] text-muted-foreground">{children}</p>

/** A few steps in a row, filled as far as they are done. */
export function Steps({ total, done, now, hot }: { total: number; done: number; /** The step it is on shows. */ now?: boolean; hot?: string }) {
  // More of them than this are one bar.
  if (total > 20) return <span className="flex h-[5px] flex-1 overflow-hidden rounded-full bg-track"><span className="bg-state-done" style={{ width: `${(done / total) * 100}%` }} /></span>
  return (
    <span aria-hidden className="flex flex-1 gap-[3px]">
      {Array.from({ length: total }, (_, i) => <span key={i} className={cn('h-[5px] flex-1 rounded-full', i < done ? 'bg-state-done' : i === done && now ? (hot ?? 'bg-foreground') : 'bg-track')} />)}
    </span>
  )
}
