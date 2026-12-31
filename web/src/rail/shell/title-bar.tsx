import { AudioLines, Search, Server, Settings, Sparkles, Waypoints } from 'lucide-react'
import { IconButton } from '../parts/bits'
import { go } from '../router'
import type { HostLists } from '../use'
import { RecordingPill } from '../recording'
import { BellButton } from './bell'
import { Limits } from './limits'
import { palette } from './palette'
import { showNewsButton, useNotes } from '@/notes'
import { t } from '@/lang'

/** "What's new": what changed since the version last used in this browser, for a look before it goes (opened, or after three days). */
function WhatsNewButton({ compact }: { compact?: boolean }) {
  const cycle = useNotes()
  if (!showNewsButton(cycle)) return null
  const label = t("What's new")
  const open = () => go({ at: 'page', page: 'news' })
  if (compact) return <IconButton icon={Sparkles} label={label} size={21} onClick={open} />
  return (
    <button type="button" onClick={open} className="inline-flex h-[34px] shrink-0 cursor-pointer items-center gap-1.5 rounded-[10px] bg-soft px-2.5 text-[13.5px] font-medium whitespace-nowrap hover:bg-hover coarse:h-11">
      <Sparkles aria-hidden className="size-4 text-state-done" />
      <span>{label}</span>
    </button>
  )
}

export function TitleBar({ all }: { all: HostLists[] }) {
  return (
    <header className="relative flex h-[50px] shrink-0 items-center gap-1 px-4">
      <a href="#/" className="flex items-center gap-2.5 rounded-lg text-[15px] font-bold"><Waypoints aria-hidden className="size-5" /> agent-mesh</a> {/* lang:ok: product name */}
      <div className="flex min-w-0 flex-1 justify-center"><Limits all={all} /></div>
      <WhatsNewButton />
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
      <WhatsNewButton compact />
      <Limits all={all} compact />
      <IconButton icon={Search} label={t("Search")} size={21} onClick={() => palette.setState({ open: 'search' })} />
      <BellButton all={all} phone />
      <IconButton icon={Settings} label={t("Settings")} size={21} onClick={() => go({ at: 'page', page: 'settings' })} />
    </header>
  )
}
