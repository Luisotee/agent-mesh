import { MARKS } from '@/vendor-marks'
import { VENDOR_NAME, vendorOf, type Vendor } from '@/vendor'
import { tr } from '@/lang'
import { cn } from '@/lib/utils'

/** Each vendor's brand colour, a theme token per theme (the monochrome brands use the theme's text colour). */
const COLOR: Record<Vendor, string> = {
  claude: 'text-vendor-claude',
  gemini: 'text-vendor-gemini',
  openai: 'text-vendor-openai',
  copilot: 'text-vendor-copilot',
  cursor: 'text-vendor-cursor',
  opencode: 'text-vendor-opencode',
  deepseek: 'text-vendor-deepseek',
  moonshot: 'text-vendor-moonshot',
  zai: 'text-vendor-zai',
  qwen: 'text-vendor-qwen',
  minimax: 'text-vendor-minimax',
  xiaomi: 'text-vendor-xiaomi',
  xai: 'text-vendor-xai',
  tencent: 'text-vendor-tencent',
  meituan: 'text-vendor-meituan',
  nvidia: 'text-vendor-nvidia',
  stepfun: 'text-vendor-stepfun',
  mistral: 'text-foreground',
  reflection: 'text-foreground',
  local: 'text-vendor-local',
  other: 'text-muted-foreground',
}

/**
 * The mark of the vendor behind an agent or a model (simple-icons and lobe-icons, in the vendor's brand colour): an
 * agent's plan by its CLI `kind` and `model` (a Claude agent on a Go model bills OpenCode), or a model's own vendor by
 * a `vendor` given. Codex shows a terminal of ours; an unknown kind gets a letter badge, so a row never
 * lacks its icon.
 */
export function VendorIcon({ kind = '', model = '', vendor, className, decorative }: { kind?: string; model?: string; vendor?: Vendor; className?: string; /** Beside text that already names it (a tab): no label of its own. */ decorative?: boolean }) {
  const v = vendor ?? vendorOf(kind, model)
  // Grok Build (`cursor`) is xAI's; OpenAI's is only ever Codex's.
  const mark = v === 'other' ? '' : MARKS[v === 'cursor' ? 'xai' : v === 'openai' ? 'codex' : v]
  const label = v === 'other' && kind ? kind : tr(VENDOR_NAME[v])
  if (mark) {
    return (
      <svg {...(decorative ? { 'aria-hidden': true } : { role: 'img', 'aria-label': label })} viewBox="0 0 24 24" fill="currentColor" className={cn('size-3.5 shrink-0', COLOR[v], className)}>
        {!decorative && <title>{label}</title>}
        <path d={mark} />
      </svg>
    )
  }
  const letter = (kind.trim()[0] ?? '?').toUpperCase()
  return (
    <span {...(decorative ? { 'aria-hidden': true } : { role: 'img', 'aria-label': label, title: label })} className={cn('inline-grid size-3.5 shrink-0 place-items-center rounded-sm border border-current text-[9px] leading-none font-bold', COLOR[v], className)}>
      {letter}
    </span>
  )
}
