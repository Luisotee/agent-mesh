import { useEffect, useState } from 'react'
import { guidanceLog, revertGuidance, setGuidance } from '@/actions'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Chip, Chips } from '@/components/ui/chip'
import { ConfirmDialog } from '@/components/ui/confirm'
import { Textarea } from '@/components/ui/input'
import { SkeletonLines } from '@/components/ui/skeleton'
import { Fold } from '@/components/ui/collapsible'
import { useApp, useAppState, useHostState } from '@/context'
import { ActorClass } from '@/gen/agentmesh/v1/actor_pb'
import type { GuidanceVersion } from '@/gen/agentmesh/v1/guidance_pb'
import type { HostRuntime } from '@/model'

const say = (e: unknown) => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))
const when = (t?: { seconds: bigint }) => (t ? new Date(Number(t.seconds) * 1000).toLocaleString() : '')

/**
 * One scope of the user's guidance (`mesh guidance`): the text every session of that scope is told, and its history.
 * `scope` is `all`, `group:<name>` or `repo` (with the repo's `dir`). The versions come from one call, newest first, and the
 * first one's text is the guidance now. Every save and every revert is a new version, so nothing here is lost for good. On a host
 * that is not the store's home the calls go through to the home.
 */
export function GuidanceEditor({ host, scope, dir = '', hint }: { host: HostRuntime; scope: string; dir?: string; hint?: string }) {
  const readOnly = useHostState(host, (st) => st.daemon?.actor?.class === ActorClass.READ_ONLY_DEVICE)
  const [versions, setVersions] = useState<GuidanceVersion[]>()
  const [text, setText] = useState('')
  const [error, setError] = useState('')
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  const [back, setBack] = useState<GuidanceVersion>()
  const [again, setAgain] = useState(0)
  // A failed read leaves the box empty: saving then would replace guidance nobody has seen, so it stays locked until a read works.
  const [loadFailed, setLoadFailed] = useState(false)
  const current = versions?.[0]?.body ?? ''
  useEffect(() => {
    let alive = true
    void guidanceLog(host.client, scope, dir)
      .then((r) => {
        if (!alive) return
        setVersions(r.versions)
        setText(r.versions[0]?.body ?? '')
        setError('')
        setLoadFailed(false)
      })
      .catch((e) => alive && (setError(say(e)), setVersions([]), setLoadFailed(true)))
    return () => {
      alive = false
    }
  }, [host, scope, dir, again])
  async function save() {
    setBusy(true)
    setError('')
    try {
      const r = await setGuidance(host.client, scope, text.trim(), dir)
      setNote(r.unchanged ? 'Already that text: no new version.' : 'Saved.')
      setAgain((n) => n + 1)
    } catch (e) {
      setError(say(e))
    } finally {
      setBusy(false)
    }
  }
  if (!versions) return error ? <p role="alert" className="text-xs text-destructive">{error}</p> : <SkeletonLines label="Reading the guidance" lines={3} />
  return (
    <div className="flex flex-col gap-2">
      {hint && <p className="text-xs text-muted-foreground">{hint}</p>}
      <Textarea
        aria-label="Guidance text"
        rows={6}
        className="font-mono text-xs"
        value={text}
        readOnly={readOnly || loadFailed}
        placeholder={versions.length === 0 ? 'Nothing yet.' : 'Cleared: agents are told nothing here.'}
        onChange={(e) => {
          setText(e.target.value)
          setNote('')
        }}
      />
      {!readOnly && (
        <div className="flex items-center justify-end gap-2">
          {note && <span role="status" className="text-xs text-muted-foreground">{note}</span>}
          <Button size="sm" disabled={busy || loadFailed || text.trim() === current.trim()} onClick={() => void save()}>Save</Button>
        </div>
      )}
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      {versions.length > 0 && (
        <Fold title="History" summary={`${versions.length} ${versions.length === 1 ? 'version' : 'versions'}`} className="rounded-md border">
          <ul className="flex flex-col divide-y">
            {versions.map((v, i) => (
              <li key={String(v.id)} className="flex flex-col gap-1 py-2 text-xs">
                <div className="flex items-center gap-2">
                  <Chips className="min-w-0 flex-1">
                    <Chip>#{String(v.id)}</Chip>
                    <Chip>{when(v.at)}</Chip>
                    <Chip>{v.by}</Chip>
                    {i === 0 && <Chip>now</Chip>}
                  </Chips>
                  {!readOnly && i > 0 && <Button size="sm" variant="outline" onClick={() => setBack(v)}>Revert to this</Button>}
                </div>
                {v.diff && <pre className="max-h-40 overflow-auto whitespace-pre-wrap rounded bg-muted px-2 py-1 font-mono text-xs">{v.diff}</pre>}
              </li>
            ))}
          </ul>
        </Fold>
      )}
      <ConfirmDialog
        open={!!back}
        onOpenChange={(o) => !o && setBack(undefined)}
        title={`Go back to version #${back?.id ?? ''}?`}
        description="The text becomes a new version, so the present one stays in the history."
        action="Revert"
        run={async () => {
          if (!back) return
          await revertGuidance(host.client, scope, back.id, dir)
          setNote('')
          setAgain((n) => n + 1)
        }}
      />
    </div>
  )
}

/** A super project's guidance, from its sidebar menu: told to an agent started at the group and to each member repo's agents. */
export function GroupGuidanceDialog() {
  const app = useApp()
  const at = useAppState((s) => s.groupGuidance)
  const host = useAppState((s) => s.hosts.find((h) => h.info.id === at?.hostId))
  if (!at || !host) return null
  return (
    <Dialog open onOpenChange={(o) => !o && app.openGroupGuidance(undefined)}>
      <DialogContent title={`${at.name} guidance`} description="Told to every agent started at this super project, and to its member repos' agents. It wins over their rules files.">
        <GuidanceEditor host={host} scope={`group:${at.name}`} />
        <div className="flex justify-end">
          <Button variant="secondary" onClick={() => app.openGroupGuidance(undefined)}>Done</Button>
        </div>
      </DialogContent>
    </Dialog>
  )
}
