import { Check, GitBranch, Loader2, Monitor } from 'lucide-react'
import { lazy, Suspense, useEffect, useState } from 'react'
import { useStore } from 'zustand'
import { hello, openSetupTerminal } from '@/actions'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Skeleton } from '@/components/ui/skeleton'
import { VendorIcon } from '@/components/vendor-icon'
import { useApp, useAppState, useHostState } from '@/context'
import { CliLogin, type CliInfo, type HelloResponse } from '@/gen/agentmesh/v1/mesh_pb'
import { t, tr } from '@/lang'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { refusal } from '@/models'
import { GIT, kindsOff, openSetup, productName, setupOf, setupStore, type SetupStepName } from '@/setup'
import { useReadOnly } from './pages/kit'
import { Action } from './parts/bits'

const TerminalView = lazy(() => import('@/components/terminal-view').then((m) => ({ default: m.TerminalView })))

/** The host's setup state and whether its card is on screen: while something is missing, and until Continue after it. */
export function useSetupCard(host: HostRuntime) {
  const daemon = useHostState(host, (s) => s.daemon)
  const off = useHostState(host, (s) => JSON.stringify(kindsOff(s.settings)))
  const id = host.info.id
  const skipped = useStore(setupStore, (s) => !!s.skipped[id])
  const seen = useStore(setupStore, (s) => !!s.seen[id])
  const setup = setupOf(daemon, JSON.parse(off) as string[])
  const show = !!setup && !skipped && (setup.needed || seen)
  useEffect(() => {
    if (show && !seen) setupStore.setState((s) => ({ seen: { ...s.seen, [id]: true } }))
  }, [show, seen, id])
  return show ? setup : undefined
}

/** "Get this computer ready": Git, then the coding agents, each with its one next step. */
export function SetupCard({ host, setup, hideSkip, className }: { host: HostRuntime; setup: NonNullable<ReturnType<typeof setupOf>>; /** The page waits for this computer: no way past the card. */ hideSkip?: boolean; className?: string }) {
  const app = useApp()
  const daemon = useHostState(host, (s) => s.daemon)!
  const readOnly = useReadOnly(host)
  const fresh = useStore(setupStore, (s) => s.installed)
  const [others, setOthers] = useState(false)
  const id = host.info.id
  const installed = setup.clis.filter((c) => c.installed)
  const missing = setup.clis.filter((c) => !c.installed)
  // The one filled button: the first thing left to do. With no CLI installed none is chosen for the user.
  const first = setup.gitMissing && daemon.gitInstallCommand ? GIT : installed.find((c) => c.login === CliLogin.OUT)?.kind
  const act = (kind: string, step: SetupStepName, label: string) =>
    !readOnly && <Action fill={first === kind && setup.needed ? 'accent' : 'soft'} onClick={() => openSetup(app.api, host, kind, step)}>{label}</Action>
  // An older host marks a command with backticks.
  const gitNote = setup.gitMissing && !daemon.gitInstallCommand && tr(daemon.gitInstallNote.replaceAll('`', ''))
  const gitPage = (gitNote || '').match(/https:\/\/\S+/)?.[0]
  const row = (c: CliInfo) => {
    const out = c.installed && c.login === CliLogin.OUT
    return (
      <Row key={c.kind} icon={<VendorIcon decorative kind={c.kind} className="size-5" />} name={productName(c.kind)} state={!c.installed ? 'missing' : out ? 'out' : 'ready'}
        notes={[!c.installed && c.kind === 'opencode' && t('Has free models, no sign-in needed'), c.installed && c.sessionFiles && fresh[`${id}/${c.kind}`] && t('Sessions already open need a restart'), c.installed && c.sessionFilesNote && tr(c.sessionFilesNote), !c.installed && c.installNote && tr(c.installNote)]}
        action={out ? act(c.kind, 'login', t('Sign in')) : !c.installed && act(c.kind, 'install', c.installCommand ? t('Install') : t('Open install page'))} />
    )
  }
  return (
    <section aria-labelledby={`setup-${id}`} className={cn('flex w-full flex-col rounded-2xl bg-card px-4 py-5 text-left sm:px-5', className)}>
      <h2 id={`setup-${id}`} className="text-xl leading-tight font-bold tracking-tight">{t('Get this computer ready')}</h2>
      <p className="mt-1.5 text-sm text-muted-foreground">{t('Agents run on this computer. They need Git and at least one coding agent, signed in.')}</p>
      <p className="mt-2 flex items-center gap-1.5 text-[13px] font-semibold text-muted-foreground"><Monitor aria-hidden className="size-3.5" />{host.info.name}</p>
      <ul className="mt-3 divide-y">
        <Row icon={<GitBranch aria-hidden className="size-5" />} name="Git" state={setup.gitMissing ? 'missing' : 'ready'} // lang:ok: a name
          notes={[setup.gitMissing && t('Agents use it to work on their own copy of your code.'), setup.gitMissing && gitNote]}
          action={setup.gitMissing && (daemon.gitInstallCommand ? act(GIT, 'install', t('Install')) : !!gitPage && <Action fill="soft" onClick={() => void app.api.openExternal(gitPage)}>{t('Open install page')}</Action>)} />
        {installed.map(row)}
      </ul>
      {installed.length === 0 && <h3 className="mt-3 border-t pt-4 text-sm font-bold">{t('Install one of these')}</h3>}
      {(installed.length === 0 || others) && <ul className="divide-y transition-opacity duration-200 ease-out starting:opacity-0 motion-reduce:transition-none">{missing.map(row)}</ul>}
      {installed.length > 0 && missing.length > 0 && !others && <button type="button" onClick={() => setOthers(true)} className="mt-1 h-9 cursor-pointer self-start text-sm font-semibold text-muted-foreground hover:text-foreground coarse:h-11">{t('Other coding agents')}</button>}
      {!(hideSkip && setup.needed) && (
        <div className="mt-3 flex items-center justify-end gap-3 border-t pt-4">
          {setup.needed
            ? <button type="button" onClick={() => setupStore.setState((s) => ({ skipped: { ...s.skipped, [id]: true } }))} className="h-9 cursor-pointer text-sm font-semibold text-muted-foreground hover:text-foreground coarse:h-11">{t('Skip for now')}</button>
            : <><p role="status" className="min-w-0 flex-1 text-sm font-bold">{t('This computer is ready')}</p><Action fill="accent" onClick={() => setupStore.setState((s) => ({ seen: { ...s.seen, [id]: false } }))}>{t('Continue')}</Action></>}
        </div>
      )}
    </section>
  )
}

function Row({ icon, name, state, notes, action }: { icon: React.ReactNode; name: string; state: 'ready' | 'missing' | 'out'; notes: (string | false | undefined)[]; action: React.ReactNode }) {
  return (
    <li className="flex min-h-14 items-center gap-3 py-2.5">
      <span className="grid size-8 shrink-0 place-items-center">{icon}</span>
      <span className="min-w-0 flex-1">
        <span className="block text-[15px] font-semibold">{name}</span>
        <span className={cn('flex items-center gap-1 text-[13px]', state === 'ready' ? 'text-state-done' : state === 'out' ? 'text-needtx' : 'text-muted-foreground')}>
          {state === 'ready' && <Check aria-hidden className="size-3.5 transition-[opacity,scale] duration-200 ease-out starting:scale-90 starting:opacity-0 motion-reduce:transition-none" />}
          {state === 'ready' ? t('Ready') : state === 'out' ? t('Not signed in') : t('Not installed')}
        </span>
        {notes.map((n) => !!n && <span key={n} className="block text-[13px] break-words text-muted-foreground">{n}</span>)}
      </span>
      {action}
    </li>
  )
}

/** The one install or sign-in that is open: the command first, then its terminal until the host says it came true. */
export function SetupDialog() {
  const run = useStore(setupStore, (s) => s.run)
  const hosts = useAppState((s) => s.hosts)
  const host = run && hosts.find((h) => h.info.id === run.hostId)
  const close = () => setupStore.setState({ run: undefined })
  const name = run ? productName(run.kind) : ''
  return (
    <Dialog open={!!host} onOpenChange={(o) => !o && close()}>
      <DialogContent className="w-[min(46rem,calc(100vw-1rem))]" title={run?.step === 'login' ? t('Sign in to {name}', { name }) : t('Install {name}', { name })}>
        {host && run && <Running key={`${run.hostId}/${run.kind}/${run.step}`} host={host} kind={run.kind} step={run.step} onClose={close} />}
      </DialogContent>
    </Dialog>
  )
}

/** What the host runs for this, as its `Hello` words it. */
const commandOf = (d: HelloResponse, kind: string, step: SetupStepName) => {
  if (kind === GIT) return d.gitInstallCommand
  const c = d.cliInfo.find((x) => x.kind === kind)
  return (step === 'install' ? c?.installCommand : c?.loginCommand) ?? ''
}

function Running({ host, kind, step, onClose }: { host: HostRuntime; kind: string; step: SetupStepName; onClose: () => void }) {
  const app = useApp()
  const daemon = useHostState(host, (s) => s.daemon)!
  const cli = daemon.cliInfo.find((c) => c.kind === kind)
  const [term, setTerm] = useState<{ id: string; url: string; command: string; wasIn: boolean }>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [exit, setExit] = useState<number>()
  // The host looks again after the terminal ends: not installed or signed in is only said after that had its time.
  const [late, setLate] = useState(false)
  const done = !!term && (step === 'login'
    ? (cli?.login === CliLogin.IN && !term.wasIn) || (exit === 0 && cli?.login !== CliLogin.OUT)
    : kind === GIT ? !daemon.gitMissing : !!cli?.installed)
  const name = productName(kind)
  const signInNext = done && step === 'install' && cli?.login === CliLogin.OUT

  useEffect(() => {
    if (!term || done || late) return
    const every = setInterval(() => void hello(host.client).then((h) => host.store.setState({ daemon: h }), () => undefined), 2000)
    return () => clearInterval(every)
  }, [host, term, done, late])
  useEffect(() => {
    if (exit === undefined) return
    const wait = setTimeout(() => setLate(true), 8000)
    return () => clearTimeout(wait)
  }, [exit])
  useEffect(() => {
    if (done && step === 'install' && kind !== GIT) setupStore.setState((s) => ({ installed: { ...s.installed, [`${host.info.id}/${kind}`]: true } }))
  }, [done, step, kind, host])

  async function start() {
    setBusy(true)
    setError('')
    setExit(undefined)
    setLate(false)
    setTerm(undefined)
    try {
      const r = await openSetupTerminal(host.client, kind, step)
      setTerm({ id: r.terminalId, url: r.url, command: r.command, wasIn: cli?.login === CliLogin.IN })
    } catch (e) {
      setError(refusal(e))
    } finally {
      setBusy(false)
    }
  }

  if (!term)
    return (
      <>
        <p className="text-sm text-muted-foreground">{t('This command runs on {host}:', { host: host.info.name })}</p>
        <code className="rounded-xl bg-term px-3.5 py-3 font-mono text-[13px] break-all text-foreground select-all">{commandOf(daemon, kind, step)}</code>
        {error && <p role="alert" className="text-sm break-words text-destructive">{error}</p>}
        <div className="flex justify-end gap-2">
          <Action onClick={onClose}>{t('Cancel')}</Action>
          <Action fill="accent" disabled={busy} onClick={() => void start()}>{step === 'login' ? t('Sign in') : t('Install')}</Action>
        </div>
      </>
    )
  const failed = !done && late
  return (
    <>
      {!done && !failed && <code className="font-mono text-[12.5px] break-all text-muted-foreground">{term.command}</code>}
      {done && <p role="status" className="flex items-center gap-2 text-[15px] font-bold transition-opacity duration-200 ease-out starting:opacity-0 motion-reduce:transition-none"><Check aria-hidden className="size-5 text-state-done" />{step === 'install' && (signInNext || kind === GIT) ? t('{name} is installed', { name }) : t('{name} is ready', { name })}</p>}
      {failed && <p role="alert" className="text-sm font-semibold text-needtx">{step === 'login' ? t('{name} is still not signed in. The terminal says why.', { name }) : t('{name} is still not installed. The terminal says why.', { name })}</p>}
      {!done && /^https:\/\//.test(term.url) && <Action fill="accent" className="self-start" onClick={() => app.api.openExternal(term.url)}>{t('Open the sign-in page')}</Action>}
      {/* PowerShell's first start on a new Windows leaves the terminal blank for a while. */}
      {!done && step === 'install' && exit === undefined && <p role="status" className="flex items-center gap-2 text-sm font-semibold"><Loader2 aria-hidden className="size-4 shrink-0 animate-spin motion-reduce:animate-none" />{t('Installing. The terminal can stay blank for a minute at first.')}</p>}
      {/* Kept once it has ended: what it printed is why it failed. */}
      <div className={cn('flex h-72 min-h-0 shrink flex-col overflow-hidden rounded-xl bg-term p-2', done && exit !== undefined && 'hidden')}>
        <Suspense fallback={<Skeleton className="m-2 h-40 rounded-xl" />}><TerminalView key={term.id} host={host} loginId={term.id} active onEnd={setExit} /></Suspense>
      </div>
      <div className="flex justify-end gap-2">
        <Action fill={done && !signInNext ? 'accent' : 'soft'} onClick={onClose}>{t('Close')}</Action>
        {failed && <Action fill="accent" disabled={busy} onClick={() => void start()}>{t('Try again')}</Action>}
        {signInNext && <Action fill="accent" onClick={() => setupStore.setState({ run: { hostId: host.info.id, kind, step: 'login' } })}>{t('Sign in')}</Action>}
      </div>
    </>
  )
}
