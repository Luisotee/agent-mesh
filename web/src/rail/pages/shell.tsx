import { Plus, SquareTerminal, X } from 'lucide-react'
import { lazy, Suspense, useEffect, useRef, useState } from 'react'
import { closeShell, openShell } from '@/actions'
import { Skeleton } from '@/components/ui/skeleton'
import { useApp, useAppState } from '@/context'
import { repoName } from '@/derive'
import { ask } from '../ask'
import { Blank, Btn, Segments, useAct, useReadOnly, useUnreached } from './kit'
import { ProjectPage, type Of } from './of'
import { t } from '@/lang'

const TerminalView = lazy(() => import('@/components/terminal-view').then((t) => ({ default: t.TerminalView })))

export const ShellPage = ({ sub }: { sub?: string }) => <ProjectPage id="shell" sub={sub}>{(of) => <Body key={of.project.key} {...of} />}</ProjectPage>

/** The project's shells: terminals of the user's own in its folder, running on the host. */
function Body({ at, project: p }: Of) {
  const app = useApp()
  const { host } = at
  const id = host.info.id
  const unreached = useUnreached(host)
  const locked = useReadOnly(host)
  const all = useAppState((s) => s.shells[id])
  const why = useAppState((s) => s.shellsError[id])
  const { busy, act } = useAct()
  const [picked, setPicked] = useState<string>()
  const mine = (all ?? []).filter((s) => (p.group ? repoName(s.repo) === p.group : s.repo === p.repo)).sort((a, b) => Number((a.startedAt?.seconds ?? 0n) - (b.startedAt?.seconds ?? 0n)))
  const open = mine.find((s) => s.id === picked) ?? mine.at(-1)
  const up = !unreached
  useEffect(() => {
    if (up) void app.loadShells(id)
  }, [app, id, up])
  const start = () => act(async () => {
    const r = await openShell(host.client, p.repo, p.group ?? '')
    await app.loadShells(id)
    if (r.shell) setPicked(r.shell.id)
  })
  // A project with no shell gets one when the page is opened, and not again after its last is closed.
  const looked = useRef(false)
  useEffect(() => {
    if (!all || looked.current || locked) return
    looked.current = true
    if (mine.length === 0) start()
  })
  const close = () => {
    const shell = open!
    const run = () => closeShell(host.client, shell.id).then(() => app.loadShells(id))
    if (shell.exited) act(run)
    else ask({ title: t('Close this shell?'), text: t('What runs in it is stopped.'), action: t('Close'), danger: true, run })
  }
  if (unreached) return <>{unreached}</>
  if (locked) return <Blank icon={SquareTerminal}>{t('This browser may only look: it can’t open a shell')}</Blank>
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2 px-4 pb-4 max-md:px-2 max-md:pb-[max(0.5rem,env(safe-area-inset-bottom))]">
      <div className="flex flex-wrap items-center gap-1.5">
        {mine.length > 1 && <Segments label={t("Shells")} value={open?.id ?? ''} options={mine.map((s, i) => [s.id, s.exited ? t('Shell {n} (ended)', { n: i + 1 }) : t('Shell {n}', { n: i + 1 })] as const)} onPick={setPicked} />}
        <span className="flex-1" />
        {open && <Btn icon={X} onClick={close}>{t('Close')}</Btn>}
        <Btn icon={Plus} disabled={busy} onClick={start}>{t('New shell')}</Btn>
      </div>
      {why && <p role="alert" className="text-sm text-needtx">{why}</p>}
      {open ? (
        <div className="min-h-0 flex-1 overflow-hidden rounded-[14px] bg-background">
          <Suspense fallback={<Skeleton className="m-2 h-40 rounded-xl" />}><TerminalView key={open.id} host={host} shellId={open.id} active /></Suspense>
        </div>
      ) : all || why ? <Blank icon={SquareTerminal}>{t('No shell in this project')}</Blank> : <Skeleton className="h-40 rounded-xl" />}
    </div>
  )
}
