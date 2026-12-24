import { useMemo, type ReactNode } from 'react'
import { AboutPage } from './about'
import { AccountsPage } from './accounts'
import { GuidancePage } from './guidance'
import { DetailsPage } from './details'
import { EarlierPage } from './earlier'
import { HostsPage } from './hosts'
import { KnowledgePage } from './knowledge'
import { PluginsPage } from './plugins'
import { ProjectSettingsPage } from './project'
import { PullRequestsPage } from './pulls'
import { RecordingPage } from './recording'
import { SecretsPage } from './secrets'
import { ServicesPage } from './services'
import { SettingsPage } from './settings'
import { ShellPage } from './shell'

/** The page an address names (`#/settings/<page>`); nothing for one this client does not have. */
export function PageAt({ page, sub }: { page: string; sub?: string }): ReactNode {
  return useMemo(() => {
    switch (page) {
      case 'settings': return <SettingsPage sub={sub} />
      case 'accounts': return <AccountsPage />
      case 'hosts': return <HostsPage sub={sub} />
      case 'services': return <ServicesPage />
      case 'knowledge': return <KnowledgePage sub={sub} />
      case 'secrets': return <SecretsPage />
      case 'guidance': return <GuidancePage sub={sub} />
      case 'plugins': return <PluginsPage />
      case 'project': return <ProjectSettingsPage sub={sub} />
      case 'pulls': return <PullRequestsPage sub={sub} />
      case 'shell': return <ShellPage sub={sub} />
      case 'history': return <EarlierPage sub={sub} />
      case 'details': return <DetailsPage sub={sub} />
      case 'recording': return <RecordingPage />
      case 'about': return <AboutPage />
      default: return null
    }
  }, [page, sub])
}
