import { appendFileSync, readFileSync, statSync, writeFileSync } from 'node:fs'
import type { RendererMetrics } from '../shared/api.js'

/**
 * The memory journal: one JSON line every five minutes in the user-data folder, so the user's own machine (Windows
 * included, where the renderer was seen at 450–880 MB) can be read afterwards. Main writes it from numbers only: the
 * process metrics Electron reports, and the figures the preload reads of the renderer. Nothing reaches a host.
 */

/** One process of the app, as `app.getAppMetrics()` reports it (all memory in KB). */
export interface ProcessLine {
  type: string
  pid: number
  /** Pinned to physical RAM (`workingSetSize`). */
  workingSet: number
  /** Not shared with other processes (`privateBytes`, Windows only: 0 elsewhere). */
  private: number
  /** CPU percent since the previous sample. */
  cpu: number
}

export const METRICS_MAX_BYTES = 5 << 20

/** One journal line. */
export function metricsLine(at: string, apps: ProcessLine[], renderer: RendererMetrics | undefined): string {
  return JSON.stringify({ at, apps, renderer: renderer ?? null })
}

/** Appends a line; past `maxBytes` the file keeps its newest half, cut at a line boundary. Best-effort: never throws. */
export function appendMetrics(file: string, line: string, maxBytes = METRICS_MAX_BYTES): void {
  try {
    appendFileSync(file, `${line}\n`)
    if (statSync(file).size <= maxBytes) return
    const text = readFileSync(file, 'utf8')
    const half = text.slice(Math.floor(text.length / 2))
    const cut = half.indexOf('\n')
    writeFileSync(file, cut >= 0 ? half.slice(cut + 1) : half)
  } catch {
    // A full disk or a removed folder must not break the app: the journal is a diagnostic, not a feature.
  }
}

/** The preload's answer, if it is the four numbers it should be. */
export function validRendererMetrics(v: unknown): RendererMetrics | undefined {
  if (typeof v !== 'object' || v === null) return undefined
  const r = v as Record<string, unknown>
  const nums = ['heapUsed', 'heapTotal', 'blinkAllocated', 'blinkTotal'] as const
  for (const k of nums) if (typeof r[k] !== 'number' || !Number.isFinite(r[k]) || r[k] < 0) return undefined
  return { heapUsed: r.heapUsed as number, heapTotal: r.heapTotal as number, blinkAllocated: r.blinkAllocated as number, blinkTotal: r.blinkTotal as number }
}
