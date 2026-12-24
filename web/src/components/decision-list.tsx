import { ago } from '@/dock'
import type { RunDecision } from '@/gen/agentmesh/v1/types_pb'
import { useNow } from '@/hooks'

/** What the lead decided in the run (`mesh decide`), newest as the host lists them, with who and how long ago. */
export function DecisionList({ decisions }: { decisions: RunDecision[] }) {
  const now = useNow(60_000)
  return (
    <ul className="space-y-1">
      {decisions.map((d) => {
        const at = d.at ? Number(d.at.seconds) * 1000 : 0
        return (
          <li key={d.id} className="text-xs">
            <p className="whitespace-pre-line">{d.text}</p>
            <p className="text-muted-foreground">{d.by?.name ? `${d.by.name}, ` : ''}{at ? `${ago(at, now)} ago` : ''}</p>
          </li>
        )
      })}
    </ul>
  )
}
