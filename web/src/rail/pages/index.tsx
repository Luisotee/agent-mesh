import { useMemo, type ReactNode } from 'react'
import { AboutPage } from './about'
import { AccountsPage } from './accounts'
import { HostsPage } from './hosts'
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
      case 'about': return <AboutPage />
      default: return null
    }
  }, [page, sub])
}
