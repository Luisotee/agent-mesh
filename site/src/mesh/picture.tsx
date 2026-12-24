import { FolderGit2, KeyRound, Laptop, Server, Smartphone } from "lucide-react"
import { type ReactNode, type Ref, useEffect, useRef, useState } from "react"
import { type Cli, Mark } from "@/components/marks"
import { AnimatedBeam } from "@/components/ui/animated-beam"
import { cn } from "@/lib/utils"

// The board is drawn once at this size; the camera moves over it.
const WIDTH = 1400
const HEIGHT = 860

export interface Shot {
  /** The part of the board to show: x, y, width, height. */
  wide: [number, number, number, number]
  narrow: [number, number, number, number]
}

function Machine({ name, icon, className, children }: { name: string; icon: ReactNode; className: string; children?: ReactNode }) {
  return (
    <div className={cn("absolute rounded-[3rem] bg-deep", className)}>
      <p className="flex items-center gap-3 px-9 pt-7 text-2xl font-bold">
        {icon}
        {name}
      </p>
      {children}
    </div>
  )
}

function Agent({ ref, cli, name, doing, needs, className }: { ref: Ref<HTMLSpanElement>; cli: Cli; name: string; doing: string; needs?: boolean; className: string }) {
  return (
    <div className={cn("absolute z-10 grid w-56 justify-items-center gap-2 text-center leading-tight", className)}>
      <span ref={ref} className={cn("grid size-[4.5rem] place-items-center rounded-full", needs ? "bg-signal text-ink" : "bg-white text-cobalt")}>
        <Mark cli={cli} className="size-9" />
      </span>
      <span className="bg-deep px-2">
        <span className="block text-xl font-bold">{name}</span>
        <span className={cn("block text-lg", needs ? "font-bold text-signal" : "text-muted-foreground")}>{doing}</span>
      </span>
    </div>
  )
}

export function Picture({ shot }: { shot: Shot }) {
  const view = useRef<HTMLDivElement>(null)
  const board = useRef<HTMLDivElement>(null)
  const lead = useRef<HTMLSpanElement>(null)
  const api = useRef<HTMLSpanElement>(null)
  const web = useRef<HTMLSpanElement>(null)
  const reviewer = useRef<HTMLSpanElement>(null)
  const app = useRef<HTMLSpanElement>(null)
  const secrets = useRef<HTMLSpanElement>(null)
  const phone = useRef<HTMLSpanElement>(null)
  const [size, setSize] = useState<{ w: number; h: number }>()

  useEffect(() => {
    const watch = new ResizeObserver(([e]) => setSize({ w: e.contentRect.width, h: e.contentRect.height }))
    watch.observe(view.current!)
    return () => watch.disconnect()
  }, [])

  let transform: string | undefined
  if (size) {
    const [x, y, w, h] = size.w < 768 ? shot.narrow : shot.wide
    const scale = Math.min(size.w / w, size.h / h)
    transform = `translate(${size.w / 2 - (x + w / 2) * scale}px, ${size.h / 2 - (y + h / 2) * scale}px) scale(${scale})`
  }

  const beam = { containerRef: board, pathColor: "#ffffff", pathOpacity: 0.45, pathWidth: 4, gradientStartColor: "#ffe14a", gradientStopColor: "#ffe14a", duration: 3, repeatDelay: 7 }
  return (
    <div ref={view} aria-hidden className="absolute inset-0 overflow-hidden">
      <div
        ref={board}
        style={{ width: WIDTH, height: HEIGHT, transform }}
        className={cn("absolute top-0 left-0 origin-top-left motion-safe:transition-transform motion-safe:duration-1000 motion-safe:ease-in-out", !size && "invisible")}
      >
        <Machine name="Your laptop" icon={<Laptop className="size-7" />} className="top-[60px] left-[20px] h-[740px] w-[800px]" />
        <Machine name="A server of yours" icon={<Server className="size-7" />} className="top-[60px] left-[900px] h-[470px] w-[480px]" />

        <Repo name="shop-web" className="top-[160px] left-[70px] h-[230px] w-[330px]" />
        <Repo name="shop-api" className="top-[430px] left-[70px] h-[320px] w-[700px]" />
        <Repo name="shop-jobs" className="top-[160px] left-[945px] h-[200px] w-[390px]" />

        <AnimatedBeam {...beam} fromRef={lead} toRef={api} />
        <AnimatedBeam {...beam} fromRef={api} toRef={reviewer} delay={2.5} />
        <AnimatedBeam {...beam} fromRef={lead} toRef={web} delay={5} />
        <AnimatedBeam {...beam} fromRef={lead} toRef={app} delay={5} curvature={40} />
        <AnimatedBeam {...beam} fromRef={app} toRef={secrets} delay={7.5} />
        <AnimatedBeam {...beam} fromRef={lead} toRef={phone} delay={7.5} curvature={-130} />

        <Agent ref={web} cli="opencode" name="Worker" doing="Building the badge" className="top-[215px] left-[125px]" />
        <Agent ref={lead} cli="claude" name="Your session" doing="Leads the work" className="top-[200px] left-[500px]" />
        <Agent ref={api} cli="claude" name="Worker" doing="Plan needs a yes" needs className="top-[545px] left-[125px]" />
        <Agent ref={reviewer} cli="antigravity" name="Reviewer" doing="Reviews the change" className="top-[545px] left-[500px]" />
        <Agent ref={app} cli="opencode" name="Worker" doing="Running the checks" className="top-[212px] left-[1028px]" />

        <Thing ref={secrets} icon={<KeyRound className="size-8" />} name="Notes and secrets" className="top-[380px] left-[1028px]" />
        <Thing ref={phone} icon={<Smartphone className="size-8" />} name="Your phone" className="top-[610px] left-[1028px]" />
      </div>
    </div>
  )
}

function Repo({ name, className }: { name: string; className: string }) {
  return (
    <div className={cn("absolute rounded-3xl border-[3px] border-white/40 px-7 pt-5", className)}>
      <p className="flex items-center gap-2.5 text-xl font-bold">
        <FolderGit2 className="size-6" />
        {name}
      </p>
    </div>
  )
}

function Thing({ ref, icon, name, className }: { ref: Ref<HTMLSpanElement>; icon: ReactNode; name: string; className: string }) {
  return (
    <div className={cn("absolute z-10 grid w-56 justify-items-center gap-2 text-xl font-bold", className)}>
      <span ref={ref} className="grid size-[4.5rem] place-items-center rounded-3xl bg-white text-cobalt">
        {icon}
      </span>
      {name}
    </div>
  )
}
