import { AudioLines, BookOpen, CircleUser, Compass, Crown, GitPullRequest, History, Info, KeyRound, Plug, Puzzle, Server, Settings, SlidersHorizontal, SquareTerminal, type LucideIcon } from 'lucide-react'

/** The pages that open over the chat, named as in the desktop app. */
export interface PageOf { id: string; name: string; icon: LucideIcon; /** Of a project or an agent: its address names it. */ of?: 'project' | 'agent' }
export const PAGES: PageOf[] = [
  { id: 'settings', name: 'Settings', icon: Settings },
  { id: 'accounts', name: 'Accounts', icon: CircleUser },
  { id: 'hosts', name: 'Hosts', icon: Server },
  { id: 'services', name: 'Connected services', icon: Plug },
  { id: 'knowledge', name: 'Knowledge', icon: BookOpen },
  { id: 'secrets', name: 'Secrets', icon: KeyRound },
  { id: 'guidance', name: 'Guidance', icon: Compass },
  { id: 'plugins', name: 'Plugins', icon: Puzzle },
  { id: 'recording', name: 'Recording', icon: AudioLines },
  { id: 'about', name: 'About', icon: Info },
  { id: 'project', name: 'Project settings', icon: SlidersHorizontal, of: 'project' },
  { id: 'pulls', name: 'Pull requests', icon: GitPullRequest, of: 'project' },
  { id: 'shell', name: 'Project shell', icon: SquareTerminal, of: 'project' },
  { id: 'history', name: 'Earlier runs', icon: History, of: 'project' },
  { id: 'details', name: 'Details', icon: Crown, of: 'agent' },
]
export const APP_PAGES = PAGES.filter((p) => !p.of)
export const pageOf = (id: string) => PAGES.find((p) => p.id === id)
