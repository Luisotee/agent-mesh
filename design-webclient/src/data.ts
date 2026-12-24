import { Bug, CloudSun, Gauge, Hammer, ListTodo, type LucideIcon, PackageCheck, ScanEye, ShoppingBag, SquareKanban } from "lucide-react"
import type { Cli } from "@/components/marks"

// Made-up projects. The states are the app's own words.
export type State = "planning" | "needs" | "building" | "review" | "merged" | "idle"

export interface Line {
  from: "you" | "agent"
  text: string
  at: string
}

/** What an agent waits for the user to answer: a plan to approve, or a question with choices. */
export type Ask =
  | { kind: "plan"; title: string; steps: string[] }
  | { kind: "question"; title: string; choices: { value: string; label: string; detail?: string }[] }

export interface Agent {
  id: string
  name: string
  icon: LucideIcon
  cli: Cli
  model: string
  effort: string
  state: State
  /** What it does right now, or did last. */
  doing: string
  lines: Line[]
  ask?: Ask
  pr?: string
}

export interface Lead extends Agent {
  at: string
  /** It finished or wrote, and the user has not looked yet. */
  unread?: boolean
  workers: Agent[]
}

export interface Project {
  id: string
  icon: LucideIcon
  tone: string
  tint: string
  computer: string
  leads: Lead[]
}

export const STATE_WORDS: Record<State, string> = {
  planning: "Planning",
  needs: "Needs you",
  building: "Building",
  review: "In review",
  merged: "Merged",
  idle: "Idle",
}

/** How many of the five steps (plan, build, review, checks, merge) are behind it. */
export const STEPS_DONE: Record<State, number> = { planning: 0, needs: 0, building: 1, review: 2, merged: 5, idle: 5 }

export const MODELS: { cli: Cli; model: string }[] = [
  { cli: "claude", model: "Opus 5.6" },
  { cli: "claude", model: "Sonnet 5.6" },
  { cli: "antigravity", model: "Gemini 3.8 Flash" },
  { cli: "opencode", model: "GLM-5.4" },
]
export const EFFORTS = ["low", "medium", "high"]

export const PROJECTS: Project[] = [
  {
    id: "shop-web",
    icon: ShoppingBag,
    tone: "#54dcc4",
    tint: "#113d3a",
    computer: "studio-mac",
    leads: [
      {
        id: "restock",
        name: "Show restock dates",
        icon: PackageCheck,
        cli: "claude",
        model: "Opus 5.6",
        effort: "medium",
        state: "building",
        at: "14:32",
        doing: "Waiting on 2 workers",
        lines: [
          { from: "you", at: "14:04", text: "Show on the product page when a sold-out item will be back. shop-api has to send the date first." },
          { from: "agent", at: "14:06", text: "Two repos, so two workers. One adds restockedAt in shop-api, the other builds the badge here against the agreed field." },
          { from: "you", at: "14:20", text: "Keep the badge out of the cart, only the product page." },
          { from: "agent", at: "14:32", text: "Told the badge worker. The one in shop-api has its plan ready, and it touches a public endpoint, so that one is yours to read." },
        ],
        workers: [
          {
            id: "field",
            name: "restockedAt in shop-api",
            icon: Hammer,
            cli: "claude",
            model: "Sonnet 5.6",
            effort: "high",
            state: "needs",
            doing: "Plan ready",
            lines: [{ from: "agent", at: "14:31", text: "I read the products route and the stock table. The date is already stored, it is only never sent." }],
            ask: {
              kind: "plan",
              title: "Add restockedAt to GET /products/:id",
              steps: [
                "Read the next delivery date from the stock table, where it already is.",
                "Add restockedAt to GET /products/:id. It is null when no delivery is planned.",
                "Describe the field in the API docs and open a pull request.",
              ],
            },
          },
          {
            id: "badge",
            name: "Product page badge",
            icon: Hammer,
            cli: "opencode",
            model: "GLM-5.4",
            effort: "high",
            state: "building",
            doing: "Checking the phone width",
            lines: [
              { from: "agent", at: "14:18", text: "The badge takes restockedAt and shows nothing when it is null. Building it with the shop's own Badge component." },
              { from: "agent", at: "14:29", text: "Lint and type check pass. Next is the phone width." },
            ],
          },
          {
            id: "look",
            name: "Badge review",
            icon: ScanEye,
            cli: "antigravity",
            model: "Gemini 3.8 Flash",
            effort: "high",
            state: "review",
            doing: "Reading 4 of 6 files",
            lines: [{ from: "agent", at: "14:30", text: "One finding so far: the date is formatted in the server's time zone, not the visitor's." }],
          },
        ],
      },
      {
        id: "filters",
        name: "Fix the search filters",
        icon: Bug,
        cli: "antigravity",
        model: "Gemini 3.8 Flash",
        effort: "medium",
        state: "idle",
        at: "13:47",
        unread: true,
        doing: "Fixed and merged",
        pr: "#212",
        lines: [
          { from: "you", at: "13:10", text: "The size filter forgets its value on reload." },
          { from: "agent", at: "13:47", text: "Fixed and merged in #212. The filter now lives in the address, so a shared link keeps it too." },
        ],
        workers: [],
      },
    ],
  },
  {
    id: "shop-api",
    icon: SquareKanban,
    tone: "#ff86c3",
    tint: "#44203a",
    computer: "studio-mac",
    leads: [
      {
        id: "limits",
        name: "Rate limit the webhook route",
        icon: Gauge,
        cli: "opencode",
        model: "GLM-5.4",
        effort: "high",
        state: "review",
        at: "14:25",
        doing: "#87 in review",
        lines: [
          { from: "you", at: "13:52", text: "A partner is flooding our webhook route. Limit it per sender." },
          { from: "agent", at: "14:25", text: "The change is up as #87. It touches untrusted input, so it also gets a separate security review." },
        ],
        workers: [
          {
            id: "limiter",
            name: "Limiter",
            icon: Hammer,
            cli: "claude",
            model: "Sonnet 5.6",
            effort: "medium",
            state: "review",
            doing: "6 of 8 checks passed",
            pr: "#87",
            lines: [{ from: "agent", at: "14:22", text: "The limit is per sender. A sender over it gets 429 with Retry-After." }],
          },
        ],
      },
    ],
  },
  {
    id: "weather",
    icon: CloudSun,
    tone: "#8fa8ff",
    tint: "#252e61",
    computer: "home-server",
    leads: [
      {
        id: "backlog",
        name: "Work through TODO.md",
        icon: ListTodo,
        cli: "claude",
        model: "Opus 5.6",
        effort: "high",
        state: "needs",
        at: "14:11",
        doing: "Sorted 9 tasks into 2 groups",
        lines: [
          { from: "you", at: "14:02", text: "/delegate work through TODO.md" },
          { from: "agent", at: "14:11", text: "Nine tasks in two groups: the forecast cache (3), and small text fixes (6). One worker and one pull request each." },
        ],
        ask: {
          kind: "question",
          title: "Which group goes first?",
          choices: [
            { value: "Both at once", label: "Both at once", detail: "They share no files" },
            { value: "Forecast cache first", label: "Forecast cache first" },
            { value: "Text fixes first", label: "Text fixes first" },
          ],
        },
        workers: [],
      },
    ],
  },
]

export const LIMITS: { cli: Cli; name: string; window: string; used: number; resets: string }[] = [
  { cli: "claude", name: "Claude Max", window: "5h", used: 42, resets: "16:10" },
  { cli: "antigravity", name: "Antigravity", window: "week", used: 78, resets: "Sunday" },
  { cli: "opencode", name: "OpenCode Go", window: "month", used: 96, resets: "1 January" },
]

export const COMPUTERS = [
  { name: "studio-mac", detail: "macOS, 6 agents", online: true },
  { name: "home-server", detail: "Linux, 1 agent", online: true },
]
