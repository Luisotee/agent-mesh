// One made-up project, told on both pages. The picks are what `mesh route --mode balanced --pace normal` ranks first
// for each job on a host with Claude Max, Google AI Pro and OpenCode Go and no plan at a limit (catalog serial 40).
import type { Vendor } from "@/components/marks"

export interface Model {
  vendor: Vendor
  name: string
}

export interface Review {
  name: string
  model: Model
}

export type TaskId = "charge" | "cancel" | "calendar" | "help"

export interface Task {
  id: TaskId
  title: string
  model: Model
  /** Why this model, in the lead's words. */
  pick: string
  kind: string
  reviews: Review[]
  /** Why these reviews. */
  check: string
}

export const LEAD = "Fix double charges"

const opus: Model = { vendor: "claude", name: "Opus 5.6 medium" }
const sonnet: Model = { vendor: "claude", name: "Sonnet 5.6 medium" }
const neon: Model = { vendor: "antigravity", name: "Gemini 4 Neon high" }
const ember: Model = { vendor: "other", name: "Muse Ember 1.1 Free high" }
export const deepseekFree: Model = { vendor: "deepseek", name: "DeepSeek V4.1 Flash Free high" }
export const deepseekGo: Model = { vendor: "deepseek", name: "DeepSeek V4.1 Flash high" }
export const LEAD_MODEL = opus

export const TASKS: Task[] = [
  {
    id: "charge",
    title: "Double charge",
    model: opus,
    pick: "Nobody knows the cause yet, and it is about money. A strong model plans it and builds it.",
    kind: "Risky: money",
    reviews: [
      { name: "First review", model: deepseekFree },
      { name: "Second review", model: neon },
    ],
    check: "Two reviewers, one after the other. The second reads the code with the first one's findings already fixed.",
  },
  {
    id: "cancel",
    title: "Cancel link",
    model: ember,
    pick: "A small, clear change. A free model is rated good enough to write it, and a strong one checks it.",
    kind: "Security",
    reviews: [
      { name: "Security review", model: sonnet },
      { name: "Review", model: deepseekFree },
    ],
    check: "The link lets someone in without a login, so a strong model looks for ways to misuse it, on top of the normal review.",
  },
  {
    id: "calendar",
    title: "Calendar on phones",
    model: deepseekFree,
    pick: "A layout change in one screen. The free model rated for interface work takes it.",
    kind: "Routine",
    reviews: [{ name: "Review", model: ember }],
    check: "One reviewer from another vendor.",
  },
  {
    id: "help",
    title: "Help page",
    model: ember,
    pick: "Three sentences of text. Anything dearer than free would be a waste.",
    kind: "Trivial",
    reviews: [],
    check: "Only words changed. The author rereads its own work, and no reviewer is spent on it.",
  },
]

export const MESSAGE =
  "Some members get charged twice when their connection drops while booking. Find out why and fix it. The calendar is also hard to use on a phone, and people should be able to cancel from the link in their email without logging in."

export const PLAN = [
  "Give each booking one payment key and keep it when the app tries again.",
  "Answer a repeated key with the first result instead of a new payment.",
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
