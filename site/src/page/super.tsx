// The super project as the app shows it: a frame round both repos' tiles in the rail, and one lead in both their
// colours with a worker in each. Sizes and colours follow app/crates/app/src/sidebar.rs and the coming rail design.
import { ArrowUp, CalendarDays, ChevronUp, Newspaper, Plus, Smartphone, type LucideIcon } from "lucide-react"
import { AgentRow, LeadDisc, LeadRow, Mine, Said, Tree } from "@/app/parts"
import { Mark } from "@/components/marks"
import { LEAD_MODEL } from "@/facts"
import { t, tn } from "@/lang"
import { cn } from "@/lib/utils"

function Tile({ icon: Icon, name, className }: { icon: LucideIcon; name: string; className: string }) {
  return (
    <div className="grid justify-items-center gap-1">
      <span className={cn("grid size-[46px] place-items-center rounded-[13px] text-app-ink", className)}>
        <Icon size={22} />
      </span>
      <span className="max-w-full truncate text-[11px] text-app-muted">{name.replace("courtside-", "")}</span>
    </div>
  )
}

export function SuperProject() {
  return (
    <div aria-label={t("The app with a super project of two repos open")} role="img" className="overflow-hidden rounded-[1.75rem] bg-app-bg font-app text-app-fg max-[360px]:[zoom:0.82] lg:[zoom:1.05] xl:[zoom:1.2] big:[zoom:1.3]">
      <div aria-hidden className="grid grid-cols-[88px_minmax(0,1fr)] sm:grid-cols-[92px_280px] md:grid-cols-[92px_270px_minmax(0,1fr)]">
        <div className="grid content-start gap-4 px-1.5 py-4">
          <div className="grid justify-items-center gap-1">
            <span className="grid size-[46px] place-items-center rounded-full bg-app-soft">
              <Plus size={20} />
            </span>
            <span className="text-[11px] font-bold">{t("New lead")}</span>
          </div>
          <div className="grid gap-3 rounded-2xl bg-app-soft pt-2 pb-2.5 outline-[1.5px] outline-app-tone/70">
            <p className="flex items-center justify-center gap-0.5 text-[11px] font-bold text-app-tone">
              {/* lang:ok */}
              courtside
              <ChevronUp size={13} />
            </p>
            <Tile icon={CalendarDays} name="courtside-web" className="bg-app-tone" />
            <Tile icon={Smartphone} name="courtside-app" className="bg-app-web" />
          </div>
          <Tile icon={Newspaper} name="blog" className="bg-[#bd93f9]" />
        </div>

        <div className="min-w-0 bg-app-tint px-3 py-4">
          {/* lang:ok */}
          <p className="px-2 text-[22px] font-bold text-app-tone">courtside</p>
          <p className="px-2 text-[12.5px] text-app-muted">{t("Leads across both repos")}</p>
          <p className="my-3 flex h-10 items-center justify-center gap-2 rounded-xl bg-app-tone text-[14px] font-bold text-app-ink">
            <Plus size={16} />
            {t("New lead")}
          </p>
          <LeadRow duo name={t("Cancel from the app")} now={tn("Waiting on {n} agent", "Waiting on {n} agents", 2)} />
          <Tree>
            {/* lang:ok */}
            <AgentRow name={t("Cancel a booking")} doing="Building" repo="courtside-web" />
            {/* lang:ok */}
            <AgentRow name={t("Cancel button")} doing="Waiting" repo="courtside-app" />
          </Tree>
        </div>

        <div className="flex min-w-0 flex-col max-md:col-span-2 max-md:border-t max-md:border-app-line">
          <div className="flex items-center gap-3 border-b border-app-line px-5 py-3 max-md:hidden">
            <LeadDisc size={38} duo />
            <div className="leading-tight">
              <p className="text-[17px] font-bold">{t("Cancel from the app")}</p>
              <p className="mt-0.5 flex items-center gap-1.5 text-[12px] text-app-muted">
                {t("Lead")}
                <Mark cli={LEAD_MODEL.vendor} colored className="ml-1 size-[11px]" />
                {LEAD_MODEL.name}
              </p>
            </div>
          </div>
          <div className="flex flex-1 flex-col justify-end gap-2 px-4 py-4 md:px-5">
            <Mine at="14:04">{t("Let members cancel a booking from the phone app too.")}</Mine>
            <Said at="14:06" duo>
              <p>{t("courtside-web goes first, because the app needs its new call.")}</p>
              <p>{t("Each repo has its own agent, and they agree the names between them. Both changes merge together.")}</p>
            </Said>
            <div className="mt-2 flex items-center gap-3 rounded-2xl max-md:hidden border border-app-line bg-white/4 py-2 pr-2 pl-4">
              <span className="flex-1 text-[14px] text-app-muted">{t("Message the lead")}</span>
              <span className="grid size-9 place-items-center rounded-[11px] bg-app-soft">
                <ArrowUp size={17} />
              </span>
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}
