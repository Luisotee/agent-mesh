import { lazy, Suspense, useMemo, type ReactNode } from 'react'
import { RowsSkeleton } from './kit'

// Each page loads when it is first opened: the chat, which most visits are for, does not wait for them.
const AboutPage = lazy(() => import('./about').then((m) => ({ default: m.AboutPage })))
const AccountsPage = lazy(() => import('./accounts').then((m) => ({ default: m.AccountsPage })))
const ChangesPage = lazy(() => import('./changes').then((m) => ({ default: m.ChangesPage })))
const GuidancePage = lazy(() => import('./guidance').then((m) => ({ default: m.GuidancePage })))
const DetailsPage = lazy(() => import('./details').then((m) => ({ default: m.DetailsPage })))
const EarlierPage = lazy(() => import('./earlier').then((m) => ({ default: m.EarlierPage })))
const HostsPage = lazy(() => import('./hosts').then((m) => ({ default: m.HostsPage })))
const NewsPage = lazy(() => import('./news').then((m) => ({ default: m.NewsPage })))
const KnowledgePage = lazy(() => import('./knowledge').then((m) => ({ default: m.KnowledgePage })))
const PluginsPage = lazy(() => import('./plugins').then((m) => ({ default: m.PluginsPage })))
const ProjectSettingsPage = lazy(() => import('./project').then((m) => ({ default: m.ProjectSettingsPage })))
const PullRequestsPage = lazy(() => import('./pulls').then((m) => ({ default: m.PullRequestsPage })))
const RecordingPage = lazy(() => import('./recording').then((m) => ({ default: m.RecordingPage })))
const SecretsPage = lazy(() => import('./secrets').then((m) => ({ default: m.SecretsPage })))
const ServicesPage = lazy(() => import('./services').then((m) => ({ default: m.ServicesPage })))
const SettingsPage = lazy(() => import('./settings').then((m) => ({ default: m.SettingsPage })))
const ShellPage = lazy(() => import('./shell').then((m) => ({ default: m.ShellPage })))

/** The page an address names (`#/settings/<page>`); nothing for one this client does not have. */
export function PageAt({ page, sub }: { page: string; sub?: string }): ReactNode {
  const found = useMemo(() => {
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
      case 'changes': return <ChangesPage />
      case 'news': return <NewsPage />
      default: return null
    }
  }, [page, sub])
  return <Suspense fallback={<div className="p-6"><RowsSkeleton /></div>}>{found}</Suspense>
}
