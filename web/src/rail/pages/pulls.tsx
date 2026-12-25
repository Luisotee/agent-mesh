import { ExternalLink, GitMerge, GitPullRequest, GitPullRequestClosed, MessageSquare, Pause, Play } from 'lucide-react'
import { holdPullRequest, sendMessage } from '@/actions'
import { useApp, useHostState } from '@/context'
import { cn } from '@/lib/utils'
import { MessageType } from '@/gen/agentmesh/v1/types_pb'
import type { PullRequest } from '@/gen/agentmesh/v1/pr_pb'
import type { HostRuntime } from '@/model'
import { useLists } from '../use'
import { openForm } from './form'
import { Blank, Btn, Column, Group, Page, Row, RowsSkeleton, Section, Tag, useAct, usePageHost, useReadOnly, useUnreached } from './kit'
import { t } from '@/lang'

const isOpen = (p: PullRequest) => p.state !== 'merged' && p.state !== 'closed'
export interface Pull { p: PullRequest; agentId: string; agent: string }

/** `sub` is a project's key, or `<host>:run:<id>`; none shows every run of the picked computer. */
export function PullRequestsPage({ sub }: { sub?: string }) {
  const lists = useLists()
  const picked = usePageHost()
  const at = lists.find((h) => sub?.startsWith(`${h.host.info.id}:`))
  const host = at?.host ?? picked
  const runId = at && sub!.startsWith(`${host.info.id}:run:`) ? sub!.slice(host.info.id.length + 5) : ''
  const project = runId ? undefined : at?.lists.projects.find((p) => p.key === sub)
  const run = useHostState(host, (s) => s.runs[runId])
  const name = project?.name ?? run?.title
  return (
    <Page id="pulls" note={name || undefined} hosts={!sub}>
      <List host={host} runs={runId ? [runId] : project ? [...project.leads, ...project.earlier].map((l) => l.run.id) : undefined} />
    </Page>
  )
}

function List({ host, runs }: { host: HostRuntime; runs?: string[] }) {
  const unreached = useUnreached(host)
  const synced = useHostState(host, (s) => s.synced)
  const byAgent = useHostState(host, (s) => s.pullRequests)
  const agents = useHostState(host, (s) => s.agents)
  const problem = useHostState(host, (s) => (s.githubProblem === '' ? '' : s.githubProblem === 'no_gh' ? t('The host has no GitHub CLI (gh), so pull requests can’t be read') : t('The host’s GitHub CLI is not logged in: run gh auth login there')))
  if (unreached) return <>{unreached}</>
  if (!synced) return <Column><RowsSkeleton /></Column>
  const all = Object.values(byAgent)
    .filter((a) => !runs || runs.includes(agents[a.agentId]?.runId ?? ''))
    .flatMap((a) => a.pullRequests.map((p): Pull => ({ p, agentId: a.agentId, agent: a.agentName })))
    .sort((a, b) => Number(b.p.number - a.p.number))
  if (all.length === 0) return <Blank icon={GitPullRequest}>{problem || t('No pull request from the runs here')}</Blank>
  return (
    <Column>
      {problem && <p className="rounded-[14px] bg-needbg px-4 py-3 text-[15px]">{problem}</p>}
      {([[t('Open', 'state'), all.filter((x) => isOpen(x.p))], [t('Merged and closed'), all.filter((x) => !isOpen(x.p))]] as const).map(([title, list]) => list.length > 0 && (
        <Section key={title} name={title} count={list.length}><Group>{list.map((x) => <PullRow key={`${x.agentId}/${x.p.url || x.p.number}`} host={host} {...x} />)}</Group></Section>
      ))}
    </Column>
  )
}

/** One pull request: its checks, a comment to the agent that made it, a hold that keeps its lead from merging it, and the way to GitHub. */
export function PullRow({ host, p, agentId, agent }: { host: HostRuntime } & Pull) {
  const app = useApp()
  const locked = useReadOnly(host)
  const { busy, act } = useAct()
  const Icon = p.state === 'merged' ? GitMerge : p.state === 'closed' ? GitPullRequestClosed : GitPullRequest
  const repo = p.url.split('/').at(-3) ?? ''
  const checks = p.checks.toLowerCase()
  const comment = () => openForm({
    title: t('Comment for {agent}', { agent }), verb: t('Send'), fields: [{ key: 'body', label: t('What to change'), kind: 'text', rows: 6 }],
    // A comment goes to the agent that wrote the pull request, as a task: it works in the same conversation, on the same branch.
    run: async (v) => {
      if (!v.text('body')) throw new Error(t('Write a comment.'))
      await sendMessage(host.client, agentId, MessageType.TASK, `Comment on ${p.url || `PR #${p.number}`}:\n\n${v.text('body')}`) /* lang:ok: read by the agent */
      app.notify(t('Comment sent'))
    },
  })
  return (
    <Row
      mark={<Icon aria-hidden className={cn(p.state === 'merged' ? 'text-state-done' : p.state === 'closed' && 'text-destructive')} />}
      name={`#${p.number} ${p.headRef || repo}`} lines={[[repo, agent].filter(Boolean).join(', ')]}
      chips={<>
        {p.draft && <Tag>{t('draft')}</Tag>}
        {checks && checks !== 'none' && <Tag tone={checks.includes('fail') ? 'failed' : /pass|success/.test(checks) ? 'done' : undefined}>{t('checks {checks}', { checks })}</Tag>}
        {p.reviewClass && p.reviewClass !== 'normal' && <Tag>{p.reviewClass}</Tag>}
        {p.held && <Tag tone="need">{t('held')}</Tag>}
      </>}
      actions={<>
        {!locked && isOpen(p) && <>
          <Btn icon={MessageSquare} aria-label={t('Comment on pull request {n}', { n: p.number })} onClick={comment}>{t('Comment')}</Btn>
          <Btn icon={p.held ? Play : Pause} disabled={busy} aria-label={p.held ? t('Release pull request {n}', { n: p.number }) : t('Hold pull request {n}', { n: p.number })} onClick={() => act(() => holdPullRequest(host.client, p.url, p.held))}>{p.held ? t('Release') : t('Hold')}</Btn>
        </>}
        {/* lang:ok: a product name */}
        {/^https:\/\//.test(p.url) && <a href={p.url} target="_blank" rel="noreferrer" aria-label={t('Open pull request {n} on GitHub', { n: p.number })} className="inline-flex h-[34px] items-center gap-[7px] rounded-[10px] bg-soft px-[13px] text-[14.5px] font-medium hover:bg-hover coarse:h-11"><ExternalLink aria-hidden className="size-4" />GitHub</a>}
      </>}
    />
  )
}
