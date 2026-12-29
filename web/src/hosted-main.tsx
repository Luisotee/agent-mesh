import './index.css'
import { boot } from './boot'
import { saidInsecure } from './insecure'
import { loadLanguage } from './lang'
import { watchInstall } from './web/install'
import { createHostedApi } from './web/hosted'

// The hosted web client's entry (hosted.html, `pnpm build:hosted`): the same app as web-main.tsx, whose hosts are
// reached through their relay by the WebAssembly client (web/hosted.ts), not the origin that served the page.
watchInstall()
// lang:ok: font descriptors
const fonts = Promise.all(['15px "Onest Variable"', '700 15px "Onest Variable"', '13px "JetBrains Mono Variable"'].map((f) => document.fonts.load(f)))
void Promise.race([fonts, new Promise((r) => setTimeout(r, 1000))])
  .catch(() => {})
  .then(loadLanguage)
  .then(() => {
    const root = document.getElementById('root')!
    if (saidInsecure(root, true)) return
    window.platform = createHostedApi()
    boot(root, window.platform)
    if ('serviceWorker' in navigator) void navigator.serviceWorker.register('/sw.js').catch(() => {})
  })
