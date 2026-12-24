import { Ellipsis, FileDiff, Gauge, Monitor, MonitorSmartphone, Moon, Server, Settings, Sun, Terminal } from "lucide-react"
import { useState } from "react"
import { Mark } from "@/components/marks"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { InputOTP, InputOTPGroup, InputOTPSlot } from "@/components/ui/input-otp"
import { Item, ItemContent, ItemDescription, ItemGroup, ItemMedia, ItemTitle } from "@/components/ui/item"
import { Progress } from "@/components/ui/progress"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Switch } from "@/components/ui/switch"
import { COMPUTERS, LIMITS } from "@/data"
import { cn } from "@/lib/utils"
import { type Place, useMesh } from "@/store"

export const PLACES: Record<Place, { title: string; icon: typeof Gauge }> = {
  changes: { title: "Changes", icon: FileDiff },
  terminal: { title: "Terminal", icon: Terminal },
  limits: { title: "Limits", icon: Gauge },
  computers: { title: "Computers", icon: Server },
  "sign-in": { title: "Sign in with a code", icon: MonitorSmartphone },
  settings: { title: "Settings", icon: Settings },
}

// Not indented: it is shown as it is.
const DIFF = `  products.get("/:id", async (c) => {
    const p = await product(c.req.param("id"))
-   return c.json(p)
+   const next = await nextDelivery(p.id)
+   return c.json({ ...p, restockedAt: next })
  })`
const TERMINAL = `$ pnpm check
lint        ok
typecheck   ok
> Reading src/routes/products.ts
> Writing the plan`

/** One still picture per place: these designs only show where each one lives. */
export function PlaceBody({ place }: { place: Place }) {
  if (place === "changes")
    return (
      <div>
        <p className="mb-2 font-mono text-sm">src/routes/products.ts</p>
        <pre className="overflow-x-auto rounded-lg bg-field py-3 font-mono text-sm leading-relaxed">
          {DIFF.split("\n").map((l) => (
            <span key={l} className={cn("block w-max min-w-full px-3", l[0] === "+" && "bg-done/15", l[0] === "-" && "bg-destructive/20")}>
              {l}
            </span>
          ))}
        </pre>
      </div>
    )
  if (place === "terminal") return <pre className="min-h-64 overflow-x-auto rounded-lg bg-[#101014] p-4 font-mono text-sm leading-relaxed text-[#e9e6f2]">{TERMINAL}</pre>
  if (place === "limits")
    return (
      <ul className="grid gap-5">
        {LIMITS.map((l) => (
          <li key={l.name}>
            <p className="mb-2 flex items-center gap-2">
              <Mark cli={l.cli} className="size-4" />
              <span className="font-semibold">{l.name}</span>
              <span className={cn("ml-auto tabular-nums", l.used > 90 && "font-semibold text-need-text")}>
                {l.window} {l.used}%
              </span>
            </p>
            <Progress value={l.used} aria-label={`${l.name}, ${l.used}% used`} />
            <p className="mt-1.5 text-sm text-muted-foreground">Resets {l.resets}</p>
          </li>
        ))}
      </ul>
    )
  if (place === "computers")
    return (
      <ItemGroup>
        {COMPUTERS.map((c) => (
          <Item key={c.name} variant="outline">
            <ItemMedia variant="icon">
              <Monitor />
            </ItemMedia>
            <ItemContent>
              <ItemTitle>{c.name}</ItemTitle>
              <ItemDescription>{c.detail}</ItemDescription>
            </ItemContent>
          </Item>
        ))}
      </ItemGroup>
    )
  if (place === "sign-in")
    return (
      <div className="grid gap-4">
        <p>
          Type the code from the app, or from <code className="font-mono text-sm">mesh pair-browser</code>.
        </p>
        <InputOTP maxLength={6} aria-label="Code">
          <InputOTPGroup>
            {[0, 1, 2, 3, 4, 5].map((i) => (
              <InputOTPSlot key={i} index={i} className="size-11 text-lg" />
            ))}
          </InputOTPGroup>
        </InputOTP>
      </div>
    )
  return (
    <label className="flex items-center justify-between gap-4">
      Notify this browser <Switch />
    </label>
  )
}

export function PlaceSheet() {
  const { place, setPlace } = useMesh()
  // Kept while the sheet closes, so that it does not empty on its way out.
  const [last, setLast] = useState<Place>("limits")
  if (place && place !== last) setLast(place)
  return (
    <Sheet open={!!place} onOpenChange={(open) => !open && setPlace(undefined)}>
      <SheetContent className="w-full pt-[env(safe-area-inset-top)] sm:max-w-md">
        <SheetHeader>
          <SheetTitle className="text-lg font-semibold">{PLACES[last].title}</SheetTitle>
        </SheetHeader>
        <div className="overflow-y-auto px-4 pb-6">
          <PlaceBody place={last} />
        </div>
      </SheetContent>
    </Sheet>
  )
}

export function toggleTheme() {
  const dark = document.documentElement.classList.toggle("dark")
  try {
    localStorage.setItem("design-theme", dark ? "dark" : "light")
  } catch {}
}

/** Everything that is not a chat, in one menu. */
export function MoreMenu({ places = ["limits", "computers", "sign-in", "settings"], label = "More", theme = true, className }: { places?: Place[]; label?: string; theme?: boolean; className?: string }) {
  const { setPlace } = useMesh()
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button variant="ghost" size="icon-lg" aria-label={label} className={cn("touch-square", className)} />}>
        <Ellipsis className="size-5" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-52">
        {places.map((p) => {
          const Icon = PLACES[p].icon
          return (
            <DropdownMenuItem key={p} onClick={() => setPlace(p)} className="touch">
              <Icon /> {PLACES[p].title}
            </DropdownMenuItem>
          )
        })}
        {theme && (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuItem onClick={toggleTheme} className="touch">
              <Sun className="dark:hidden" />
              <Moon className="hidden dark:block" /> Light or dark
            </DropdownMenuItem>
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
