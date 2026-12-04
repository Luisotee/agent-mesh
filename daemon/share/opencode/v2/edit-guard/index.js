// A worker's shell may not write outside its worktree, for OpenCode 2 (see ../../edit-guard.js and ../guard.js).
import { EditGuard } from "../../edit-guard.js"
import { adapt } from "../guard.js"
export default adapt(EditGuard, "agent-mesh-edit-guard")
