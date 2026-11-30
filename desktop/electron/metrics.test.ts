import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { afterEach, describe, expect, it } from 'vitest'
import { appendMetrics, metricsLine, validRendererMetrics } from './metrics.js'

const dirs: string[] = []
function file(): string {
  const d = mkdtempSync(path.join(tmpdir(), 'metrics-'))
  dirs.push(d)
  return path.join(d, 'metrics.jsonl')
}
afterEach(() => {
  for (const d of dirs.splice(0)) rmSync(d, { recursive: true, force: true })
})

describe('the memory journal', () => {
  it('writes one line of numbers: the app processes and the renderer, or a page that did not answer', () => {
    const line = JSON.parse(metricsLine('2026-11-30T00:00:00.000Z', [{ type: 'Browser', pid: 12, workingSet: 1000, private: 800, cpu: 0.5 }], { heapUsed: 10, heapTotal: 20, blinkAllocated: 30, blinkTotal: 40 }))
    expect(line).toEqual({
      at: '2026-11-30T00:00:00.000Z',
      apps: [{ type: 'Browser', pid: 12, workingSet: 1000, private: 800, cpu: 0.5 }],
      renderer: { heapUsed: 10, heapTotal: 20, blinkAllocated: 30, blinkTotal: 40 },
    })
    expect(JSON.parse(metricsLine('t', [], undefined)).renderer).toBeNull()
  })

  it('takes only the four figures from a page, and nothing else', () => {
    expect(validRendererMetrics({ heapUsed: 1, heapTotal: 2, blinkAllocated: 3, blinkTotal: 4 })).toEqual({ heapUsed: 1, heapTotal: 2, blinkAllocated: 3, blinkTotal: 4 })
    expect(validRendererMetrics({ heapUsed: 1, heapTotal: 2, blinkAllocated: 3 })).toBeUndefined()
    expect(validRendererMetrics({ heapUsed: -1, heapTotal: 2, blinkAllocated: 3, blinkTotal: 4 })).toBeUndefined()
    expect(validRendererMetrics({ heapUsed: '1', heapTotal: 2, blinkAllocated: 3, blinkTotal: 4 })).toBeUndefined()
    expect(validRendererMetrics(null)).toBeUndefined()
  })

  it('appends, and past its cap keeps the newest half from a line boundary', () => {
    const f = file()
    appendMetrics(f, 'one', 1000)
    appendMetrics(f, 'two', 1000)
    expect(readFileSync(f, 'utf8')).toBe('one\ntwo\n')
    // Five 200-character lines are over the cap; the oldest are dropped, never half a line.
    const lines = Array.from({ length: 5 }, (_, n) => `${n}${'x'.repeat(199)}`)
    writeFileSync(f, `${lines.join('\n')}\n`)
    appendMetrics(f, 'last', 700)
    const kept = readFileSync(f, 'utf8').trimEnd().split('\n')
    expect(kept.at(-1)).toBe('last')
    for (const l of kept) if (l !== 'last') expect(l).toHaveLength(200)
    expect(kept.length).toBeLessThan(6)
    expect(readFileSync(f, 'utf8').length).toBeLessThanOrEqual(700)
  })

  it('does nothing when the file cannot be written', () => {
    expect(() => appendMetrics('/nonexistent-dir/sub/metrics.jsonl', 'x')).not.toThrow()
  })
})
