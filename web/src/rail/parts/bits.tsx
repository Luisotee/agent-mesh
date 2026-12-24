import type { LucideIcon } from 'lucide-react'
import type { ComponentProps, ReactNode } from 'react'
import { VendorIcon } from '@/components/vendor-icon'
import { Tip } from '@/components/ui/tooltip'
import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import { cliName } from '@/cli'
import { cn } from '@/lib/utils'
import { modelLabel } from '@/models'
import { modelVendor } from '@/vendor'

/** A button that is only an icon, with its name in a tooltip. */
export function IconButton({ icon: Icon, label, size = 18, on, className, children, ...rest }: { icon: LucideIcon; label: string; size?: number; on?: boolean } & Omit<ComponentProps<'button'>, 'aria-label'>) {
  return (
    <Tip label={label}>
      <button type="button" aria-label={label} aria-pressed={on} {...rest} className={cn('relative grid size-[34px] shrink-0 cursor-pointer place-items-center rounded-[10px] text-muted-foreground transition-colors hover:bg-soft hover:text-foreground disabled:opacity-50 coarse:size-11', on && 'bg-soft text-foreground', className)}>
        <Icon aria-hidden style={{ width: size, height: size }} />
        {children}
      </button>
    </Tip>
  )
}

/** What an agent runs on: "Opus 5.6 medium", with the vendor's mark. */
export function runsOnText(a: Agent): string {
  const model = a.observedModel || a.model
  return [model ? modelLabel(model) : cliName(a.kind), a.observedEffort || a.effort].filter(Boolean).join(' ')
}
export function ModelLine({ agent: a, className }: { agent: Agent; className?: string }) {
  return (
    <span className={cn('flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground', className)}>
      <VendorIcon decorative kind={a.kind} vendor={modelVendor(a.kind, a.observedModel || a.model)} className="size-[11px]" />
      <span className="truncate">{runsOnText(a)}</span>
    </span>
  )
}

type Tone = 'need' | 'tone' | 'accent' | 'soft' | 'danger'
const FILL: Record<Tone, string> = {
  need: 'bg-state-needs text-onneed',
  tone: 'bg-tone text-ink',
  accent: 'bg-primary text-primary-foreground',
  soft: 'bg-soft text-foreground hover:bg-hover',
  danger: 'bg-destructive text-destructive-foreground',
}
/** A filled button. */
export function Action({ fill = 'soft', className, ...rest }: { fill?: Tone } & ComponentProps<'button'>) {
  return <button type="button" {...rest} className={cn('inline-flex h-9 shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-[10px] px-4 text-sm font-bold transition-[background-color,filter,scale] duration-150 hover:brightness-105 active:scale-[0.98] disabled:cursor-default disabled:bg-soft disabled:text-muted-foreground disabled:active:scale-100 motion-reduce:active:scale-100 coarse:h-11 [&_svg]:size-4', FILL[fill], className)} />
}

/** Nothing here yet, or something went wrong: what it is, and what to do. */
export function Empty({ title, children, action }: { title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="mx-auto flex max-w-sm flex-col items-center gap-3 px-6 py-14 text-center">
      <h2 className="text-lg font-bold">{title}</h2>
      {children && <p className="text-sm text-muted-foreground">{children}</p>}
      {action}
    </div>
  )
}
