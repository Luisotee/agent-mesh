import './rail.css'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { createWebApi } from '@/web/api'
import { watchInstall } from '@/web/install'
// First: it notes how the page was opened, before the platform takes that out of the address.
import './router'
import { RailApp } from './app'
import { RAIL, wear } from './theme'

watchInstall()
wear(RAIL)
const fonts = Promise.all(['15px "Onest Variable"', '700 15px "Onest Variable"'].map((f) => document.fonts.load(f)))
void Promise.race([fonts, new Promise((r) => setTimeout(r, 1000))])
  .catch(() => {})
  .then(() => {
    window.desktop = createWebApi()
    createRoot(document.getElementById('root')!).render(<StrictMode><RailApp api={window.desktop} /></StrictMode>)
    if ('serviceWorker' in navigator) void navigator.serviceWorker.register('/sw.js').catch(() => {})
  })
