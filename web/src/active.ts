import { AgentWaitKind, type AgentWait } from './gen/agentmesh/v1/mesh_pb'

/** An idle agent on its own background job or a wait it declared is not at rest: it will go on without anyone's message. */
export const holdsOnItsOwn = (w?: AgentWait): boolean => w?.kind === AgentWaitKind.BACKGROUND || w?.kind === AgentWaitKind.DECLARED
