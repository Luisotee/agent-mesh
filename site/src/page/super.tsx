// The super project as the app shows it: its shelf in the rail round both repos' tiles, and one lead in both their colours
// with a worker in each. Sizes and colours follow app/crates/app/src (rail.rs, sidebar.rs, card.rs, composer.rs).
import { ArrowUp, Brain, CalendarDays, ChevronDown, ChevronUp, Cog, Crown, Ellipsis, Gauge, LayoutGrid, type LucideIcon, Mic, Newspaper, Paperclip, Plus, Scale, SlidersHorizontal, Smartphone, SquareTerminal, Waypoints } from "lucide-react"
import type { ReactNode } from "react"
import { AgentRow, LeadDisc, LeadRow, Mine, Said, Tree } from "@/app/parts"
import { Mark } from "@/components/marks"
import { LEAD_MODEL } from "@/facts"
import { t, tn } from "@/lang"
import { cn } from "@/lib/utils"

function Tile({ icon: Icon, name, className, size = 46 }: { icon: LucideIcon; name: string; className: string; size?: number }) {
  return (
    <div className="grid justify-items-center gap-[5px] py-1.5">
      <span className={cn("grid place-items-center text-app-ink", className)} style={{ width: size, height: size, borderRadius: Math.round(size * 0.29) }}>
        <Icon size={Math.round(size * 0.54)} />
      </span>
      <span className="w-full break-words text-center text-[12.5px] leading-[1.25] font-semibold text-app-muted">{name}</span>
    </div>
  )
}

/** A button of a header (sidebar.rs, `header_button`; card.rs). */
function Tool({ icon: Icon, className }: { icon: LucideIcon; className: string }) {
  return (
    <span className={cn("grid shrink-0 place-items-center rounded-[10px]", className)}>
      <Icon size={17} />
    </span>
  )
}
/** A choice under the message box (composer.rs). */
function Chip({ icon, children }: { icon: ReactNode; children: ReactNode }) {
  return (
    <span className="flex items-center gap-[7px] px-2">
      {icon}
      {children}
      <ChevronDown size={14} className="text-app-muted" />
    </span>
  )
}

export function SuperProject() {
  return (
    <div aria-label={t("The app with a super project of two repos open")} role="img" className="overflow-hidden rounded-[1.75rem] bg-app-bg font-app text-app-fg max-[360px]:[zoom:0.82] lg:[zoom:1.05] xl:[zoom:1.2] big:[zoom:1.3]">
      <div aria-hidden className="grid grid-cols-[88px_minmax(0,1fr)] sm:grid-cols-[126px_minmax(0,280px)] md:grid-cols-[126px_270px_minmax(0,1fr)]">
        <div className="grid min-w-0 content-start gap-[3px] px-1.5 py-3">
          <div className="grid justify-items-center gap-1 py-2">
            <span className="grid size-12 place-items-center rounded-full bg-app-fg text-app-bg">
              <Waypoints size={24} />
            </span>
            <span className="text-[12.5px] font-[650] text-app-muted">{t("Operator")}</span>
          </div>
          <div className="grid justify-items-center gap-[7px] py-2">
            <span className="grid size-[50px] place-items-center rounded-[14px] bg-app-fg text-app-bg">
              <Plus size={25} />
            </span>
            <span className="text-[12.5px] font-semibold text-app-muted">{t("New lead")}</span>
          </div>
          <span className="mx-4 mt-[5px] mb-1.5 h-px bg-app-line" />
          <div className="rounded-[18px] bg-white/6">
            {/* Open on its own leads: the frame's name is picked, with a badge for the lead at work. */}
            <div className="flex items-center rounded-2xl bg-app-tint">
              <div className="grid min-w-0 flex-1 justify-items-start gap-[5px] py-2 pl-1 sm:pl-[9px]">
                {/* lang:ok */}
                <span className="max-w-full truncate text-[12px] sm:text-[13px] font-[750] text-app-tone">courtside</span>
                <span className="grid size-5 place-items-center rounded-full bg-app-tone text-app-ink">
                  <Cog size={13} />
                </span>
              </div>
              <ChevronUp size={15} className="mr-1.5 shrink-0 text-app-muted max-sm:hidden" />
            </div>
            <div className="px-1">
              <Tile icon={CalendarDays} name="courtside-web" className="bg-app-tone" />
              <Tile icon={Smartphone} name="courtside-app" className="bg-app-web" />
            </div>
          </div>
          <Tile icon={Newspaper} name="blog" className="bg-[#b99bff]" size={52} />
          <div className="grid justify-items-center gap-[7px] py-2">
            <span className="grid size-11 place-items-center rounded-[14px] bg-app-soft text-app-muted">
              <LayoutGrid size={21} />
            </span>
            <span className="text-[12.5px] font-semibold text-app-muted">{t("All")}</span>
          </div>
        </div>

        <div className="min-w-0 bg-app-tint px-3 py-5">
          <div className="flex items-center gap-1 pl-2.5">
            {/* lang:ok */}
            <p className="min-w-0 flex-1 truncate text-[26px] leading-[29px] font-[750] text-app-tone">courtside</p>
            <Tool icon={SquareTerminal} className="size-[30px] text-app-muted" />
            <Tool icon={SlidersHorizontal} className="size-[30px] text-app-muted" />
            <Tool icon={Ellipsis} className="size-[30px] text-app-muted" />
          </div>
          <p className="px-2.5 text-[13px] text-app-muted">{t("Leads across both repos")}</p>
          <p className="my-3.5 mr-1.5 ml-2 flex h-[42px] items-center justify-center gap-[7px] rounded-[13px] bg-app-tone text-[15px] font-bold text-app-ink">
            <Plus size={18} />
            {t("New lead")}
          </p>
          <LeadRow duo name={t("Cancel from the app")} now={tn("Waiting on {n} agent", "Waiting on {n} agents", 2)} />
          <Tree>
            {/* lang:ok */}
            <AgentRow name={t("Cancel a booking")} doing="Building" repo="courtside-web" />
            {/* lang:ok */}
            <AgentRow name={t("Cancel button")} doing="Waiting" repo="courtside-app" step={2} />
          </Tree>
        </div>

        <div className="flex min-w-0 flex-col max-md:col-span-2 max-md:border-t max-md:border-app-line">
          <div className="flex items-center gap-4 pt-5 pr-5 pb-3 pl-7 max-md:hidden">
            <LeadDisc size={60} duo />
            <div className="grid min-w-0 flex-1 gap-[3px]">
              <p className="flex items-center gap-[7px] text-[14px] font-bold text-app-tone">
                <span className="grid size-5 grid-cols-2 content-center justify-center gap-0.5 rounded-md bg-app-track px-0.5">
                  <span className="size-[7px] rounded-[2px] bg-app-tone" />
                  <span className="size-[7px] rounded-[2px] bg-app-web" />
                </span>
                {/* lang:ok */}
                courtside
              </p>
              <p className="truncate text-[23px] leading-7 font-[720]">{t("Cancel from the app")}</p>
              <p className="flex h-5 items-center gap-[13px] text-[13px] text-app-muted">
                <span className="flex items-center gap-1.5 font-bold text-app-fg">
                  <Crown size={15} className="fill-current" />
                  {t("Lead")}
                </span>
                <span className="flex min-w-0 items-center gap-1.5">
                  <Mark cli={LEAD_MODEL.vendor} colored className="size-3.5 shrink-0" />
                  <span className="truncate">{LEAD_MODEL.name}</span>
                </span>
              </p>
            </div>
            <Tool icon={SquareTerminal} className="size-[38px] bg-app-soft" />
            <Tool icon={Ellipsis} className="size-[38px] bg-app-soft" />
          </div>
          <div className="flex flex-1 flex-col justify-end gap-2 px-4 py-4 md:px-5">
            <Mine at="14:04">{t("Let members cancel a booking from the phone app too.")}</Mine>
            <Said at="14:06" duo>
              <p>{t("courtside-web goes first, because the app needs its new call.")}</p>
              <p>{t("Each repo has its own agent, and they agree the names between them. Both changes merge together.")}</p>
            </Said>
            <div className="mt-2 grid gap-1.5 rounded-[14px] border-[1.5px] border-app-fieldline bg-app-field p-2 max-md:hidden">
              <p className="px-2 pt-2 pb-3 text-[15px] text-app-muted">{t("Message the lead")}</p>
              <div className="flex flex-wrap items-center gap-0.5 text-[13.5px] font-semibold">
                <Chip icon={<Mark cli={LEAD_MODEL.vendor} colored className="size-3.5" />}>
                  {/* lang:ok */}
                  Opus
                </Chip>
                <Chip icon={<Brain size={15} />}>{t("Medium")}</Chip>
                <Chip icon={<Scale size={15} />}>{t("Balanced")}</Chip>
                <Chip icon={<Gauge size={15} />}>{t("Normal")}</Chip>
                <span className="ml-auto flex gap-0.5">
                  <Tool icon={Mic} className="size-[34px] text-app-muted" />
                  <Tool icon={Paperclip} className="size-[34px] text-app-muted" />
                  <Tool icon={ArrowUp} className="size-[34px] bg-app-fg text-app-bg" />
                </span>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}
