// The page's links and its honest notes. Every fact here stands in README.md or docs/.
import install from "../../docs/install.md?raw"
import { extractPrompt } from "../scripts/install-doc.mjs"

export const REPO = "https://github.com/Luisotee/agent-mesh"
/** The browser client, at the same address as this page. */
export const WEB_APP = "/app/"
export const RELEASES = `${REPO}/releases/latest`
export const doc = (path: string) => `${REPO}/blob/main/docs/${path}`

/** The prompt for a coding agent, from the one block in docs/install.md (the page it fetches). */
export const PROMPT = extractPrompt(install)
export const INSTALL = `git clone ${REPO} && agent-mesh/install.sh`

export const NEEDS = "You need git, Go, gh logged in for pull requests, and at least one agent CLI signed in."
export const SYSTEMS = "The daemon runs on Linux, macOS and Windows, WSL included. The desktop app is for Linux and Windows; there is an Android app, and the web app in your browser connects to a computer that has agent-mesh."
export const PERMISSIONS =
  "Workers run with --dangerously-skip-permissions: they can run any command on your machine without asking. They are held by their own worktree and branch, and by a rule never to merge or deploy. You can turn this off."
export const COST = "It spends your subscription: every worker and reviewer is a full agent session."
export const RELAY = "Remote access is on by default, through a hosted relay. It is encrypted and nothing is kept; the relay sees IP addresses, timing and volume. You can turn it off."
