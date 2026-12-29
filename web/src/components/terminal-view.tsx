import { FitAddon } from '@xterm/addon-fit'
import { SearchAddon } from '@xterm/addon-search'
import { TERMINAL_SEARCH } from '@/keys'
import { WebLinksAddon } from '@xterm/addon-web-links'
import { Terminal } from '@xterm/xterm'
import '@xterm/xterm/css/xterm.css'
import { ChevronDown, ChevronUp, Search, X } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { addAttachment, openLoginTerminal, openShellTerminal, openTerminal } from '@/actions'
import { attachName, attachProblem, pastedFiles, terminalAttachText } from '@/attachments'
import { useApp, useHostState } from '@/context'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import type { HostRuntime } from '@/model'
import { terminalKey } from '@/terminal/keys'
import { TerminalSession, type TermState } from '@/terminal/session'
import { activeTheme, monoStack, onThemeChange } from '@/theme'
import { useCoarsePointer } from '@/viewport'
import { cn } from '@/lib/utils'
import { t } from '@/lang'

const encoder = new TextEncoder()

/** The rows of before it was opened that a terminal asks for: all the host keeps, or about 100 KB of them on a phone. */
const HISTORY_ROWS = 5000
const HISTORY_ROWS_TOUCH = 1000
/** The lines a program scrolls for one turn of the wheel, as most do. */
const WHEEL_LINES = 3

/** What the host's terminal size says when another client made it smaller than the size this window asked for: "" when they agree or it is larger. */
/** The sizes the terminal host accepts (daemon/internal/termhost/ws.go): it clamps what a client asks for. */
export function clampSize(cols: number, rows: number): { cols: number; rows: number } {
  return { cols: Math.min(Math.max(cols, 20), 500), rows: Math.min(Math.max(rows, 5), 300) }
}

export function sharedSize(host: { cols: number; rows: number } | undefined, local: { cols: number; rows: number }): string {
  if (!host || (host.cols >= local.cols && host.rows >= local.rows)) return ''
  return t('{cols}×{rows}, as another client has it', { cols: host.cols, rows: host.rows })
}

export function termStatus(s: TermState): string {
  switch (s.kind) {
    case 'connecting':
      return t('Connecting…')
    case 'replaying':
      return t('Catching up…')
    case 'live':
      return s.input ? t('Live') : t('Live, read only')
    case 'reconnecting':
      return t('Reconnecting ({error})', { error: s.error })
    case 'exited':
      return s.signal ? t('Exited on signal {signal}', { signal: s.signal }) : t('Exited with code {code}', { code: s.exitCode })
    case 'closed':
      return t('Closed: {message}', { message: s.message })
  }
}

function statusLine(s: TermState, shared: string, sending: boolean): string {
  const base = termStatus(s)
  const withShared = shared && s.kind === 'live' ? t('{status} ({shared})', { status: base, shared }) : base
  return sending ? t('{status}, storing a file…', { status: withShared }) : withShared
}

/**
 * An agent's terminal, or a project shell's (`shellId`), or an account's login (`loginId`): the same stream, another ticket.
 * xterm.js on the terminal stream. The session (src/terminal/session.ts) speaks the protocol;
 * this wires it to xterm, sizes the terminal to its box, and adds search and links.
 */
export function TerminalView({ host, agentId = '', shellId = '', loginId = '', active, onEnd }: { host: HostRuntime; agentId?: string; shellId?: string; loginId?: string; active: boolean; /** The terminal's process ended. */ onEnd?: (exitCode: number) => void }) {
  const box = useRef<HTMLDivElement>(null)
  const term = useRef<Terminal>(null)
  const search = useRef<SearchAddon>(null)
  // Fits the terminal to its box and, the first time it has one, attaches it.
  const refitRef = useRef<() => void>(undefined)
  const [state, setState] = useState<TermState>({ kind: 'connecting' })
  const [shared, setShared] = useState('')
  const exitCode = state.kind === 'exited' ? (state.signal ? -1 : state.exitCode) : undefined
  useEffect(() => {
    if (exitCode !== undefined) onEnd?.(exitCode)
    // Told once an exit, whatever the parent's function is by then.
  }, [exitCode])
  const [searching, setSearching] = useState(false)
  const [query, setQuery] = useState('')
  const root = useRef<HTMLDivElement>(null)
  const app = useApp()
  // The key bar's sticky Ctrl: the next letter typed (on the bar's keys or the on-screen keyboard) goes as its control code.
  const [ctrl, setCtrl] = useState(false)
  const ctrlRef = useRef(false)
  ctrlRef.current = ctrl
  const touch = useCoarsePointer()
  const touchRef = useRef(touch)
  touchRef.current = touch
  // An agent's terminal takes a pasted or dropped file: it is stored on the host and its path typed, as its CLI takes a file
  // (`terminalAttachText`). A project shell has no agent to store it for.
  const kind = useHostState(host, (s) => s.agents[agentId]?.kind ?? '')
  const [sending, setSending] = useState(false)
  const files = useRef<(files: File[]) => void>(undefined)
  files.current = (list) => {
    if (!agentId) return
    if (!(state.kind === 'live' && state.input)) return app.notify(t('This terminal takes no typing, so a file can\'t be pasted into it.'), 'error')
    void (async () => {
      setSending(true)
      try {
        for (const f of list) {
          const problem = attachProblem(f)
          if (problem) {
            app.notify(t('{name}: {problem}', { name: f.name || t('The file'), problem }), 'error')
            continue
          }
          const res = await addAttachment(host.client, agentId, attachName(f), new Uint8Array(await f.arrayBuffer()))
          term.current?.paste(terminalAttachText(kind, res.path))
        }
      } catch (e) {
        app.notify(e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e), 'error')
      } finally {
        setSending(false)
      }
    })()
  }
  useEffect(() => {
    const el = root.current
    const open = () => setSearching(true)
    el?.addEventListener(TERMINAL_SEARCH, open)
    return () => el?.removeEventListener(TERMINAL_SEARCH, open)
  }, [])

  useEffect(() => {
    const el = box.current
    if (!el) return
    const xt = new Terminal({
      fontFamily: monoStack(activeTheme),
      fontSize: 13,
      cursorBlink: true,
      scrollback: 10_000,
      theme: activeTheme.terminal,
      allowProposedApi: true,
    })
    const f = new FitAddon()
    const s = new SearchAddon()
    xt.loadAddon(f)
    xt.loadAddon(s)
    xt.loadAddon(new WebLinksAddon((_e, url) => window.platform.openExternal(url)))
    xt.open(el)
    term.current = xt
    // Paste and copy keys: xterm would send Ctrl+V and Ctrl+C to the program. Returning false leaves the key to the browser, whose paste
    // event xterm then takes (`terminalKey` says which keys, and where).
    xt.attachCustomKeyEventHandler((e) => {
      const what = terminalKey(e, { shell: !!shellId || !!loginId, selection: xt.hasSelection() })
      if (what === 'copy') {
        e.preventDefault()
        void app.copyText(xt.getSelection(), t('the selection'))
      }
      return what === undefined
    })
    // Before xterm's own handlers (a capture listener on its parent): a clipboard or drop that holds files is not text for it.
    const onPaste = (e: ClipboardEvent) => {
      const list = pastedFiles(e.clipboardData)
      // Only what is typed into the terminal: the find box takes its own paste.
      if (list.length === 0 || !agentId || !xt.element?.contains(e.target as Node)) return
      e.preventDefault()
      e.stopPropagation()
      files.current?.(list)
    }
    const hasFiles = (e: DragEvent) => !!agentId && !!e.dataTransfer?.types.includes('Files') && !!xt.element?.contains(e.target as Node)
    const onDragOver = (e: DragEvent) => {
      if (hasFiles(e)) e.preventDefault()
    }
    const onDrop = (e: DragEvent) => {
      if (!hasFiles(e)) return
      e.preventDefault()
      files.current?.([...e.dataTransfer!.files])
    }
    // xterm.js 6 does nothing with a finger: a drag scrolls its rows, or turns the wheel for a program that scrolls itself.
    let finger: { y: number; rest: number } | undefined
    const onTouchStart = (e: TouchEvent) => (finger = e.touches.length === 1 ? { y: e.touches[0]!.clientY, rest: 0 } : undefined)
    const onTouchMove = (e: TouchEvent) => {
      const screen = xt.element?.querySelector('.xterm-screen')
      if (!finger || e.touches.length !== 1 || !screen) return
      e.preventDefault()
      const { clientX, clientY } = e.touches[0]!
      const own = xt.modes.mouseTrackingMode !== 'none' || xt.buffer.active.type === 'alternate'
      const step = (screen.clientHeight / xt.rows) * (own ? WHEEL_LINES : 1)
      finger.rest += finger.y - clientY
      finger.y = clientY
      const turns = Math.trunc(finger.rest / step)
      finger.rest -= turns * step
      if (!own) return xt.scrollLines(turns)
      for (let i = 0; i < Math.abs(turns); i++) {
        screen.dispatchEvent(new WheelEvent('wheel', { deltaY: Math.sign(turns), deltaMode: WheelEvent.DOM_DELTA_LINE, clientX, clientY, bubbles: true, cancelable: true }))
      }
    }
    el.addEventListener('touchstart', onTouchStart, { passive: true })
    el.addEventListener('touchmove', onTouchMove, { passive: false })
    el.addEventListener('paste', onPaste, true)
    el.addEventListener('dragover', onDragOver)
    el.addEventListener('drop', onDrop)
    search.current = s
    // The size the host was told for this window (it clamps what it is told, and takes a resize only from a client with input rights),
    // so another client is blamed only when the host's size is below that.
    let sent = { cols: 0, rows: 0 }
    let canType = false
    const tell = (cols: number, rows: number) => (sent = clampSize(cols, rows))
    const session = new TerminalSession({
      ticket: async () => {
        const r = loginId ? await openLoginTerminal(host.client, loginId, true) : shellId ? await openShellTerminal(host.client, shellId, true) : await openTerminal(host.client, agentId, true)
        return { path: r.path, input: r.input }
      },
      socket: (path, onEvent) => host.openSocket(path, onEvent),
      sink: {
        write: (d) => xt.write(d),
        reset: () => xt.reset(),
        scrollOff: () => xt.write('\r\n'.repeat(xt.rows - 1)),
        size: () => {
          tell(xt.cols, xt.rows)
          return { cols: xt.cols, rows: xt.rows }
        },
      },
      historyRows: touchRef.current ? HISTORY_ROWS_TOUCH : HISTORY_ROWS,
      onState: (s) => {
        canType = s.kind === 'live' && s.input
        setState(s)
      },
      // Looked at when the host says its size, not when this window changes: until the host answers a resize it still has the old size.
      onHostSize: (cols, rows) => setShared(sharedSize({ cols, rows }, sent)),
    })
    xt.onData((d) => {
      if (ctrlRef.current && /^[a-zA-Z]$/.test(d)) {
        d = String.fromCharCode(d.toUpperCase().charCodeAt(0) & 0x1f)
        setCtrl(false)
      }
      session.input(encoder.encode(d))
    })
    xt.onBinary((d) => session.input(Uint8Array.from(d, (ch) => ch.charCodeAt(0))))
    xt.onResize(({ cols, rows }) => {
      session.resize(cols, rows)
      if (canType) tell(cols, rows)
    })
    let started = false
    const refit = () => {
      // A box that is hidden or not laid out yet has no size to fit to.
      // Nor does one whose cells xterm couldn't measure yet (fit would keep 80x24).
      if (el.clientWidth === 0 || el.clientHeight === 0 || !f.proposeDimensions()) return
      f.fit()
      // Attached only once it has its real size: a repaint drawn at xterm's default 80x24 and then reflowed to the
      // box's width loses lines (the trailing blanks of a row wrap), and the host would shrink the program to 80x24.
      if (!started) {
        started = true
        session.start()
      }
    }
    refitRef.current = refit
    refit()
    // A box that is being animated (the side panel sliding) changes size at every frame: the program is told once it settles.
    let settle: ReturnType<typeof setTimeout> | undefined
    const ro = new ResizeObserver(() => {
      // The first fit is not waited for.
      if (!started) return refit()
      clearTimeout(settle)
      settle = setTimeout(refit, 120)
    })
    ro.observe(el)
    // Another theme repaints this terminal in its colours and font.
    const offTheme = onThemeChange((th) => {
      xt.options.theme = th.terminal
      xt.options.fontFamily = monoStack(th)
      refit()
    })
    return () => {
      el.removeEventListener('touchstart', onTouchStart)
      el.removeEventListener('touchmove', onTouchMove)
      el.removeEventListener('paste', onPaste, true)
      el.removeEventListener('dragover', onDragOver)
      el.removeEventListener('drop', onDrop)
      offTheme()
      clearTimeout(settle)
      ro.disconnect()
      session.dispose()
      xt.dispose()
      term.current = null
      search.current = null
      refitRef.current = undefined
    }
  }, [host, agentId, shellId, loginId])

  useEffect(() => {
    if (active) {
      refitRef.current?.()
      term.current?.focus()
    }
  }, [active])

  const find = (back: boolean) => {
    if (!query) return
    if (back) search.current?.findPrevious(query)
    else search.current?.findNext(query)
  }

  return (
    <section ref={root} aria-label={t('Terminal')} className="flex min-h-0 flex-1 flex-col gap-2" hidden={!active}>
      <div className="flex items-center gap-2 text-xs">
        <span role="status" data-testid="terminal-status" className="text-muted-foreground">{statusLine(state, shared, sending)}</span>
        <span className="flex-1" />
        {searching ? (
          <form
            className="flex items-center gap-1"
            onSubmit={(e) => {
              e.preventDefault()
              find(false)
            }}
          >
            <Input autoFocus aria-label={t('Search the terminal')} className="h-7 w-48" value={query} onChange={(e) => setQuery(e.target.value)} />
            <Button size="icon" variant="ghost" className="size-7" aria-label={t('Previous match')} onClick={() => find(true)}><ChevronUp /></Button>
            <Button size="icon" variant="ghost" className="size-7" aria-label={t('Next match')} type="submit"><ChevronDown /></Button>
            <Button
              size="icon"
              variant="ghost"
              className="size-7"
              aria-label={t('Close search')}
              onClick={() => {
                setSearching(false)
                search.current?.clearDecorations()
                term.current?.focus()
              }}
            >
              <X />
            </Button>
          </form>
        ) : (
          <Button size="sm" variant="ghost" onClick={() => setSearching(true)}><Search /> {t('Search')}</Button>
        )}
      </div>
      <div ref={box} data-testid="terminal" className="min-h-0 flex-1 overflow-hidden rounded-md border bg-surface p-2" />
      {touch && state.kind === 'live' && <KeyBar ctrl={ctrl} setCtrl={setCtrl} send={(d) => term.current?.input(d, true)} />}
    </section>
  )
}

/** The keys a phone's keyboard lacks and a terminal needs, shown where the main pointer is a finger. */
const KEYS: ReadonlyArray<readonly [label: string, data: string, name: string]> = [
  ['Esc', '\x1b', 'Escape'], // lang:ok: key names
  ['Tab', '\t', 'Tab'], // lang:ok: key names
  ['↑', '\x1b[A', 'Up'], // lang:ok: key names
  // lang:ok: key names
  ['↓', '\x1b[B', 'Down'],
  ['←', '\x1b[D', 'Left'], // lang:ok: key names
  ['→', '\x1b[C', 'Right'], // lang:ok: key names
]

function KeyBar({ ctrl, setCtrl, send }: { ctrl: boolean; setCtrl: (on: boolean) => void; send: (data: string) => void }) {
  const key = 'h-10 min-w-11 flex-1 px-2'
  return (
    <div role="toolbar" aria-label={t('Terminal keys')} className="flex shrink-0 gap-1">
      {/* lang:ok: key name */}
      <Button variant={ctrl ? 'default' : 'secondary'} aria-pressed={ctrl} className={cn(key)} onMouseDown={(e) => e.preventDefault()} onClick={() => setCtrl(!ctrl)}>Ctrl</Button>
      {KEYS.map(([label, data, name]) => (
        // The keys never take the focus from the terminal, so the on-screen keyboard stays up.
        <Button key={name} variant="secondary" aria-label={name} className={key} onMouseDown={(e) => e.preventDefault()} onClick={() => send(data)}>{label}</Button>
      ))}
    </div>
  )
}
