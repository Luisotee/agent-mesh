import { Bug, CloudSun, Gauge, Hammer, type LucideIcon, Search, ShoppingBag, SquareKanban } from "lucide-react"
import type { Cli } from "@/components/marks"

// Made-up projects. The states and stages are the app's own words.
export type State = "planning" | "needs" | "building" | "review" | "merged" | "idle"

export interface Line {
  from: "you" | "agent"
  text: string
}

export interface Agent {
  id: string
  name: string
  icon: LucideIcon
  cli: Cli
  model: string
  state: State
  lines: Line[]
  plan?: string[]
  pr?: string
}

export interface Lead extends Agent {
  workers: Agent[]
}

export interface Project {
  id: string
  icon: LucideIcon
  tone: string
  tint: string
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

/** How many of the five steps (Plan, Build, Review, Checks, Merged) are behind it. */
export const STEPS_DONE: Record<State, number> = { planning: 0, needs: 0, building: 1, review: 2, merged: 5, idle: 0 }

export const PROJECTS: Project[] = [
  {
    id: "shop-web",
    icon: ShoppingBag,
    tone: "#54dcc4",
    tint: "#113d3a",
    leads: [
      {
        id: "restock",
        name: "Show restock dates",
        icon: SquareKanban,
        cli: "claude",
        model: "Opus 5.6 medium",
        state: "building",
        lines: [
          { from: "you", text: "Show on the product page when a sold-out item will be back. shop-api has to send the date first." },
          { from: "agent", text: "Two repos, so two workers. One adds restockedAt in shop-api, the other builds the badge here against the agreed field." },
          { from: "agent", text: "The badge is being built. The worker in shop-api has a plan ready and it touches a public endpoint, so I'd like you to read it." },
        ],
        workers: [
          {
            id: "field",
            name: "restockedAt in shop-api",
            icon: Hammer,
            cli: "claude",
            model: "Sonnet 5.6 high",
            state: "needs",
            lines: [{ from: "agent", text: "I read the products route and the stock table. Here is my plan. I edit nothing until it is approved." }],
            plan: [
              "Read the next delivery date from the stock table, where it already is.",
              "Add restockedAt to GET /products/:id. It is null when no delivery is planned.",
              "Describe the field in the API docs and open a pull request.",
            ],
          },
          {
            id: "badge",
            name: "Product page badge",
            icon: Hammer,
            cli: "opencode",
            model: "OpenCode Go",
            state: "building",
            lines: [
              { from: "agent", text: "The badge takes restockedAt and shows nothing when it is null. Building it with the shop's own Badge component." },
              { from: "agent", text: "Lint and type check pass. Next is the phone width." },
            ],
          },
          {
            id: "look",
            name: "Cart page review",
            icon: Search,
            cli: "antigravity",
            model: "Gemini Flash",
            state: "merged",
            lines: [{ from: "agent", text: "One finding: the total rounds before the discount. The worker fixed it, and I have nothing left to add." }],
            pr: "Cart page",
          },
        ],
      },
      {
        id: "filters",
        name: "Fix the search filters",
        icon: Bug,
        cli: "antigravity",
        model: "Gemini Flash",
        state: "idle",
        lines: [
          { from: "you", text: "The size filter forgets its value on reload." },
          { from: "agent", text: "Fixed and merged. The filter now lives in the address, so a shared link keeps it too." },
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
    leads: [
      {
        id: "limits",
        name: "Rate limit the webhook route",
        icon: Gauge,
        cli: "opencode",
        model: "OpenCode Go",
        state: "review",
        lines: [
          { from: "you", text: "A partner is flooding our webhook route. Limit it per sender." },
          { from: "agent", text: "The change is up as a pull request. It touches untrusted input, so it also gets a separate security review." },
        ],
        workers: [
          {
            id: "limiter",
            name: "Limiter",
            icon: Hammer,
            cli: "claude",
            model: "Sonnet 5.6 medium",
            state: "review",
            lines: [{ from: "agent", text: "The limit is per sender, and a sender over it gets 429 with Retry-After. The checks pass and the pull request is open." }],
            pr: "Rate limit the webhook route",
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
    leads: [
      {
        id: "backlog",
        name: "Work through TODO.md",
        icon: SquareKanban,
        cli: "claude",
        model: "Opus 5.6 high",
        state: "planning",
        lines: [
          { from: "you", text: "/delegate work through TODO.md" },
          { from: "agent", text: "I sorted the list into two groups: the forecast cache, and the small text fixes. One worker and one pull request each. Shall I start?" },
        ],
        workers: [],
      },
    ],
  },
]
