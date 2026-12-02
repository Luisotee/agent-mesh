/** The keys of a terminal that are the window's, not the program's: paste and copy. */
export interface TermKey {
  type: string
  code: string
  ctrlKey: boolean
  shiftKey: boolean
  altKey: boolean
  metaKey: boolean
}

/**
 * What a key does in a terminal besides being typed. xterm.js sends Ctrl+V to the program as a control character (`^V`, readline's
 * "insert the next key as it is") and Ctrl+C as an interrupt, so a plain shell never pastes or copies on them. Ctrl+Shift+V and
 * Ctrl+Shift+C are the terminal's own paste and copy everywhere. A project shell (`shell`) has no agent CLI to read the clipboard on
 * Ctrl+V, so Ctrl+V pastes there too, and Ctrl+C copies while text is selected and interrupts when none is. A Mac's Cmd keys are already
 * the page's (`meta`): left alone.
 *  - `paste`: let the browser paste (xterm takes the paste event, bracketed when the program asked for it);
 *  - `copy`: copy the selection;
 *  - `swallow`: Ctrl+Shift+C with nothing selected: not sent to the program either;
 *  - undefined: the program's.
 */
export function terminalKey(e: TermKey, opts: { shell: boolean; selection: boolean }): 'paste' | 'copy' | 'swallow' | undefined {
  if (e.type !== 'keydown' || !e.ctrlKey || e.altKey || e.metaKey) return undefined
  if (e.code === 'KeyV' && (e.shiftKey || opts.shell)) return 'paste'
  if (e.code === 'KeyC') {
    if (e.shiftKey) return opts.selection ? 'copy' : 'swallow'
    if (opts.shell && opts.selection) return 'copy'
  }
  return undefined
}
