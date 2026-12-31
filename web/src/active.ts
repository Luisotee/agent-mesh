import { AgentWaitKind, type AgentWait } from './gen/agentmesh/v1/mesh_pb'

/** Something of an idle agent's runs: a job or a subagent of its own, or a turn that ended this moment, until the host says what it waits on. */
export const runsAJob = (w?: AgentWait): boolean => w?.kind === AgentWaitKind.BACKGROUND || w?.kind === AgentWaitKind.SUBAGENT || w?.kind === AgentWaitKind.UNSPECIFIED

/** The same for its lead's count: what still runs after it has reported on its task is not waited for. */
export const worksForLead = (w?: AgentWait): boolean => runsAJob(w) && !w?.reported

const COMING = new Set([AgentWaitKind.DECLARED, AgentWaitKind.AGENTS, AgentWaitKind.ASK, AgentWaitKind.QUEUED, AgentWaitKind.NEXT_TASK, AgentWaitKind.CONTINUING, AgentWaitKind.NO_REPORT, AgentWaitKind.PROMISE])
/** Nothing of an idle agent's runs, and what it waits for is still coming, from someone else than the user. */
export const waitsForMore = (w?: AgentWait): boolean => !!w && (COMING.has(w.kind) || (w.kind === AgentWaitKind.ANSWER && w.from !== 'user'))
