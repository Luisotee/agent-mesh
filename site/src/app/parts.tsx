// Parts of the real app, one at a time. Sizes, weights, colours and words are those of app/crates/app/src
// (the file is named at each part); the page scales a part as a whole with `zoom`.
import { ArrowUp, Brain, Check, ChevronDown, Crown, Gauge, Hammer, type LucideIcon, Mic, Paperclip, Scale, ScanEye, Volleyball } from "lucide-react"
import type { ReactNode } from "react"
import { Mark, type Vendor } from "@/components/marks"
import { cn } from "@/lib/utils"
import { LEAD, LEAD_MODEL, type Model } from "@/story"

/** parts.rs, `Avatar`. */
export function Avatar({ size, icon: Icon, lead, done, working }: { size: number; icon: LucideIcon; lead?: boolean; done?: boolean; working?: boolean }) {
  const dot = Math.max(16, Math.round(size * 0.36))
  const crown = Math.max(14, Math.round(size * 0.44))
  return (
    <span aria-hidden className="relative block shrink-0" style={{ width: size, height: size }}>
      <span className={cn("absolute inset-1 grid place-items-center rounded-full", lead ? "bg-app-tone text-app-ink" : "bg-white/15 text-app-tone")}>
        <Icon size={Math.round(size * 0.4)} />
      </span>
      {working && <span className="absolute inset-0 rounded-full border-2 border-transparent border-t-app-fg motion-safe:animate-[spin_1.6s_linear_infinite]" />}
      {done && (
        <span className="absolute -right-0.5 -bottom-0.5 grid place-items-center rounded-full bg-app-done text-app-ondone" style={{ width: dot, height: dot }}>
          <Check size={Math.round(dot * 0.68)} strokeWidth={3} />
        </span>
      )}
      {lead && <Crown size={crown} className="absolute -rotate-20 fill-app-fg text-app-fg" style={{ left: -Math.round(crown * 0.3), top: -Math.round(crown * 0.42) }} />}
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
export function LeadRow({ now }: { now: string }) {
  return (
    <div className="flex items-start gap-2.5 rounded-xl bg-black/28 px-1.5 py-[9px]">
      <Avatar size={46} icon={Volleyball} lead working />
      <div className="grid min-w-0 gap-0.5 leading-tight">
        <span className="text-[15px] font-[650]">{LEAD}</span>
        <span className="text-[13.5px] text-app-muted">{now}</span>
        <RunsOn model={LEAD_MODEL} />
      </div>
    </div>
  )
}

/** sidebar.rs, `agent_node`: a worker, or a reviewer under it (`small`). */
export function AgentRow({ name, word, model, small, done, working, children }: { name: string; word: string; model: Model; small?: boolean; done?: boolean; working?: boolean; children?: ReactNode }) {
  return (
    <li className="relative pl-9">
      {/* The tree's line: down from the row above, and round to this one. */}
      <span aria-hidden className={cn("absolute top-0 w-3 rounded-bl-lg border-b border-l border-app-tone/32", small ? "left-[23px] h-[19px]" : "left-[29px] h-[22px]")} />
      <span aria-hidden className={cn("tree-stem absolute top-0 bottom-0 w-px bg-app-tone/32", small ? "left-[23px]" : "left-[29px]")} />
      <div className="flex items-start gap-[9px] px-1.5 py-[5px]">
        <Avatar size={small ? 28 : 34} icon={small ? ScanEye : Hammer} done={done} working={working} />
        <div className="min-w-0 flex-1 leading-tight">
          <div className={cn("truncate font-[650]", small ? "text-[13.5px]" : "text-[14.5px]")}>{name}</div>
          <div className="mt-0.5 flex min-w-0 flex-wrap items-center gap-x-2">
            <span className={cn("shrink-0 text-app-muted", small ? "text-[12.5px]" : "text-[13px]")}>{word}</span>
            <RunsOn model={model} />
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
export function Said({ at, children }: { at: string; children: ReactNode }) {
  return (
    <div className="flex gap-[13px] py-1">
      <Avatar size={32} icon={Volleyball} lead />
      <div className="min-w-0 flex-1">
        <p className="flex items-baseline gap-2">
          <span className="text-[13px] font-bold text-app-muted">Lead</span>
          <span className="text-[11.5px] text-app-muted">{at}</span>
        </p>
        <div className="mt-px grid gap-2 text-[15px] leading-[23px]">{children}</div>
      </div>
    </div>
  )
}

function Chip({ icon, children }: { icon: ReactNode; children: ReactNode }) {
  return (
    <span className="flex h-8 items-center gap-[7px] px-[9px] text-[13.5px] font-medium">
      {icon}
      {children}
      <ChevronDown size={13} className="text-app-muted" />
    </span>
  )
}

/** composer.rs. A picture of the box: nothing in it can be used. */
export function Composer({ children }: { children: ReactNode }) {
  return (
    <div className="grid gap-1.5 rounded-[14px] border-[1.5px] border-app-fieldline bg-app-field p-2">
      <p className="px-2.5 pt-1.5 pb-3 text-[15px] leading-[23px]">{children}</p>
      <div aria-hidden className="flex flex-wrap items-center gap-0.5">
        <Chip icon={<Mark cli="claude" colored className="size-3.5" />}>Opus 5.6</Chip>
        <Chip icon={<Brain size={15} />}>Medium</Chip>
        <span className="flex max-sm:hidden">
          <Chip icon={<Scale size={15} />}>Balanced</Chip>
          <Chip icon={<Gauge size={15} />}>Normal</Chip>
        </span>
        <span className="ml-auto flex items-center gap-0.5 text-app-muted">
          <Mic size={17} className="m-2" />
          <Paperclip size={17} className="m-2 max-sm:hidden" />
          <span className="grid size-[34px] place-items-center rounded-[10px] bg-app-fg text-app-bg">
            <ArrowUp size={18} />
          </span>
        </span>
      </div>
    </div>
  )
}

/** cards.rs, `need_card` with a plan. */
export function PlanCard({ why, steps, onApprove }: { why: string; steps: string[]; onApprove?: () => void }) {
  const button = "h-9 rounded-[10px] px-4 text-sm font-bold"
  return (
    <div className="grid gap-2.5 rounded-2xl border-[1.5px] border-app-need bg-app-needbg p-4">
      <p className="text-[17px] font-bold text-app-needtx">Plan to approve</p>
      <p className="text-[15px] leading-[23px]">{why}</p>
      <ol className="grid list-decimal gap-1.5 pl-5 text-[15px] leading-[23px] marker:text-app-muted">
        {steps.map((s) => (
          <li key={s} className="pl-1">
            {s}
          </li>
        ))}
      </ol>
      <div className="mt-1 flex gap-2">
        {onApprove ? (
          <button type="button" onClick={onApprove} className={cn(button, "cursor-pointer bg-app-need text-app-onneed outline-offset-2 focus-visible:outline-2 focus-visible:outline-app-fg")}>
            Approve
          </button>
        ) : (
          <span className={cn(button, "grid place-items-center bg-app-need text-app-onneed")}>Approve</span>
        )}
        <span className={cn(button, "grid place-items-center bg-app-soft")}>Keep planning</span>
      </div>
    </div>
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
  needs?: boolean
}

/** right/overview.rs, `render_tasks`. */
export function Tasks({ jobs }: { jobs: Job[] }) {
  return (
    <Section title="Tasks" note={`${jobs.filter((j) => j.at < 5).length} of ${jobs.length} open`}>
      {jobs.map((j) => (
        <div key={j.title} className="grid gap-[7px]">
          <p className="flex gap-2">
            <span className="min-w-0 flex-1 truncate text-[14.5px] font-[650]">{j.title}</span>
            <span className={cn("text-[13px] font-[650]", j.needs && "text-app-needtx")}>{j.word}</span>
          </p>
          <span aria-hidden className="grid grid-cols-5 gap-1">
            {[0, 1, 2, 3, 4].map((i) => (
              <span key={i} className={cn("h-[5px] rounded-full transition-colors duration-300", i < j.at ? "bg-app-done" : i > j.at ? "bg-app-track" : j.needs ? "bg-app-needtx" : "bg-app-fg")} />
            ))}
          </span>
          <span className="truncate text-[12.5px] text-app-muted">{j.doing}</span>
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
export function Limits({ plans, held }: { plans: Plan[]; held?: { model: Model; until: string } }) {
  return (
    <div className="grid gap-3">
      <table className="w-full table-fixed text-left">
        <thead className="text-[12px] text-app-muted">
          <tr>
            <td className="w-[34%]" />
            {["5 hours", "Week", "Month"].map((h) => (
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
                <span className="flex items-center gap-2">
                  <Mark cli={p.cli} colored className="size-3.5 shrink-0" />
                  {p.name}
                </span>
              </th>
              {p.windows.map((w, i) => (
                <td key={i} className="py-1.5">
                  {w && (
                    <span className="flex items-center gap-1.5">
                      <Ring size={20} used={w[0]} color={usedColor(p.cli, w[0])} />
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
      {held && (
        <div className="grid gap-2 border-t border-app-line pt-3">
          <p className="text-[12.5px] font-bold">Held at a limit</p>
          <p className="flex items-center gap-2 text-[13px]">
            <Mark cli={held.model.vendor} colored className="size-[13px] shrink-0" />
            <span className="flex-1">
              {held.model.name.replace(/ high$/, "")}, until {held.until}
            </span>
            <span className="rounded-lg bg-app-soft px-3 py-[5px]">Lift</span>
          </p>
        </div>
      )}
    </div>
  )
}
