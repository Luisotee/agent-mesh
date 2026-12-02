import { describe, expect, it } from 'vitest'
import { terminalKey, type TermKey } from './keys'

const key = (code: string, mods: Partial<TermKey> = {}): TermKey => ({ type: 'keydown', code, ctrlKey: true, shiftKey: false, altKey: false, metaKey: false, ...mods })
const shell = { shell: true, selection: false }
const agent = { shell: false, selection: false }

describe('terminalKey', () => {
  it('pastes on Ctrl+V in a project shell, and on Ctrl+Shift+V everywhere', () => {
    expect(terminalKey(key('KeyV'), shell)).toBe('paste')
    expect(terminalKey(key('KeyV', { shiftKey: true }), shell)).toBe('paste')
    expect(terminalKey(key('KeyV', { shiftKey: true }), agent)).toBe('paste')
  })

  it('leaves Ctrl+V to an agent\'s CLI, which reads the clipboard itself', () => {
    expect(terminalKey(key('KeyV'), agent)).toBeUndefined()
  })

  it('copies on Ctrl+C in a shell only while text is selected, and interrupts otherwise', () => {
    expect(terminalKey(key('KeyC'), { shell: true, selection: true })).toBe('copy')
    expect(terminalKey(key('KeyC'), shell)).toBeUndefined()
    expect(terminalKey(key('KeyC'), { shell: false, selection: true })).toBeUndefined()
  })

  it('copies on Ctrl+Shift+C everywhere, and never sends it to the program when nothing is selected', () => {
    expect(terminalKey(key('KeyC', { shiftKey: true }), { shell: false, selection: true })).toBe('copy')
    expect(terminalKey(key('KeyC', { shiftKey: true }), agent)).toBe('swallow')
  })

  it('ignores a key up, other modifiers and other letters', () => {
    expect(terminalKey({ ...key('KeyV'), type: 'keyup' }, shell)).toBeUndefined()
    expect(terminalKey(key('KeyV', { ctrlKey: false }), shell)).toBeUndefined()
    expect(terminalKey(key('KeyV', { metaKey: true }), shell)).toBeUndefined()
    expect(terminalKey(key('KeyV', { altKey: true }), shell)).toBeUndefined()
    expect(terminalKey(key('KeyD'), { shell: true, selection: true })).toBeUndefined()
  })
})
