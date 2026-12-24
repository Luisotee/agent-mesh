import { Bell, Server, Settings, Waypoints } from 'lucide-react'
import { IconButton } from '../parts/bits'
import { go } from '../router'
import type { HostLists } from '../use'
import { Limits } from './limits'

export function TitleBar({ all }: { all: HostLists[] }) {
  return (
    <header className="relative flex h-[50px] shrink-0 items-center gap-1 px-4">
      <a href="#/" className="flex items-center gap-2.5 rounded-lg text-[15px] font-bold"><Waypoints aria-hidden className="size-5" /> agent-mesh</a>
      <div className="flex min-w-0 flex-1 justify-center"><Limits all={all} /></div>
      <IconButton icon={Bell} label="Notifications" />
      <IconButton icon={Server} label="Computers" onClick={() => go({ at: 'page', page: 'hosts' })} />
      <IconButton icon={Settings} label="Settings" onClick={() => go({ at: 'page', page: 'settings' })} />
    </header>
  )
}

export function PhoneTop({ all }: { all: HostLists[] }) {
  return (
    <header className="flex h-14 shrink-0 items-center gap-1 pr-1.5 pl-5">
      <a href="#/" className="flex min-w-0 flex-1 items-center gap-2.5 text-[17px] font-bold"><Waypoints aria-hidden className="size-6 shrink-0" /><span className="truncate">agent-mesh</span></a>
      <Limits all={all} compact />
      <IconButton icon={Bell} label="Notifications" size={21} />
      <IconButton icon={Settings} label="Settings" size={21} onClick={() => go({ at: 'page', page: 'settings' })} />
    </header>
  )
}
