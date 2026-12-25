import { applyTheme, themes, type Theme } from '@/theme'

/**
 * The design's own look, in the shared themes' format, so that what reads a theme (the terminal, highlighted code) needs no
 * case of its own. The colours are the desktop app's (`app/crates/app/src/theme.rs`).
 */
export const RAIL: Theme = {
  name: 'Rail', // lang:ok: theme name
  dark: true,
  // lang:ok: font names
  font: { sans: 'Onest', mono: 'JetBrains Mono' },
  density: 'compact',
  tokens: {
    background: '#19181d', foreground: '#fbf9ff', surface: '#19181d', card: '#26242c', popover: '#2c2a33',
    muted: '#33303b', 'muted-foreground': '#c0bccb', border: '#3a3841', input: '#4b4855', ring: '#fbf9ff',
    primary: '#fbf9ff', 'primary-foreground': '#17141c', secondary: '#33303b', 'secondary-foreground': '#fbf9ff',
    accent: '#3e3a49', 'accent-foreground': '#fbf9ff', destructive: '#ff9d9d', 'destructive-foreground': '#17141c',
    'state-working': '#6fd3ff', 'state-needs': '#ffc93d', 'state-idle': '#aaa5b8', 'state-done': '#d7ff6b', 'state-failed': '#ff9d9d', 'state-unknown': '#c0bccb',
    'hue-1': '#b99bff', 'hue-2': '#ff86c3', 'hue-3': '#6fd3ff', 'hue-4': '#54dcc4', 'hue-5': '#b9d96a', 'hue-6': '#8fa8ff', 'hue-7': '#ffc93d', 'hue-8': '#aaa5b8',
    glow: '#ffc93d',
    'vendor-claude': '#d97757', 'vendor-gemini': '#a58be0', 'vendor-openai': '#fbf9ff', 'vendor-copilot': '#fbf9ff', 'vendor-cursor': '#fbf9ff', 'vendor-opencode': '#fbf9ff',
    'vendor-deepseek': '#6b84ff', 'vendor-moonshot': '#fbf9ff', 'vendor-zai': '#fbf9ff', 'vendor-qwen': '#9381f3', 'vendor-minimax': '#fbf9ff', 'vendor-xiaomi': '#ff6900',
    'vendor-xai': '#fbf9ff', 'vendor-tencent': '#478dff', 'vendor-meituan': '#fbf9ff', 'vendor-nvidia': '#75b800', 'vendor-stepfun': '#8988ed', 'vendor-local': '#8be9fd',
  },
  terminal: {
    background: '#131217', foreground: '#fbf9ff', cursor: '#fbf9ff', selectionBackground: '#3e3a49',
    black: '#131217', red: '#ff9d9d', green: '#d7ff6b', yellow: '#ffc93d', blue: '#8fa8ff', magenta: '#ff86c3', cyan: '#6fd3ff', white: '#fbf9ff',
    brightBlack: '#aaa5b8', brightRed: '#ffb1b1', brightGreen: '#dfff89', brightYellow: '#ffd464', brightBlue: '#a5b9ff', brightMagenta: '#ff9ecf', brightCyan: '#8cdcff', brightWhite: '#ffffff',
  },
}

/** The colours a project can take, by the name a host keeps them under (`projects.looks`), in the design's order. */
export const COLOURS = ['violet', 'pink', 'sky', 'teal', 'lime', 'indigo'] as const

const TINTS = ['#2e2650', '#44203a', '#15394d', '#113d3a', '#323d1a', '#252e61']

/** What the design adds to a theme's tokens; for a shared theme each is made from the tokens it has, as the desktop app does. */
function extras(t: Theme): Record<string, string> {
  const own = t.name === RAIL.name
  const k = t.tokens
  // lang:ok: CSS color-mix
  const over = (colour: string, percent: number) => `color-mix(in srgb, ${colour} ${percent}%, transparent)`
  const out: Record<string, string> = {
    ink: k['primary-foreground']!,
    soft: over(k.foreground!, own ? 11 : 9),
    hover: over(k.foreground!, own ? 17 : 15),
    track: over(k.foreground!, 17),
    disc: over(k.foreground!, 15),
    needtx: own ? '#ffd76e' : k['state-needs']!,
    onneed: own ? '#2a1f00' : k.background!,
    needbg: own ? '#37343f' : k.card!,
    ondone: own ? '#1d2b00' : k.background!,
    picked: `rgb(0 0 0 / ${t.dark ? 0.28 : 0.09})`,
    term: t.terminal.background!,
    'tone-quiet': own ? '#aaa5b8' : k['state-idle']!,
    'tint-quiet': own ? '#26242c' : `color-mix(in srgb, ${k['state-idle']} 14%, ${k.background})`,
  }
  for (let i = 0; i < COLOURS.length; i++) {
    const hue = k[`hue-${i + 1}`]!
    out[`tone-${i}`] = hue
    out[`tint-${i}`] = own ? TINTS[i]! : `color-mix(in srgb, ${hue} 14%, ${k.background})`
  }
  return out
}

/** The theme by its name in the host's `app.theme`; the design's own for one this build lacks. */
export const lookByName = (name: string | undefined): Theme => themes.find((t) => t.name === name) ?? RAIL

/** Puts a theme on the page. */
export function wear(t: Theme): void {
  const font = t === RAIL ? t : { ...t, font: RAIL.font }
  for (const [k, v] of Object.entries(extras(t))) document.documentElement.style.setProperty(`--${k}`, v)
  applyTheme(font)
}
