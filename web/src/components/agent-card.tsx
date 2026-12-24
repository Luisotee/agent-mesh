import { Crown } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { getAgentProgress } from '@/actions'
import { useApp } from '@/context'
import type { Tile } from '@/dock'
import { isLead, repoName, sameRepo, statusSentence } from '@/derive'
import { AgentState } from '@/gen/agentmesh/v1/types_pb'
import { jumpTo } from '@/model'
import { cn } from '@/lib/utils'
import type { HostRuntime } from '@/model'
import { usePolled } from '@/polled'
import { shortName, STAGE_HINT, STAGE_TINT, STAGE_TONE, STAGE_WORD, stageNote, stageTarget, todoBar } from '@/stage'
import { Tip } from '@/components/ui/tooltip'
import { AgentStateIcon } from './state-icon'
import { ModelBadge } from './model-badge'
import { shownEffort, shownModel } from '../models'

/**
 * The agent card's lines, shared by the dock, Watch all and the like: a short name (a crown on a lead), the stage word in its
 * colour with what the agent does now, how far its todo list is, and the model as a footnote. The colour is never the only sign:
 * the stage is always a word. The full `about` is the name's tooltip.
 */

/** The card's top row: the state, the short name, a crown on a lead (top right). `reserve` keeps room for buttons that overlay the corner; `onOpen` is for a card whose lines let clicks through to a stretched button (the name takes the hover for its tooltip, so it opens the agent itself). */
export function CardTitle({ tile, reserve, onOpen }: { tile: Tile; reserve?: string; onOpen?: () => void }) {
  const a = tile.agent
  return (
    <span className={cn('flex min-w-0 items-center gap-1.5', reserve)}>
      <AgentStateIcon hostId={tile.hostId} agent={a} />
      <Tip label={a.about || a.name}>
        <span onClick={onOpen} className={cn('min-w-0 flex-1 truncate text-[13px] font-medium', onOpen && 'pointer-events-auto')}>{shortName(a)}</span>
      </Tip>
      {(a.needsInput > 0 || tile.stage === 'needs') && <span className="shrink-0 rounded-full bg-glow px-1.5 text-[11px] leading-4 font-semibold text-primary-foreground">Needs you</span>}
      {isLead(a) && <Crown aria-label="Lead" role="img" className="size-3.5 shrink-0 text-state-needs" />}
    </span>
  )
}

/** The stage word in its colour (a link where it goes somewhere) and what the agent does now. */
export function CardStage({ tile, workers }: { tile: Tile; workers: number }) {
  const app = useApp()
  const a = tile.agent
  const stage = tile.stage
  const doing = tile.activity || (stage ? stageNote(stage, a, tile.facts) : statusSentence(a, tile.wait, workers))
  const target = stageTarget(stage, a, tile.facts, tile.plan)
  const tone = stage ? STAGE_TONE[stage] : undefined
  const word = stage ? STAGE_WORD[stage] : undefined
  return (
    <span className="flex min-w-0 items-baseline gap-1 text-xs">
      {word && (
        <>
          <span aria-hidden className={cn('shrink-0 text-[10px]', tone!.text)}>● </span>
          <Tip label={`${word}: ${STAGE_HINT[stage!]}`}>
            {target ? (
              <button type="button" data-stage={stage} onClick={() => jumpTo(app, tile.hostId, target)} className={cn('relative z-10 shrink-0 rounded font-semibold underline-offset-2 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring', tone!.text)}>
                {word}
              </button>
            ) : (
              <span data-stage={stage} className={cn('relative z-10 shrink-0 font-semibold', tone!.text)}>{word}</span>
            )}
          </Tip>
          {doing && <span aria-hidden className="shrink-0 text-muted-foreground"> · </span>}
        </>
      )}
      <span className="min-w-0 truncate">{doing}</span>
    </span>
  )
}

/** Whether an element is on screen: false until it is seen, and always true where the browser can't tell (tests). */
export function useOnScreen<T extends Element>(): [React.RefObject<T | null>, boolean] {
  const ref = useRef<T | null>(null)
  const [seen, setSeen] = useState(typeof IntersectionObserver === 'undefined')
  useEffect(() => {
    const el = ref.current
    if (!el || typeof IntersectionObserver === 'undefined') return
    const io = new IntersectionObserver((es) => setSeen(es.some((e) => e.isIntersecting)))
    io.observe(el)
    return () => io.disconnect()
  }, [])
  return [ref, seen]
}

/**
 * How far the agent's todo list is ("3 of 5 · Run the tests"): read for a working agent whose card is on screen only; no line for a CLI the host can't read.
 * The on-screen mark is a hairline along the top edge of the card (whose own element is the positioned parent), as wide as the card, so a card
 * the strip cuts off at its right edge still counts as seen, and it is there before a plan arrives too.
 */
export function CardProgress({ tile, host }: { tile: Tile; host?: HostRuntime }) {
  const a = tile.agent
  const [ref, seen] = useOnScreen<HTMLSpanElement>()
  const got = usePolled(async () => getAgentProgress(host!.client, a.id), `${tile.key}/card`, 20_000, !!host && seen && a.state === AgentState.WORKING && !a.archived, String(a.state))
  const bar = got.value?.supported ? todoBar(got.value.plan) : undefined
  return (
    <span className="block min-w-0">
      <span ref={ref} aria-hidden className="pointer-events-none absolute inset-x-0 top-0 h-px" />
      {bar && (
        <span className="flex min-w-0 items-center gap-1.5 text-xs">
          <progress aria-label="Plan progress" max={bar.total} value={bar.done} className="h-1 w-16 shrink-0 overflow-hidden rounded bg-muted accent-primary" />
          <span className="shrink-0 tabular-nums">{bar.done} of {bar.total}</span>
          {bar.current && <span className="min-w-0 truncate text-muted-foreground" title={bar.current}>· {bar.current}</span>}
        </span>
      )}
    </span>
  )
}

/** The footnote: the model and effort as text, then the repo when it is not the run's, then the host when there are several. */
export function CardFoot({ tile, many }: { tile: Tile; many: boolean }) {
  const a = tile.agent
  const apart = !!a.repo && !!tile.leadRepo && !sameRepo(a.repo, tile.leadRepo)
  return (
    <span className="flex min-w-0 items-center gap-1.5 text-[11px] text-muted-foreground">
      <ModelBadge kind={a.kind} model={shownModel(a)} effort={shownEffort(a)} atis={a.atis} className="text-[11px]" iconClassName="size-3" />
      {apart && <span className="shrink-0 truncate">· {repoName(a.repo)}</span>}
      {a.hostName && <span className="shrink-0 truncate" title={`Runs on the paired host ${a.hostName}`}>· on {a.hostName}</span>}
      {many && <span className="shrink-0 truncate">· {tile.hostName}</span>}
    </span>
  )
}

/**
 * The stage's colour as a faint tint of the whole card, and nothing where there is no stage (a lead between turns): a project's
 * hue is one of the same palette as the stage colours, so using it here would read as a stage. It sits under the card's lines
 * (`-z-10`), so the card carries `isolate`. The state icon shows that the agent works.
 */
export function StageTint({ tile }: { tile: Tile }) {
  if (!tile.stage) return null
  return <span aria-hidden className={cn('pointer-events-none absolute inset-0 -z-10', STAGE_TINT[tile.stage])} />
}
