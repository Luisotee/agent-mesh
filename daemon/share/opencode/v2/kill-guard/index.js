// No kill by pattern, for OpenCode 2 (see ../../kill-guard.js, the check, and ../guard.js, the adapter).
import { KillGuard } from "../../kill-guard.js"
import { adapt } from "../guard.js"
export default adapt(KillGuard, "agent-mesh-kill-guard")
