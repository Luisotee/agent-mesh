// The page's one example, and the figures it names. The project is made up. The models are what `mesh route` picks in
// balanced mode for a host with Claude Max 5x, ChatGPT Plus, Google AI Pro, OpenCode Go and a Grok Build plan, and no model that
// trains on prompts (catalog serial 40): check them again when the catalog changes.
import type { Vendor } from "@/components/marks"

export interface Model {
  vendor: Vendor
  name: string
}

export type Repo = "courtside-api" | "courtside-web"

export const LEAD = "Fix double charges"

const opus: Model = { vendor: "claude", name: "Opus 5.6 medium" }
export const sonnet: Model = { vendor: "claude", name: "Sonnet 5.6 medium" }
const sol: Model = { vendor: "other", name: "GPT-6.2 Sol high" }
export const terra: Model = { vendor: "other", name: "GPT-6.1 Terra high" }
export const ember: Model = { vendor: "other", name: "Muse Ember 1.1 high" }
/** What a build of the site moves to once Codex is at its limit: the next one in its ranking. */
export const flash: Model = { vendor: "deepseek", name: "DeepSeek V4.1 Flash high" }
export const LEAD_MODEL = opus

export const TASKS = {
  charge: { title: "Double charge", repo: "courtside-api", model: sol },
  retry: { title: "Booking retry", repo: "courtside-web", model: ember },
  calendar: { title: "Calendar on phones", repo: "courtside-web", model: terra },
  cancel: { title: "Cancel link", repo: "courtside-api", model: ember },
} satisfies Record<string, { title: string; repo: Repo; model: Model }>

export const PLAN = [
  "Take one payment key with each booking.",
  "Answer a repeated key with the first result, not with a new payment.",
  "List the members who were charged twice. Refunds stay with you.",
]

/** What a task of FrontierCode 2.0 costs Opus 5.6, as Anthropic published it on 2026-12-21 (docs/model-routing.md, "Claude 5.6"). */
export const EFFORTS = [
  { effort: "Low", cost: 1.28 },
  { effort: "Medium", cost: 1.35 },
  { effort: "High", cost: 1.82 },
  { effort: "Extra high", cost: 3.12 },
  { effort: "Max", cost: 12.68 },
]
export const EFFORTS_SOURCE = "https://www.anthropic.com/claude-opus-5-6-and-sonnet-5-6"

/** docs/install.md, "What each CLI can do here", and each adapter's `VerifiedVersions`. */
export const CLIS: { mark: Vendor; name: string; plan: string; state: string }[] = [
  { mark: "claude", name: "Claude Code", plan: "Your Claude plan", state: "Checked live" },
  { mark: "other", name: "Codex", plan: "Your ChatGPT plan", state: "Built from its documentation, not yet run by us" },
  { mark: "antigravity", name: "Antigravity", plan: "Your Google AI plan", state: "Checked live" },
  { mark: "opencode", name: "OpenCode", plan: "OpenCode Go, or models on your own machine", state: "Checked live, versions 1 and 2" },
  { mark: "xai", name: "Grok Build", plan: "Your Grok plan", state: "Checked live on the free plan" },
  { mark: "copilot", name: "GitHub Copilot", plan: "Your Copilot plan", state: "Checked live, but only runs when you name it" },
]
