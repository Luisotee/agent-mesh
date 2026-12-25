import { useEffect, useState } from "react"
import { buttonVariants } from "@/components/ui/button"
import { t } from "@/lang"
import { cn } from "@/lib/utils"

/** Past the first screen, scrolling back up brings the way to Install with it: one button, no bar over the colours. */
export function BackToInstall() {
  const [shown, setShown] = useState(false)
  useEffect(() => {
    let last = scrollY
    const read = () => {
      // Small movements neither show nor hide it.
      if (Math.abs(scrollY - last) < 8) return
      // Not on the first screen, which has the button, nor where the install command is already in sight.
      setShown(scrollY < last && scrollY > innerHeight && document.getElementById("install")!.getBoundingClientRect().top > innerHeight)
      last = scrollY
    }
    addEventListener("scroll", read, { passive: true })
    return () => removeEventListener("scroll", read)
  }, [])
  return (
    <a
      href="#install"
      data-count="install"
      className={cn(
        buttonVariants({ size: "lg" }),
        "fixed top-3 right-3 z-20 h-11 rounded-full px-5 text-base shadow-lg ring-1 ring-white/25 transition-[opacity,translate,visibility] duration-200 ease-out sm:top-4 sm:right-4",
        !shown && "invisible opacity-0 motion-safe:-translate-y-2",
      )}
    >
      {t("Install")}
    </a>
  )
}
