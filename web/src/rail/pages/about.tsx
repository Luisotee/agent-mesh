import { BookOpen, Download, ExternalLink, FileText, Globe, House, MessageCircle, Server, Sparkles, Waypoints, type LucideIcon } from 'lucide-react'
import { useState } from 'react'
import { updateDaemon } from '@/actions'
import { useApp, useAppState, useHostState } from '@/context'
import type { HostRuntime } from '@/model'
import { ask } from '../ask'
import { go } from '../router'
import { InstallRow } from './install'
import { Btn, Column, Group, Page, Row, Section, Tag, useReadOnly } from './kit'
import { en, t, tr } from '@/lang'

/** This page's own version and commit, stamped by the build (`vite.config.ts`). */
declare const __BUILD__: string

const REPO = 'https://github.com/Luisotee/agent-mesh'
/** The release's page on GitHub, where its notes and files are. */
const releaseUrl = (version: string) => `${REPO}/releases/tag/v${version}`
// The release notes row opens the notes built into the page (`pages/news.tsx`); `null` is not an outside link.
const LINKS: readonly (readonly [string, string | null, LucideIcon])[] = [[en('Documentation'), `${REPO}/blob/main/docs/README.md`, BookOpen], [en('Release notes'), null, FileText], [en('Report a problem'), `${REPO}/issues`, MessageCircle], [en('Source code'), REPO, Globe]]

/** Brings a computer to a newer version; the agents on it keep running. */
export const askUpdate = (host: HostRuntime, version: string, onStarted?: () => void) => ask({
  title: t('Update {name} to {version}?', { name: host.info.name, version }), text: t('Its daemon restarts and this page reconnects. Agents keep running.'), action: t('Update'),
  run: async () => {
    const r = await updateDaemon(host.client, { force: true })
    if (!r.installing) throw new Error(r.lastError || r.message || t('The host did not start the update.'))
    onStarted?.()
  },
})

export function AboutPage() {
  const app = useApp()
  const hosts = useAppState((s) => s.hosts)
  const hosted = !!app.api.browserSignIn
  return (
    <Page id="about">
      <Column>
        <Section name={t('This page')}>
          <Group>
            <Row icon={Waypoints} name="agent-mesh" chips={__BUILD__ && <Tag>{__BUILD__}</Tag>} lines={[hosted ? t('In your browser, through a relay that can’t read what passes') : t('Served by {name}', { name: hosts[0]?.info.name ?? '' })]} actions={hosted && <a href="/?home" className="inline-flex h-[34px] items-center gap-[7px] rounded-[10px] bg-soft px-[13px] text-[14.5px] font-medium hover:bg-hover coarse:h-11"><House aria-hidden className="size-4" />{t('Website')}</a>} />
            <InstallRow />
          </Group>
        </Section>
        <Section name={t('Hosts')} count={hosts.length}><Group>{hosts.map((h) => <HostRow key={h.info.id} host={h} />)}</Group></Section>
        <Section name={t('More')}><Group>{LINKS.map(([name, url, icon]) => url === null
          ? <Row key={name} icon={icon} name={<button type="button" onClick={() => go({ at: 'page', page: 'news' })} className="cursor-pointer hover:underline">{tr(name)}</button>} actions={<Sparkles aria-hidden className="mr-2 size-4 text-muted-foreground" />} />
          : <Row key={name} icon={icon} name={<a href={url} target="_blank" rel="noreferrer" className="hover:underline">{tr(name)}</a>} actions={<ExternalLink aria-hidden className="mr-2 size-4 text-muted-foreground" />} />)}</Group></Section>
      </Column>
    </Page>
  )
}

function HostRow({ host }: { host: HostRuntime }) {
  const conn = useHostState(host, (s) => s.conn.kind)
  const running = useHostState(host, (s) => s.daemon?.version ?? '')
  const latest = useHostState(host, (s) => (s.daemon?.updateAvailable ? s.daemon.latestVersion : ''))
  const readOnly = useReadOnly(host)
  const [to, setTo] = useState('')
  const at = to && to !== running
  return (
    <Row
      icon={Server} name={host.info.name} chips={running && <Tag>{running}</Tag>}
      lines={[at ? t('Updating to {version}', { version: to }) : conn === 'connecting' ? t('Connecting') : conn !== 'ready' ? '' : latest ? t('{version} is out', { version: latest }) : t('Up to date')]}
      wrong={!at && conn !== 'ready' && conn !== 'connecting' ? t('Can’t be reached') : undefined}
      actions={<>{latest && conn === 'ready' && !at && <a href={releaseUrl(latest)} target="_blank" rel="noreferrer" aria-label={t('Release notes')} className="grid size-[34px] place-items-center rounded-[10px] text-muted-foreground hover:bg-soft hover:text-foreground coarse:size-11"><FileText aria-hidden className="size-[17px]" /></a>}{!at && latest && conn === 'ready' && !readOnly && <Btn icon={Download} onClick={() => askUpdate(host, latest, () => setTo(latest))}>{t('Update')}</Btn>}</>}
    />
  )
}
