import { describe, expect, it } from 'vitest'
import { joinArgs, projectLaunch, splitArgs, withProjectLaunch } from './launch-flags'

describe('launch arguments', () => {
  it('splits quoted words whole and refuses an unclosed quote', () => {
    expect(splitArgs(`--chrome --add-dir "/a b" 'c d'  ""`)).toEqual(['--chrome', '--add-dir', '/a b', 'c d', ''])
    expect(splitArgs('--x "open')).toBeUndefined()
    expect(splitArgs('  ')).toEqual([])
  })
  it('joins what splits back', () => {
    const args = ['--add-dir', '/a b', 'say "hi"', '']
    expect(splitArgs(joinArgs(args))).toEqual(args)
  })
  it('reads and writes a project’s list for a CLI', () => {
    const v = withProjectLaunch(undefined, '/r', 'claude', ['--chrome'])
    expect(projectLaunch(v, '/r', 'claude')).toEqual(['--chrome'])
    expect(projectLaunch(v, '/r', 'agy')).toBeUndefined()
    const w = withProjectLaunch(v, '/r', 'agy', [])
    expect(projectLaunch(w, '/r', 'agy')).toEqual([])
    expect(projectLaunch(w, '/r', 'claude')).toEqual(['--chrome'])
  })
})
