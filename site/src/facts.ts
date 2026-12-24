// The page's one example. The project is made up. The models are what `mesh route` picks in balanced mode for a host
// with Claude Max 5x, Google AI Pro, OpenCode Go, a Grok Build plan and Qwen4 35B on a local engine, and no model that
// trains on prompts (catalog serial 40): check them again when the catalog changes.
import type { Vendor } from "@/components/marks"

export interface Model {
  vendor: Vendor
  name: string
}

export const LEAD = "Fix double charges"

export const opus: Model = { vendor: "claude", name: "Opus 5.6 medium" }
export const sonnet: Model = { vendor: "claude", name: "Sonnet 5.6 medium" }
const neon: Model = { vendor: "antigravity", name: "Gemini 4 Neon high" }
/** Meta allows its mark only with permission: as in the app, the model shows that of the CLI it runs on. */
export const ember: Model = { vendor: "opencode", name: "Muse Ember 1.1 high" }
/** A model on the user's own machine, with the app's mark for one and its name as the app writes it. */
const local: Model = { vendor: "local", name: "Qwen4 35b A3b high" }
export const LEAD_MODEL = opus

/** Each with the model it starts on: the double charge is planned by one model and built by another. */
export const TASKS = {
  charge: { title: "Double charge", model: neon },
  retry: { title: "Booking retry", model: ember },
  calendar: { title: "Bigger buttons", model: local },
  cancel: { title: "Cancel link", model: ember },
} satisfies Record<string, { title: string; model: Model }>

export const PLAN = [
  "Take one payment key with each booking.",
  "Answer a repeated key with the first result, not with a new payment.",
  "List the members who were charged twice. Refunds stay with you.",
]

/** Every CLI the daemon has an adapter for (daemon/internal/adapter; `cursor` there is Grok Build, and drives `grok`). */
export const CLIS: { mark: Vendor; name: string; plan: string }[] = [
  { mark: "claude", name: "Claude Code", plan: "Your Claude plan" },
  { mark: "codex", name: "Codex", plan: "Your ChatGPT plan" },
  { mark: "antigravity", name: "Antigravity", plan: "Your Google AI plan" },
  { mark: "opencode", name: "OpenCode", plan: "OpenCode Go, or models on your own machine" },
  { mark: "xai", name: "Grok Build", plan: "Your Grok plan. The successor of Cursor's CLI" },
  { mark: "copilot", name: "GitHub Copilot", plan: "Your Copilot plan" },
]
