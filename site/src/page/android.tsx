// /android: the app's download and what Android asks on the way, for someone who has never sideloaded one. No script but
// enter.js, which sends an iPhone to the browser client.
import { Download } from "lucide-react"
import type { ReactNode } from "react"
import { Link } from "@/components/link"
import { Logo } from "@/components/logo"
import { buttonVariants } from "@/components/ui/button"
import { ANDROID_APK, WEB_APP } from "@/content"
import { home, t, tx } from "@/lang"
import { cn } from "@/lib/utils"
import { Header } from "./header"
import { Translated } from "./languages"

function Step({ number, title, children }: { number: number; title: string; children: ReactNode }) {
  return (
    <li className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4">
      <span aria-hidden className="flex size-8 items-center justify-center rounded-full bg-foreground text-base font-bold text-white">
        {number}
      </span>
      <div className="pt-0.5">
        <h2 className="text-2xl font-bold tracking-tight">{title}</h2>
        <div className="mt-2 text-lg leading-relaxed">{children}</div>
      </div>
    </li>
  )
}

export function Android() {
  // Temporary, until the app is public on Google Play (docs/play.md, "Closed testing").
  const group = <Link href="https://groups.google.com/g/agent-mesh-testers">{t("join the testers' group")}</Link>
  const test = <Link href="https://play.google.com/apps/testing/dev.agentmesh.android">{t("become a tester")}</Link>
  const install = <Link href="https://play.google.com/store/apps/details?id=dev.agentmesh.android">{t("install it")}</Link>
  return (
    <main className="mx-auto max-w-[64rem] px-5 pt-6 pb-20 sm:px-10">
      <Header
        logo={
          // "?home": the installed web app would otherwise be sent on to the client.
          <a href={`${home()}?home`} className="inline-block rounded-xs outline-offset-4 focus-visible:outline-2">
            <Logo className="text-lg" />
          </a>
        }
        className="pt-0 pb-0"
        page="android"
      />
      <h1 className="mt-12 max-w-[18ch] text-4xl leading-[1.05] font-bold tracking-tight text-balance sm:mt-20 sm:text-6xl">{t("agent-mesh on your Android phone")}</h1>
      <p className="mt-5 max-w-[46ch] text-lg leading-relaxed sm:text-xl">{t("See what your coding agents are doing and answer what needs you, from wherever you are.")}</p>
      <div className="mt-12 flex flex-col gap-16 lg:flex-row lg:justify-between">
        <ol className="flex max-w-[34rem] flex-col gap-10">
          <Step number={1} title={t("Download the app")}>
            <a href={ANDROID_APK} className={cn(buttonVariants({ size: "lg" }), "mt-2 h-14 w-full gap-2.5 rounded-full px-8 text-lg sm:w-auto")}>
              <Download aria-hidden className="size-5!" />
              {t("Download for Android")}
            </a>
            <p className="mt-3 text-base text-muted-foreground">{t("For Android 8 or newer.")}</p>
          </Step>
          <Step number={2} title={t("Let your phone install it")}>
            <p>{t("Open the downloaded file. The app isn't from Google Play, so Android asks first: tap Settings in that message, turn on “Allow from this source”, go back and tap Install.")}</p>
          </Step>
          <Step number={3} title={t("Connect it to your computer")}>
            <p>{t("On your computer, open agent-mesh and choose Phone. Scan the code it shows with the app.")}</p>
          </Step>
        </ol>
        {/* Read on a computer: the way to have this page on the phone. A phone has no use for its own code. */}
        <aside className="h-fit w-fit rounded-2xl bg-muted p-6 pointer-coarse:hidden">
          <p className="max-w-[13rem] text-lg leading-snug font-bold">{t("Reading this on a computer? Scan this with your phone's camera.")}</p>
          <img src="/site/android-qr.svg" width={208} height={208} alt={t("A QR code that opens this page")} className="mt-4 size-52 rounded-lg" />
        </aside>
      </div>
      <div className="mt-16 flex max-w-[60ch] flex-col gap-4 border-t pt-8 text-lg leading-relaxed">
        <p>{tx("The app shows what runs on your computer. Not set up yet? {link}.", { link: <Link href={`${home()}?home#install`}>{t("Install agent-mesh there first")}</Link> })}</p>
        <p>{tx("Google asks for 12 testers for 14 days in a row before the app can be on Google Play for everyone. To help, {group}, then {test} with the same Google account, {install} and stay in for 14 days.", { group, test, install })}</p>
        <p>{tx("No iPhone app yet: on an iPhone, {link}.", { link: <Link href={WEB_APP}>{t("use agent-mesh in the browser")}</Link> })}</p>
        <p>{t("The app doesn't update itself: to update it, download it here again and install it over the old one.")}</p>
      </div>
      <Translated />
    </main>
  )
}
