import { type Agent } from './gen/agentmesh/v1/types_pb'
import { repoName } from './derive'
import { en } from '@/lang'

/**
 * Where an agent is in its work, in one word the cards colour: the same rule as the host's (`AgentStage`,
 * daemon/internal/daemon/stage.go), in the words and order a row or card says it with.
 */
export type Stage = 'planning' | 'building' | 'review' | 'checks' | 'needs' | 'done' | 'failed'

export const STAGE_WORD: Record<Stage, string> = {
  planning: en('Planning'),
  building: en('Building'),
  review: en('Review'),
  checks: en('Checks'),
  needs: en('Needs you'),
  done: en('Finished'),
  failed: en('Failed'),
}

/** How urgent a stage is for the user, 0 first: what needs them, then what is on its way to them, then what works, then what is over. */
export const STAGE_RANK: Record<Stage | 'none', number> = { needs: 0, failed: 0, review: 1, checks: 1, building: 2, planning: 2, none: 3, done: 4 }

/**
 * A short name for a card, two to four words: the one its starter wrote (`spawn --title`), else the agent's name without its repo's prefix, in words
 * ("agent-mesh-knowledge-vault" in the repo `agent-mesh` is "Knowledge vault"). A name that is only the repo, or an
 * agent with no repo prefix, is read as it is.
 */
export function shortName(a: Pick<Agent, 'name' | 'repo'> & { title?: string }): string {
  if (a.title?.trim()) return a.title.trim()
  const repo = repoName(a.repo)
  let rest = a.name
  // General's agents are named general-* though its folder is setup: strip either prefix there.
  for (const prefix of repo === 'setup' ? ['general', repo] : [repo]) {
    if (prefix && rest.toLowerCase().startsWith(prefix.toLowerCase() + '-') && rest.length > prefix.length + 1) { rest = rest.slice(prefix.length + 1); break }
  }
  const words = rest.replace(/[-_]+/g, ' ').trim()
  return words ? words.charAt(0).toUpperCase() + words.slice(1) : a.name
}
