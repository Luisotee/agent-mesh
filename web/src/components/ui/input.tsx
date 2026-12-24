import * as React from 'react'
import { cn } from '@/lib/utils'

const field =
  'w-full rounded-[10px] border border-input bg-background px-3 text-[15px] outline-none coarse:text-base placeholder:text-muted-foreground focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50'

export function Input({ className, ...props }: React.ComponentProps<'input'>) {
  return <input className={cn(field, 'h-10 coarse:h-11', className)} {...props} />
}

export function Textarea({ className, ...props }: React.ComponentProps<'textarea'>) {
  return <textarea className={cn(field, 'min-h-20 py-2', className)} {...props} />
}

export function Select({ className, ...props }: React.SelectHTMLAttributes<HTMLSelectElement>) {
  return <select className={cn(field, 'h-10 coarse:h-11', className)} {...props} />
}
