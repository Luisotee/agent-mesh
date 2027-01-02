// The page's links and its honest notes. Every fact here stands in README.md or docs/.
import { en } from "@/lang"

export const REPO = "https://github.com/Luisotee/agent-mesh"
/** The browser client, at the same address as this page. */
export const WEB_APP = "/app/"
export const RELEASES = `${REPO}/releases/latest`
/** The newest release's files under names that never change (scripts/release.sh copies them), so these links hold. */
const download = (file: string) => `${RELEASES}/download/${file}`
export const WINDOWS_SETUP = download("agent-mesh-windows-setup.exe") // lang:ok
export const LINUX_DEB = download("agent-mesh-linux-amd64.deb") // lang:ok
export const LINUX_APPIMAGE = download("agent-mesh-linux-amd64.AppImage") // lang:ok
export const ANDROID_APK = download("agent-mesh-android.apk") // lang:ok
export const MACOS_ARM64 = download("agent-mesh-macos-arm64.dmg") // lang:ok
export const MACOS_X64 = download("agent-mesh-macos-x64.dmg") // lang:ok
/** Who made agent-mesh, for the foot of the page. */
export const AUTHOR = {
  email: "mailto:luisotaviomgrcont@gmail.com",
  portfolio: "https://www.luisotee.com",
  linkedin: "https://www.linkedin.com/in/luisotee",
}
export const doc = (path: string) => `${REPO}/blob/main/docs/${path}`

/** The prompt for a coding agent, from the one block in docs/install.md, read at build time (vite.config.ts). */
export const PROMPT: string = __INSTALL_PROMPT__
export const INSTALL = `git clone ${REPO} && agent-mesh/install.sh` // lang:ok

export const NEEDS = en("You need git, Go, gh logged in for pull requests, and at least one agent CLI signed in.")
export const SYSTEMS = en("The daemon runs on Linux, macOS and Windows, WSL included. The desktop app is for Linux, Windows and macOS; there is an Android app, and the web app in your browser connects to a computer that has agent-mesh. Mac support was tested on GitHub's hosted Macs, not on a personal one: please report problems.")
export const PERMISSIONS = en("Workers run with --dangerously-skip-permissions: they can run any command on your machine without asking. They are held by their own worktree and branch, and by a rule never to merge or deploy. You can turn this off.")
export const COST = en("It spends your subscription: every worker and reviewer is a full agent session.")
export const RELAY = en("Remote access is on by default, through a hosted relay. It is encrypted and nothing is kept; the relay sees IP addresses, timing and volume. You can turn it off.")
