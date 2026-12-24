import { useMemo, type ReactNode } from 'react'
import { AboutPage } from './about'
import { AccountsPage } from './accounts'
import { GuidancePage } from './guidance'
import { HostsPage } from './hosts'
import { KnowledgePage } from './knowledge'
import { PluginsPage } from './plugins'
import { SecretsPage } from './secrets'
import { ServicesPage } from './services'
import { SettingsPage } from './settings'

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
      case 'about': return <AboutPage />
      default: return null
    }
  }, [page, sub])
}
