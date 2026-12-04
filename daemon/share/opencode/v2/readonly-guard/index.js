// A read-only agent's shell, for OpenCode 2 (see ../../readonly-guard.js and ../guard.js).
import { ReadOnlyGuard } from "../../readonly-guard.js"
import { adapt } from "../guard.js"
export default adapt(ReadOnlyGuard, "agent-mesh-readonly-guard")
