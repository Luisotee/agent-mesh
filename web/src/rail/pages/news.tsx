import { ExternalLink, Sparkles } from 'lucide-react'
import { useEffect } from 'react'
import { Markdown } from '@/components/markdown'
import { useHostState } from '@/context'
import { t, tr } from '@/lang'
import type { Release } from '@/notes'
import { isNew, seeNotes, shownReleases, useNotes } from '@/notes'
import { generalPath } from '../lists'
import { useAskOperator } from '../operator'
import { Btn, Column, Page, Tag, usePageHost, useReadOnly } from './kit'

const ALL = 'https://github.com/Luisotee/agent-mesh/releases'

/** What "Ask about this" sends for a version; the lead reads the notes on the host (`daemon/share/notes`). The link
 * is there for a host older than the page that has no notes file yet. */
const askText = (r: Release) =>
  `What changed in agent-mesh ${r.version}? Its release notes are in daemon/share/notes/${r.version}.md on this host, and at ${r.url}. Tell me what changed that matters for this setup, and which new or changed settings are worth a look. Don't change any setting unless I ask.` // lang:ok: read by the agent

/** What's new: the notes of each release this page carries (`shared/notes/notes.json`), newest first, with every version since the one last used here marked new. */
export function NewsPage() {
  const cycle = useNotes()
  // The page was opened: the title bar's "What's new" button goes.
  useEffect(() => { seeNotes() }, [])
  const host = usePageHost()
  const ready = useHostState(host, (s) => s.conn.kind) === 'ready'
  const readOnly = useReadOnly(host)
  const askOperator = useAskOperator(host)
  const general = useHostState(host, (s) => !!generalPath(s))
  const canAsk = ready && !readOnly
  const releases = cycle ? shownReleases(cycle) : []
  return (
    <Page id="news" actions={<a href={ALL} target="_blank" rel="noreferrer" className="inline-flex h-[34px] items-center gap-[7px] rounded-[10px] bg-soft px-[13px] text-[14.5px] font-medium hover:bg-hover coarse:h-11"><ExternalLink aria-hidden className="size-4" />{t('All releases')}</a>}>
      <Column>
        {releases.length === 0 ? (
          <p className="py-10 text-center text-muted-foreground">{t('No release notes yet')}</p>
        ) : (
          releases.map((r) => (
            <article key={r.version} className="flex flex-col gap-3 rounded-[14px] bg-card p-[18px]">
              <div className="flex flex-wrap items-center gap-2">
                <h2 className="text-[17px] font-bold">v{r.version}</h2>
                {cycle && isNew(cycle, r.version) && <Tag tone="done">{t('New')}</Tag>}
                <span className="flex-1" />
                {canAsk && <Btn icon={Sparkles} onClick={() => askOperator(askText(r))}>{general ? t('Ask about this') : t('Ask the Operator')}</Btn>}
              </div>
              <Markdown className="text-[15px]">{tr(r.headline)}</Markdown>
              {r.sections.map((s) => (
                <div key={s.title} className="flex flex-col gap-1.5">
                  <h3 className="text-[13px] font-bold text-muted-foreground">{tr(s.title)}</h3>
                  <Markdown className="text-[14.5px]">{s.items.map((item) => `- ${tr(item)}`).join('\n')}</Markdown>
                </div>
              ))}
            </article>
          ))
        )}
      </Column>
    </Page>
  )
}
