import './index.css'
import { boot } from './boot'
import { createWebApi } from './web/api'
import { watchInstall } from './web/install'

// The entry of the page meshd serves (web.html).
// Before anything waits: the browser may offer the install (`beforeinstallprompt`) as early as the page loads.
watchInstall()
const fonts = Promise.all(['14px "Geist Variable"', '600 14px "Geist Variable"', '13px "JetBrains Mono Variable"'].map((f) => document.fonts.load(f)))
void Promise.race([fonts, new Promise((r) => setTimeout(r, 1000))])
  .catch(() => {})
  .then(() => {
    // The components that reach the platform directly (`window.desktop?.openExternal`) find it here.
    window.desktop = createWebApi()
    boot(document.getElementById('root')!, window.desktop)
    // Installable, and quick to open again: the worker keeps only the build's hashed files (public-web/sw.js).
    if ('serviceWorker' in navigator) void navigator.serviceWorker.register('/sw.js').catch(() => {})
  })
