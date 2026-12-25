// Parts of the real app, one at a time. Sizes, weights, colours and words are those of app/crates/app/src
// (the file is named at each part); the page scales a part as a whole with `zoom`.
import { Check, ChevronDown, Clock, Crown, Hammer, ListChecks, type LucideIcon, Pencil, ScanEye, Volleyball, Wrench } from "lucide-react"
import type { ReactNode } from "react"
import { Mark, type Vendor } from "@/components/marks"
import { currentLanguage, en, t, tr } from "@/lang"
import { cn } from "@/lib/utils"
import { LEAD_MODEL, type Model } from "@/facts"

/** What an agent does now. The word and the icon belong together. */
export type Doing = "Planning" | "Building" | "Reviewing" | "Checks" | "Waiting" | "Reviewed" | "Finished" // lang:ok

/** The words of `Doing` stay English in the code, and are drawn through `tr`. */
export const DOING: Doing[] = [en("Planning"), en("Building"), en("Reviewing"), en("Checks"), en("Waiting"), en("Reviewed"), en("Finished")] as Doing[]

const ICONS: Record<Doing, LucideIcon> = { Planning: Pencil, Building: Hammer, Reviewing: ScanEye, Checks: ListChecks, Waiting: Clock, Reviewed: ScanEye, Finished: Hammer }
const RESTS: Doing[] = ["Waiting", "Reviewed", "Finished"] // lang:ok

/** The two repos of the super project, each with its colour. The story's one project takes the first. */
export type Repo = "courtside-web" | "courtside-app"
const REPO_TEXT: Record<Repo, string> = { "courtside-web": "text-app-tone", "courtside-app": "text-app-web" }
const REPO_DISC: Record<Repo, string> = { "courtside-web": "bg-app-tone", "courtside-app": "bg-app-web" }

/** The round picture of an agent: filled in its repo's colour while it works, an outline while it rests. */
function Disc({ size, icon: Icon, fill, text, rests, done }: { size: number; icon: LucideIcon; fill: string; text: string; rests?: boolean; done?: boolean }) {
  return (
    <span aria-hidden className={cn("relative grid shrink-0 place-items-center rounded-full", rests ? cn("border-[1.5px] border-current/55", text) : cn("text-app-ink", fill))} style={{ width: size, height: size }}>
      <Icon size={Math.round(size * 0.5)} />
      {done && (
        <span className="absolute -right-1 -bottom-1 grid size-4 place-items-center rounded-full bg-app-done text-app-ondone">
          <Check size={11} strokeWidth={3} />
        </span>
      )}
    </span>
  )
}

/** The lead's picture: a crown, in the project's colour, or in both repos' colours when it leads across two. */
export function LeadDisc({ size, duo }: { size: number; duo?: boolean }) {
  const crown = Math.max(14, Math.round(size * 0.44))
  return (
    <span
      aria-hidden
      className={cn("relative grid shrink-0 place-items-center rounded-full text-app-ink", duo ? "bg-[linear-gradient(90deg,var(--color-app-tone)_50%,var(--color-app-web)_50%)]" : "bg-app-tone")}
      style={{ width: size, height: size }}
    >
      <Volleyball size={Math.round(size * 0.46)} />
      <Crown size={crown} className="absolute -rotate-20 fill-app-fg text-app-fg" style={{ left: -Math.round(crown * 0.35), top: -Math.round(crown * 0.5) }} />
    </span>
  )
}

function RunsOn({ model, className }: { model: Model; className?: string }) {
  return (
    <span className={cn("flex min-w-0 items-center gap-[5px] text-[12px] text-app-muted", className)}>
      <Mark cli={model.vendor} colored className="size-[11px] shrink-0" />
      <span className="truncate">{model.name}</span>
    </span>
  )
}

/** sidebar.rs, `render_lead`. */
export function LeadRow({ name, now, duo }: { name: string; now: string; duo?: boolean }) {
  return (
    <div className="flex items-start gap-3 rounded-xl bg-black/28 px-2.5 py-[11px]">
      <LeadDisc size={42} duo={duo} />
      <div className="grid min-w-0 gap-0.5 leading-tight">
        <span className="text-[15px] font-[650]">{name}</span>
        <span className="text-[13.5px] text-app-muted">{now}</span>
        <RunsOn model={LEAD_MODEL} />
      </div>
    </div>
  )
}

/** sidebar.rs, `agent_node`: a worker, or a reviewer under it (`small`). The second line has its repo or its model. */
export function AgentRow({ name, doing, repo = "courtside-web", model, small, children }: { name: string; doing: Doing; repo?: Repo; model?: Model; small?: boolean; children?: ReactNode }) {
  const rests = RESTS.includes(doing)
  return (
    <li className="relative pl-9">
      {/* The tree's line: down from the row above, and round to this one. */}
      <span aria-hidden className={cn("absolute top-0 w-3 rounded-bl-lg border-b border-l border-app-fg/25", small ? "left-[23px] h-[21px]" : "left-[29px] h-[23px]")} />
      <span aria-hidden className={cn("tree-stem absolute top-0 bottom-0 w-px bg-app-fg/25", small ? "left-[23px]" : "left-[29px]")} />
      <div className="flex items-start gap-[11px] px-2 py-1.5">
        <Disc size={small ? 30 : 34} icon={ICONS[doing]} fill={REPO_DISC[repo]} text={REPO_TEXT[repo]} rests={rests} done={doing === "Reviewed" || doing === "Finished"} />
        <div className="min-w-0 flex-1 leading-tight">
          <div className={cn("truncate font-[650]", small ? "text-[13.5px]" : "text-[14.5px]")}>{name}</div>
          <div className="mt-0.5 flex min-w-0 flex-wrap items-center gap-x-2 text-[13px]">
            {model ? (
              <>
                <span className={cn("shrink-0", rests ? "text-app-muted" : "font-semibold")}>{tr(doing)}</span>
                <RunsOn model={model} />
              </>
            ) : (
              <>
                <span className={cn("font-semibold", REPO_TEXT[repo])}>{repo}</span>
                <span className="text-app-muted">{tr(doing).toLocaleLowerCase(currentLanguage())}</span>
              </>
            )}
          </div>
        </div>
      </div>
      {children && <ul>{children}</ul>}
    </li>
  )
}

/** sidebar.rs, the open project's leads with their agents. */
export function Tree({ children }: { children: ReactNode }) {
  return <ul className="[&_li:last-child>.tree-stem]:hidden">{children}</ul>
}

/** chat_view.rs, what the user wrote. */
export function Mine({ at, children }: { at: string; children: ReactNode }) {
  return (
    <div className="flex items-end justify-end gap-2 py-[5px]">
      <span className="shrink-0 text-[11.5px] text-app-muted">{at}</span>
      <p className="rounded-2xl rounded-br-[5px] bg-app-mine px-[15px] py-2 text-[15px] leading-[23px]">{children}</p>
    </div>
  )
}

/** chat_view.rs, what an agent said. */
export function Said({ at, duo, children }: { at: string; duo?: boolean; children: ReactNode }) {
  return (
    <div className="flex gap-[13px] py-1">
      <LeadDisc size={32} duo={duo} />
      <div className="min-w-0 flex-1">
        <p className="flex items-baseline gap-2">
          <span className="text-[13px] font-bold text-app-muted">{t("Lead")}</span>
          <span className="text-[11.5px] text-app-muted">{at}</span>
        </p>
        <div className="mt-px grid gap-2 text-[15px] leading-[23px]">{children}</div>
      </div>
    </div>
  )
}

/** chat_view.rs, `tools_chip` and under it `tool_calls`, opened: what the agent ran. */
export function Ran({ summary, commands }: { summary: string; commands: string[] }) {
  return (
    <div className="pl-[45px] text-app-muted">
      <p className="flex items-center gap-[7px] py-[3px] text-[13px]">
        <Wrench aria-hidden size={14} />
        {summary}
        <ChevronDown aria-hidden size={14} />
      </p>
      {commands.map((c) => (
        <p key={c} className="flex gap-[9px] py-[3px] font-mono text-[12.5px] leading-[19px]">
          <span className="font-bold text-app-fg">Bash</span> {/* lang:ok */}
          <span className="min-w-0 [overflow-wrap:anywhere]">{c}</span>
        </p>
      ))}
    </div>
  )
}

/** chat_view.rs, `message_chip`: a message between agents, named and not spelled out. */
export function Note({ icon: Icon, name, verb }: { icon: LucideIcon; name: string; verb: string }) {
  return (
    <p className="ml-[45px] flex w-fit items-center gap-[7px] rounded-lg border border-app-line px-2.5 py-0.5 text-[13px]">
      <Icon aria-hidden size={14} className="text-app-muted" />
      <span className="font-bold">{name}</span>
      <span className="text-app-muted">{verb}</span>
    </p>
  )
}

function Section({ title, note, children }: { title: string; note?: string; children: ReactNode }) {
  return (
    <section>
      <p className="flex justify-between">
        <span className="text-[14px] font-bold">{title}</span>
        <span className="text-[13px] text-app-muted">{note}</span>
      </p>
      <div className="mt-3.5 grid gap-4">{children}</div>
    </section>
  )
}

export interface Job {
  title: string
  word: string
  doing: string
  /** The step it is at, of Plan, Build, Review, Checks, Merged; 5 when merged. */
  at: number
}

/** right/overview.rs, `render_tasks`. */
export function Tasks({ jobs }: { jobs: Job[] }) {
  return (
    <Section title={t("Tasks")} note={t("{open} of {total} open", { open: jobs.filter((j) => j.at < 5).length, total: jobs.length })}>
      {jobs.map((j) => (
        <div key={j.title} className="grid gap-[7px]">
          <p className="flex gap-2">
            <span className="min-w-0 flex-1 truncate text-[14.5px] font-[650]">{tr(j.title)}</span>
            <span className="text-[13px] font-[650]">{tr(j.word)}</span>
          </p>
          <span aria-hidden className="grid grid-cols-5 gap-1">
            {[0, 1, 2, 3, 4].map((i) => (
              <span key={i} className={cn("h-[5px] rounded-full", i < j.at ? "bg-app-done" : i > j.at ? "bg-app-track" : "bg-app-fg")} />
            ))}
          </span>
          <span className="truncate text-[12.5px] text-app-muted">{tr(j.doing)}</span>
        </div>
      ))}
    </Section>
  )
}

const VENDOR_COLOR: Partial<Record<Vendor, string>> = { claude: "#d97757", antigravity: "#a58be0" }

export interface Plan {
  cli: Vendor
  name: string
  /** Percent used and when it starts again, for five hours, the week and the month. */
  windows: ([number, string] | null)[]
}

/** The colour of a figure: the warning from 90 %, else the vendor's own (limits.rs, `color`). */
const usedColor = (cli: Vendor, used: number) => (used >= 90 ? "#ffc93d" : (VENDOR_COLOR[cli] ?? "#fbf9ff"))

function Ring({ size, used, color }: { size: number; used: number; color: string }) {
  const r = 8
  const around = 2 * Math.PI * r
  return (
    <svg aria-hidden viewBox="0 0 20 20" width={size} height={size} className="shrink-0 -rotate-90" fill="none" strokeWidth="2.4">
      <circle cx="10" cy="10" r={r} className="stroke-app-track" />
      <circle cx="10" cy="10" r={r} stroke={color} strokeDasharray={`${(used / 100) * around} ${around}`} />
    </svg>
  )
}

/** limits.rs, `limits_table`: the table behind the rings of the title bar. */
export function Limits({ plans, held }: { plans: Plan[]; held: { model: Model; until: string } }) {
  return (
    <div className="grid gap-3">
      <table className="w-full text-left">
        <thead className="text-[12px] text-app-muted">
          <tr>
            <td />
            {[t("5 hours"), t("Week"), t("Month")].map((h) => (
              <th key={h} className="pb-2 font-normal">
                {h}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {plans.map((p) => (
            <tr key={p.name} className="align-top">
              <th className="py-1.5 text-[13.5px] font-bold">
                <span className="flex items-center gap-2 whitespace-nowrap">
                  <Mark cli={p.cli} colored className="size-3.5 shrink-0" />
                  {p.name}
                </span>
              </th>
              {p.windows.map((w, i) => (
                <td key={i} className="py-1.5">
                  {w && (
                    <span className="flex items-center gap-1.5">
                      <span className="max-[380px]:hidden">
                        <Ring size={20} used={w[0]} color={usedColor(p.cli, w[0])} />
                      </span>
                      <span className="grid text-[13px] leading-tight">
                        <span className={cn(w[0] >= 90 && "text-app-need")}>{w[0]}%</span>
                        <span className="text-[11px] whitespace-nowrap text-app-muted">{w[1]}</span>
                      </span>
                    </span>
                  )}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
      <div className="grid gap-2 border-t border-app-line pt-3">
        <p className="text-[12.5px] font-bold">{t("Held at a limit")}</p>
        <p className="flex items-center gap-2 text-[13px]">
          <Mark cli={held.model.vendor} colored className="size-[13px] shrink-0" />
          <span className="flex-1">
            {t("{model}, until {time}", { model: held.model.name.replace(/ \w+$/, ""), time: held.until })}
          </span>
          <span className="rounded-lg bg-app-soft px-3 py-[5px]">{t("Lift")}</span>
        </p>
      </div>
    </div>
  )
}
