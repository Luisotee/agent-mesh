import { AudioLines, BookOpen, CircleUser, Compass, Crown, GitPullRequest, History, Info, KeyRound, Plug, Puzzle, Server, Settings, SlidersHorizontal, Sparkles, SquareTerminal, Undo2, type LucideIcon } from 'lucide-react'
import { en } from '@/lang'

/** The pages that open over the chat, named as in the desktop app. */
export interface PageOf { id: string; name: string; icon: LucideIcon; /** Of a project or an agent: its address names it. */ of?: 'project' | 'agent' }
export const PAGES: PageOf[] = [
  { id: 'settings', name: en('Settings'), icon: Settings },
  { id: 'accounts', name: en('Accounts'), icon: CircleUser },
  { id: 'hosts', name: en('Hosts'), icon: Server },
  { id: 'services', name: en('Connected services'), icon: Plug },
  { id: 'knowledge', name: en('Knowledge'), icon: BookOpen },
  { id: 'secrets', name: en('Secrets'), icon: KeyRound },
  { id: 'guidance', name: en('Guidance'), icon: Compass },
  { id: 'plugins', name: en('Plugins'), icon: Puzzle },
  { id: 'changes', name: en('Changes'), icon: Undo2 },
  { id: 'recording', name: en('Recording'), icon: AudioLines },
  { id: 'about', name: en('About'), icon: Info },
  { id: 'news', name: en("What's new"), icon: Sparkles },
  { id: 'project', name: en('Project settings'), icon: SlidersHorizontal, of: 'project' },
  { id: 'pulls', name: en('Pull requests'), icon: GitPullRequest, of: 'project' },
  { id: 'shell', name: en('Project shell'), icon: SquareTerminal, of: 'project' },
  { id: 'history', name: en('Earlier runs'), icon: History, of: 'project' },
  { id: 'details', name: en('Details'), icon: Crown, of: 'agent' },
]
export const pageOf = (id: string) => PAGES.find((p) => p.id === id)
