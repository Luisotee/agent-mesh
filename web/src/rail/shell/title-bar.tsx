import { AudioLines, Search, Server, Settings, Waypoints } from 'lucide-react'
import { IconButton } from '../parts/bits'
import { go } from '../router'
import type { HostLists } from '../use'
import { RecordingPill } from '../recording'
import { BellButton } from './bell'
import { Limits } from './limits'
import { palette } from './palette'
import { t } from '@/lang'

export function TitleBar({ all }: { all: HostLists[] }) {
  return (
    <header className="relative flex h-[50px] shrink-0 items-center gap-1 px-4">
      <a href="#/" className="flex items-center gap-2.5 rounded-lg text-[15px] font-bold"><Waypoints aria-hidden className="size-5" /> agent-mesh</a> {/* lang:ok: product name */}
      <div className="flex min-w-0 flex-1 justify-center"><Limits all={all} /></div>
      <IconButton icon={Search} label={t("Search")} onClick={() => palette.setState({ open: 'search' })} />
      <RecordingPill />
      <IconButton icon={AudioLines} label={t("Recordings")} onClick={() => go({ at: 'page', page: 'recording' })} />
      <BellButton all={all} />
      <IconButton icon={Server} label={t("Computers")} onClick={() => go({ at: 'page', page: 'hosts' })} />
      <IconButton icon={Settings} label={t("Settings")} onClick={() => go({ at: 'page', page: 'settings' })} />
    </header>
  )
}

export function PhoneTop({ all }: { all: HostLists[] }) {
  return (
    <header className="flex h-14 shrink-0 items-center gap-1 pr-1.5 pl-5">
      <a href="#/" className="flex min-w-0 flex-1 items-center gap-2.5 text-[17px] font-bold"><Waypoints aria-hidden className="size-6 shrink-0" /><span className="truncate">agent-mesh</span></a> {/* lang:ok: product name */}
      <RecordingPill />
      <Limits all={all} compact />
      <IconButton icon={Search} label={t("Search")} size={21} onClick={() => palette.setState({ open: 'search' })} />
      <BellButton all={all} phone />
      <IconButton icon={Settings} label={t("Settings")} size={21} onClick={() => go({ at: 'page', page: 'settings' })} />
    </header>
  )
}
