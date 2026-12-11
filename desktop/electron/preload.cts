import { contextBridge, ipcRenderer } from 'electron'
import type { BridgeEvent, DesktopApi, NoticeClick, OpenedLink, RendererMetrics, SocketEvent } from '../shared/api.js'

const listeners = new Map<string, (e: BridgeEvent) => void>()
ipcRenderer.on('bridge:event', (_e, id: string, ev: BridgeEvent) => {
  const fn = listeners.get(id)
  if (!fn) return
  if (ev.type === 'end' || ev.type === 'error') listeners.delete(id)
  fn(ev)
})

// The memory journal: main asks every minute and this answers with the renderer's own figures (KB) and counts of what the
// page holds, never text.
// The main process is compiled without the DOM library: only the few members read here are declared.
interface PageNode {
  naturalWidth?: number
  naturalHeight?: number
  width?: number
  height?: number
}
declare const document: {
  getElementsByTagName(name: string): { length: number }
  querySelectorAll(selector: string): ArrayLike<PageNode>
}
function pixels(list: ArrayLike<PageNode>, w: 'naturalWidth' | 'width', h: 'naturalHeight' | 'height'): number {
  let n = 0
  for (const e of Array.from(list)) n += (e[w] ?? 0) * (e[h] ?? 0)
  return n
}
ipcRenderer.on('metrics:ask', () => {
  const heap = process.getHeapStatistics()
  const blink = process.getBlinkMemoryInfo()
  const images = document.querySelectorAll('img')
  const canvases = document.querySelectorAll('canvas')
  const reply: RendererMetrics = {
    heapUsed: heap.usedHeapSize,
    heapTotal: heap.totalHeapSize,
    blinkAllocated: blink.allocated,
    blinkTotal: blink.total,
    elements: document.getElementsByTagName('*').length,
    images: images.length,
    imagePixels: pixels(images, 'naturalWidth', 'naturalHeight'),
    canvases: canvases.length,
    canvasPixels: pixels(canvases, 'width', 'height'),
    terminals: document.querySelectorAll('.xterm').length,
  }
  ipcRenderer.send('metrics:reply', reply)
})

const sockets = new Map<string, (e: SocketEvent) => void>()
ipcRenderer.on('socket:event', (_e, id: string, ev: SocketEvent) => {
  const fn = sockets.get(id)
  if (!fn) return
  if (ev.type === 'close' || ev.type === 'error') sockets.delete(id)
  fn(ev)
})

let next = 0
const api: DesktopApi = {
  platform: 'electron',
  hosts: {
    list: () => ipcRenderer.invoke('hosts:list'),
    add: (h) => ipcRenderer.invoke('hosts:add', h),
    remove: (id) => ipcRenderer.invoke('hosts:remove', id),
    fixed: ipcRenderer.sendSync('hosts:fixed') as boolean,
  },
  openSocket(hostId, path, onEvent) {
    const id = String(++next)
    sockets.set(id, onEvent)
    ipcRenderer.send('socket:open', id, hostId, path)
    return {
      send: (data) => ipcRenderer.send('socket:send', id, data),
      close: () => {
        sockets.delete(id)
        ipcRenderer.send('socket:close', id)
      },
    }
  },
  links: {
    take: () => ipcRenderer.invoke('links:take'),
    onOpen(cb) {
      // Main only rings; the link itself is taken, so it is handed over once.
      const handler = () => void (ipcRenderer.invoke('links:take') as Promise<OpenedLink | undefined>).then((l) => l && cb(l))
      ipcRenderer.on('links:open', handler)
      return () => ipcRenderer.removeListener('links:open', handler)
    },
  },
  local: {
    detect: () => ipcRenderer.invoke('local:detect'),
    connect: (id) => ipcRenderer.invoke('local:connect', id),
    fix: (id, fix) => ipcRenderer.invoke('local:fix', id, fix),
  },
  openExternal: (url) => ipcRenderer.send('shell:openExternal', url),
  update: {
    status: () => ipcRenderer.invoke('update:status'),
    check: () => ipcRenderer.invoke('update:check'),
    restart: () => ipcRenderer.invoke('update:restart'),
  },
  terminalFocus: (on) => ipcRenderer.send('input:terminal', on === true),
  find: {
    start: (text, forward, again) => ipcRenderer.send('find:start', text, forward, again),
    stop: () => ipcRenderer.send('find:stop'),
    onResult(cb) {
      const handler = (_e: unknown, r: { active: number; total: number }) => cb(r)
      ipcRenderer.on('find:result', handler)
      return () => ipcRenderer.removeListener('find:result', handler)
    },
  },
  shell: {
    notify: (n) => ipcRenderer.send('shell:notify', n),
    setWaiting: (count) => ipcRenderer.send('shell:waiting', count),
    configure: (c) => ipcRenderer.send('shell:configure', c),
    onNotificationClick(cb) {
      const handler = (_e: unknown, c: NoticeClick) => cb(c)
      ipcRenderer.on('shell:click', handler)
      return () => ipcRenderer.removeListener('shell:click', handler)
    },
  },
  recorder: {
    state: (st) => ipcRenderer.send('recorder:state', st),
    systemAudio: () => ipcRenderer.invoke('recorder:systemAudio'),
    onStopRequest(cb) {
      const handler = () => cb()
      ipcRenderer.on('recorder:stop', handler)
      return () => ipcRenderer.removeListener('recorder:stop', handler)
    },
  },
  request(hostId, req, onEvent) {
    const id = String(++next)
    listeners.set(id, onEvent)
    ipcRenderer.send('bridge:request', id, hostId, req)
    return () => {
      listeners.delete(id)
      ipcRenderer.send('bridge:abort', id)
    }
  },
}
contextBridge.exposeInMainWorld('desktop', api)
