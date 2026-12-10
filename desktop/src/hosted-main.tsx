import './index.css'
import { boot } from './boot'
import { watchInstall } from './web/install'
import { createHostedApi } from './web/hosted'

// The hosted web client's entry (hosted.html, `pnpm build:hosted`): the same app as web-main.tsx, whose hosts are
// reached through their relay by the WebAssembly client (web/hosted.ts), not the origin that served the page.
watchInstall()
const fonts = Promise.all(['14px "Geist Variable"', '600 14px "Geist Variable"', '13px "JetBrains Mono Variable"'].map((f) => document.fonts.load(f)))
void Promise.race([fonts, new Promise((r) => setTimeout(r, 1000))])
  .catch(() => {})
  .then(() => {
    window.desktop = createHostedApi()
    boot(document.getElementById('root')!, window.desktop)
    if ('serviceWorker' in navigator) void navigator.serviceWorker.register('/sw.js').catch(() => {})
  })
