import './index.css'
import { boot } from './boot'
import { createWebApi } from './web/api'

// The web client's entry (web.html): the same app as main.tsx, with the browser's platform in place of Electron's.
const fonts = Promise.all(['14px "Geist Variable"', '600 14px "Geist Variable"', '13px "JetBrains Mono Variable"'].map((f) => document.fonts.load(f)))
void Promise.race([fonts, new Promise((r) => setTimeout(r, 1000))])
  .catch(() => {})
  .then(() => {
    // The components that reach the platform directly (`window.desktop?.openExternal`) find it here, as under Electron.
    window.desktop = createWebApi()
    boot(document.getElementById('root')!, window.desktop)
  })
