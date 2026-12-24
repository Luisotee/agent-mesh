import { useInView } from "motion/react"
import { useEffect, useRef, useState } from "react"
import { CopyCommand } from "@/components/copy-command"
import { Logo } from "@/components/logo"
import { Button } from "@/components/ui/button"
import { INSTALL, NEEDS, PERMISSIONS, RELEASES, REPO, WEB_APP } from "@/content"
import { cn } from "@/lib/utils"
import { Picture, type Shot } from "./picture"

interface Scene {
  title: string
  text: string
  shot: Shot
  /** The text stands at the right: the camera is at the board's end. */
  right?: boolean
}

const SCENES: Scene[] = [
  {
    title: "Your coding agents, working together",
    text: "agent-mesh puts Claude Code, Antigravity and OpenCode inside your repos, on all your machines, and lets them hand work to each other. You watch and steer from anywhere.",
    shot: { wide: [-880, 70, 2320, 720], narrow: [0, -80, 840, 1500] },
  },
  {
    title: "Each repo has its own agent. Another vendor checks its work.",
    text: "Ask from the session you have open. A worker inside shop-api plans, waits for a yes, builds and opens a pull request. Then an agent of another vendor reviews it.",
    shot: { wide: [-660, 130, 1500, 740], narrow: [50, 150, 740, 1600] },
  },
  {
    title: "A second machine is just more room",
    text: "Pair a server and a worker starts there, with that machine's repos and tools. Agents use your secrets by name and never read them. What needs you reaches your phone.",
    shot: { wide: [850, 20, 1150, 740], narrow: [880, -80, 540, 1168] },
    right: true,
  },
]

function Part({ scene, first, onEnter }: { scene: Scene; first: boolean; onEnter: () => void }) {
  const ref = useRef<HTMLElement>(null)
  const here = useInView(ref, { margin: "-50% 0px -50% 0px" })
  useEffect(() => {
    if (here) onEnter()
  }, [here])
  const Title = first ? "h1" : "h2"
  return (
    <section ref={ref} className="relative flex min-h-svh flex-col justify-end md:justify-center">
      <div className={cn("bg-cobalt px-5 pt-6 pb-8 md:mx-10 md:max-w-[29rem] md:rounded-3xl md:p-0 xl:mx-16", scene.right && "md:self-end")}>
        <Title className={first ? "text-[2.35rem] leading-[0.98] font-extrabold tracking-tight [font-stretch:115%] md:text-[4rem]" : "text-[1.7rem] leading-[1.05] font-extrabold tracking-tight [font-stretch:115%] md:text-5xl"}>
          {scene.title}
        </Title>
        <p className="mt-4 text-[1.0625rem] leading-relaxed md:mt-6 md:text-xl">{scene.text}</p>
        {first && (
          <div className="mt-6 flex flex-wrap gap-2.5 md:mt-8">
            <Button asChild size="lg" className="h-12 px-6 text-base font-bold md:text-lg">
              <a href="#install">Install</a>
            </Button>
            <Button asChild size="lg" variant="secondary" className="h-12 px-6 text-base font-bold md:text-lg">
              <a href={WEB_APP}>Open in the browser</a>
            </Button>
          </div>
        )}
      </div>
    </section>
  )
}

export function MeshPage() {
  const [at, setAt] = useState(0)
  return (
    <>
      <main className="relative">
        <div className="sticky top-0 h-svh">
          <Picture shot={SCENES[at].shot} />
          <header className="absolute inset-x-0 top-0 z-20 flex items-center justify-between bg-cobalt px-5 py-5 md:bg-transparent md:px-10 xl:px-16">
            <Logo className="text-lg" />
            <Button asChild variant="ghost" className="text-base hover:bg-white/15 hover:text-white">
              <a href={REPO}>GitHub</a>
            </Button>
          </header>
        </div>
        <div className="-mt-[100svh]">
          {SCENES.map((s, i) => (
            <Part key={s.title} scene={s} first={i === 0} onEnter={() => setAt(i)} />
          ))}
        </div>
      </main>
      <section id="install" className="relative z-30 bg-signal px-5 py-16 text-ink [--ring:#0b1550] md:px-10 md:py-28 xl:px-16">
        <h2 className="text-4xl leading-none font-extrabold tracking-tight [font-stretch:115%] md:text-7xl">Connect yours</h2>
        <CopyCommand command={INSTALL} className="mt-8 max-w-3xl bg-white md:mt-10" />
        <p className="mt-5 max-w-[62ch] text-lg leading-relaxed">
          {NEEDS} Without Go, take a signed build from the{" "}
          <a href={RELEASES} className="rounded-xs font-bold underline underline-offset-4 outline-offset-4 focus-visible:outline-2">
            latest release
          </a>
          .
        </p>
        <p className="mt-5 max-w-[62ch] text-lg leading-relaxed">{PERMISSIONS}</p>
      </section>
    </>
  )
}
