import './index.css'
import { boot } from './boot'
import { saidInsecure } from './insecure'
import { loadLanguage } from './lang'
import { createWebApi } from './web/api'
import { watchInstall } from './web/install'

// The entry of the page meshd serves (web.html).
// Before anything waits: the browser may offer the install (`beforeinstallprompt`) as early as the page loads.
watchInstall()
// lang:ok: font descriptors
const fonts = Promise.all(['15px "Onest Variable"', '700 15px "Onest Variable"', '13px "JetBrains Mono Variable"'].map((f) => document.fonts.load(f)))
void Promise.race([fonts, new Promise((r) => setTimeout(r, 1000))])
  .catch(() => {})
  .then(loadLanguage)
  .then(() => {
    const root = document.getElementById('root')!
    if (saidInsecure(root)) return
    // The components that reach the platform directly (`window.platform?.openExternal`) find it here.
    window.platform = createWebApi()
    boot(root, window.platform)
    // Installable, and quick to open again: the worker keeps only the build's hashed files (public-web/sw.js).
    if ('serviceWorker' in navigator) void navigator.serviceWorker.register('/sw.js').catch(() => {})
  })
