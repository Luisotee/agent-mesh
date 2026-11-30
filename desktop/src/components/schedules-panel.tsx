import { CalendarClock, RefreshCw, Trash2 } from 'lucide-react'
import { useCallback, useEffect, useState } from 'react'
import { createSchedule, deleteSchedule, disableSchedule, enableSchedule, listScheduleRuns, listSchedules, type ScheduleInput } from '@/actions'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Chip } from '@/components/ui/chip'
import { ConfirmDialog } from '@/components/ui/confirm'
import { Input, Select, Textarea } from '@/components/ui/input'
import { useHostState } from '@/context'
import { SkeletonLines } from '@/components/ui/skeleton'
import { ScheduleEventKind, ScheduleMode, ScheduleRunStatus, type Schedule, type ScheduleRun } from '@/gen/agentmesh/v1/schedule_pb'
import type { HostRuntime } from '@/model'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))

const statusName = (status: ScheduleRunStatus) => (ScheduleRunStatus[status] ?? 'unknown').replace(/^SCHEDULE_RUN_STATUS_/, '').toLowerCase()
const at = (ts?: { seconds: bigint }) => (ts ? new Date(Number(ts.seconds) * 1000).toLocaleString() : '—')

const triggerText = (s: Schedule) => {
  const trig = s.trigger?.trigger
  if (trig?.case === 'cron') return `cron ${trig.value.spec}${trig.value.timezone ? ` (${trig.value.timezone})` : ''}`
  if (trig?.case === 'event') {
    const k = (ScheduleEventKind[trig.value.kind] ?? 'unknown').replace(/^SCHEDULE_EVENT_KIND_/, '').toLowerCase()
    return [k, trig.value.repo, trig.value.runId].filter(Boolean).join(' ')
  }
  return '—'
}

const targetText = (s: Schedule) =>
  s.target?.mode === ScheduleMode.WORKER
    ? `worker in ${s.target.runId} (${s.target.repo})`
    : `run "${s.target?.title}" in ${s.target?.repo}`

/** The host's schedules: the cron or event, what it starts, its newest firing, and its history. */
export function SchedulesPanel({ host }: { host: HostRuntime }) {
  const caps = useHostState(host, (s) => s.daemon?.capabilities)
  const has = !!caps?.includes('schedules')
  const [schedules, setSchedules] = useState<Schedule[]>([])
  const [loadError, setLoadError] = useState('')
  const [loading, setLoading] = useState(true)
  const [adding, setAdding] = useState(false)
  const [historyFor, setHistoryFor] = useState<string>()
  const [history, setHistory] = useState<ScheduleRun[]>([])
  const [remove, setRemove] = useState<Schedule>()
  const [actionError, setActionError] = useState('')

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const res = await listSchedules(host.client)
      setSchedules(res.schedules)
      setLoadError('')
    } catch (e) {
      setLoadError(say(e))
    } finally {
      setLoading(false)
    }
  }, [host])

  useEffect(() => {
    if (has) void load()
    else setLoading(false)
  }, [has, load])

  async function toggle(s: Schedule) {
    setActionError('')
    try {
      if (s.enabled) await disableSchedule(host.client, s.id)
      else await enableSchedule(host.client, s.id)
      await load()
    } catch (e) {
      setActionError(say(e))
    }
  }

  async function showHistory(s: Schedule) {
    if (historyFor === s.id) return setHistoryFor(undefined)
    setActionError('')
    try {
      const res = await listScheduleRuns(host.client, s.id)
      setHistory(res.runs)
      setHistoryFor(s.id)
    } catch (e) {
      setActionError(say(e))
    }
  }

  return (
    <div className="flex h-full flex-col overflow-hidden">
      <header className="flex items-center gap-2 border-b px-4 py-3">
        <CalendarClock className="size-4 text-muted-foreground" />
        <h1 className="text-sm font-medium">Schedules</h1>
        {has && !loading && <Badge className="ml-1">{schedules.length}</Badge>}
        <span className="flex-1" />
        <Button size="sm" variant="ghost" aria-label="Refresh" onClick={() => void load()} disabled={loading}>
          <RefreshCw className={loading ? 'animate-spin' : ''} />
        </Button>
        <Button size="sm" onClick={() => setAdding((v) => !v)} disabled={!has}>
          {adding ? 'Close' : 'New schedule'}
        </Button>
      </header>

      <div className="min-h-0 flex-1 overflow-auto p-4">
        {!caps ? (
          <p className="text-sm text-muted-foreground">Connecting to the host…</p>
        ) : !has ? (
          <p className="text-sm text-muted-foreground">This host’s daemon is older than the app: update it to use schedules.</p>
        ) : loadError ? (
          <p role="alert" className="text-sm text-destructive">{loadError}</p>
        ) : (
          <>
            {actionError && <p role="alert" className="mb-3 text-sm text-destructive">{actionError}</p>}
            {adding && (
              <NewSchedule
                host={host}
                onCreated={async () => {
                  setAdding(false)
                  await load()
                }}
              />
            )}
            {schedules.length === 0 && !loading && <p className="text-sm text-muted-foreground">No schedules yet.</p>}
            {loading && schedules.length === 0 && <SkeletonLines label="Reading the schedules" lines={4} />}
            <ul className="divide-y rounded-md border">
              {schedules.map((s) => (
                <li key={s.id} className="px-3 py-2">
                  <div className="flex items-center gap-2">
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-[13px] font-medium">{s.name}</span>
                      <span className="block truncate text-xs text-muted-foreground">{triggerText(s)} → {targetText(s)}</span>
                    </span>
                    <Badge className={s.enabled ? '' : 'opacity-60'}>{s.enabled ? 'on' : 'off'}</Badge>
                    <span className="hidden w-52 shrink-0 items-center justify-end gap-1 sm:flex">
                      {s.lastRun ? (
                        <>
                          <Chip>{statusName(s.lastRun.status)}</Chip>
                          <Chip>{at(s.lastRun.at)}</Chip>
                        </>
                      ) : (
                        <span className="text-xs text-muted-foreground">never fired</span>
                      )}
                    </span>
                    <Button size="sm" variant="ghost" onClick={() => void toggle(s)}>{s.enabled ? 'Disable' : 'Enable'}</Button>
                    <Button size="sm" variant="ghost" onClick={() => void showHistory(s)}>History</Button>
                    <Button size="icon" variant="ghost" aria-label={`Delete ${s.name}`} onClick={() => setRemove(s)}>
                      <Trash2 />
                    </Button>
                  </div>
                  {historyFor === s.id && (
                    <div className="mt-2 rounded-md bg-muted/40 p-2 text-xs">
                      {history.length === 0 ? (
                        <p className="text-muted-foreground">No runs yet.</p>
                      ) : (
                        <ul className="space-y-1">
                          {history.map((r) => (
                            <li key={r.id} className="flex gap-2">
                              <span className="w-36 shrink-0 text-muted-foreground">{at(r.at)}</span>
                              <span className="w-32 shrink-0">{statusName(r.status)}</span>
                              <span className="min-w-0 flex-1 truncate">{r.runId ? `run ${r.runId}` : r.detail || r.trigger}</span>
                            </li>
                          ))}
                        </ul>
                      )}
                    </div>
                  )}
                </li>
              ))}
            </ul>
          </>
        )}
      </div>
      {remove && (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setRemove(undefined)}
          title={`Delete ${remove.name}?`}
          description="Its history goes too. A run or worker it already started is not stopped."
          action="Delete"
          run={async () => {
            await deleteSchedule(host.client, remove.id)
            setRemove(undefined)
            await load()
          }}
        />
      )}
    </div>
  )
}

/** The new-schedule form: the trigger and what a fire starts. */
function NewSchedule({ host, onCreated }: { host: HostRuntime; onCreated: () => Promise<void> }) {
  const [kind, setKind] = useState<'cron' | 'event'>('cron')
  const [name, setName] = useState('')
  const [cron, setCron] = useState('0 9 * * *')
  const [timezone, setTimezone] = useState('')
  const [event, setEvent] = useState<ScheduleEventKind>(ScheduleEventKind.PR_OPENED)
  const [eventRepo, setEventRepo] = useState('')
  const [mode, setMode] = useState<ScheduleMode>(ScheduleMode.RUN)
  const [title, setTitle] = useState('')
  const [runId, setRunId] = useState('')
  const [repo, setRepo] = useState('')
  const [task, setTask] = useState('')
  const [cli, setCli] = useState('claude')
  const [tier, setTier] = useState('mid')
  const [about, setAbout] = useState('')
  const [catchUp, setCatchUp] = useState(false)
  const [dailyLimit, setDailyLimit] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  async function submit() {
    setError('')
    const wanted = dailyLimit.trim()
    const limit = wanted === '' ? 0 : Number(wanted)
    if (!Number.isInteger(limit) || limit < -1) {
      setError('The daily limit is a whole number, or -1 for none.')
      return
    }
    setBusy(true)
    try {
      const input: ScheduleInput = {
        name,
        mode,
        repo,
        task,
        cli,
        tier,
        about,
        disabled: false,
        catchUp,
        dailyLimit: limit,
      }
      if (kind === 'cron') {
        input.cron = cron
        input.timezone = timezone
      } else {
        input.event = event
        input.eventRepo = eventRepo
      }
      if (mode === ScheduleMode.RUN) input.title = title
      else input.runId = runId
      await createSchedule(host.client, input)
      await onCreated()
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form
      className="mb-4 grid gap-2 rounded-md border p-3 sm:grid-cols-2"
      onSubmit={(e) => {
        e.preventDefault()
        void submit()
      }}
    >
      <label className="grid gap-1 text-xs">Name<Input value={name} onChange={(e) => setName(e.target.value)} placeholder="nightly audit" required /></label>
      <label className="grid gap-1 text-xs">
        Trigger
        <Select value={kind} onChange={(e) => setKind(e.target.value as 'cron' | 'event')}>
          <option value="cron">cron</option>
          <option value="event">event</option>
        </Select>
      </label>
      {kind === 'cron' ? (
        <>
          <label className="grid gap-1 text-xs">Cron (minute hour day month weekday)<Input value={cron} onChange={(e) => setCron(e.target.value)} required /></label>
          <label className="grid gap-1 text-xs">Timezone (IANA, empty = host)<Input value={timezone} onChange={(e) => setTimezone(e.target.value)} placeholder="America/Sao_Paulo" /></label>
        </>
      ) : (
        <>
          <label className="grid gap-1 text-xs">
            Event
            <Select value={String(event)} onChange={(e) => setEvent(Number(e.target.value) as ScheduleEventKind)}>
              <option value={ScheduleEventKind.PR_OPENED}>a PR is opened</option>
              <option value={ScheduleEventKind.CI_FAILED}>CI fails</option>
              <option value={ScheduleEventKind.RUN_FINISHED}>a run finishes</option>
            </Select>
          </label>
          <label className="grid gap-1 text-xs">Only this repo (empty = any)<Input value={eventRepo} onChange={(e) => setEventRepo(e.target.value)} /></label>
        </>
      )}
      <label className="grid gap-1 text-xs">
        Starts
        <Select value={String(mode)} onChange={(e) => setMode(Number(e.target.value) as ScheduleMode)}>
          <option value={ScheduleMode.RUN}>a new run</option>
          <option value={ScheduleMode.WORKER}>a worker in an open run</option>
        </Select>
      </label>
      {mode === ScheduleMode.RUN ? (
        <label className="grid gap-1 text-xs">Run title<Input value={title} onChange={(e) => setTitle(e.target.value)} required /></label>
      ) : (
        <label className="grid gap-1 text-xs">Run id<Input value={runId} onChange={(e) => setRunId(e.target.value)} required /></label>
      )}
      <label className="grid gap-1 text-xs">Repo (a path or a repos.dir name)<Input value={repo} onChange={(e) => setRepo(e.target.value)} required /></label>
      <label className="grid gap-1 text-xs">CLI<Input value={cli} onChange={(e) => setCli(e.target.value)} placeholder="claude" /></label>
      <label className="grid gap-1 text-xs">Tier<Input value={tier} onChange={(e) => setTier(e.target.value)} placeholder="mid" /></label>
      <label className="grid gap-1 text-xs">
        Daily limit (empty = the default)
        <Input value={dailyLimit} onChange={(e) => setDailyLimit(e.target.value)} inputMode="numeric" placeholder="-1 = none" />
      </label>
      <label className="grid gap-1 text-xs sm:col-span-2">Task<Textarea value={task} onChange={(e) => setTask(e.target.value)} required /></label>
      {mode === ScheduleMode.WORKER && (
        <label className="grid gap-1 text-xs sm:col-span-2">What the worker is for<Input value={about} onChange={(e) => setAbout(e.target.value)} required /></label>
      )}
      {kind === 'cron' && (
        <label className="flex items-center gap-2 text-xs sm:col-span-2">
          <input type="checkbox" checked={catchUp} onChange={(e) => setCatchUp(e.target.checked)} />
          Fire once for a slot missed while the daemon was down
        </label>
      )}
      {error && <p role="alert" className="text-xs text-destructive sm:col-span-2">{error}</p>}
      <div className="flex justify-end gap-2 sm:col-span-2">
        <Button type="submit" disabled={busy}>Create</Button>
      </div>
    </form>
  )
}
