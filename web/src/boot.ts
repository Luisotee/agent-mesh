import { StrictMode, createElement } from 'react'
import { createRoot } from 'react-dom/client'
import type { PlatformApi } from '../shared/api'
import { RailApp } from './rail/app'
import { RAIL, wear } from './rail/theme'
import { t } from '@/lang'

/**
 * Starts the app in `root`. A failure while it starts is written into the page, as text: a window that stays blank
 * and says nothing (a build with no theme files was one) leaves the user nothing to report.
 */
export function boot(root: HTMLElement, api: PlatformApi): void {
  try {
    wear(RAIL)
    createRoot(root).render(createElement(StrictMode, null, createElement(RailApp, { api })))
  } catch (e) {
    const pre = document.createElement('pre')
    pre.setAttribute('role', 'alert')
    pre.style.cssText = 'margin:0;padding:16px;white-space:pre-wrap;font:13px monospace;color:#ff9d9d;background:#19181d'
    pre.textContent = t('agent-mesh could not start: {error}', { error: e instanceof Error ? e.message : String(e) })
    root.replaceChildren(pre)
    throw e
  }
}
