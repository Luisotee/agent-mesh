// What the pages say in common. Every fact here stands in README.md or docs/.

export const REPO = "https://github.com/Luisotee/agent-mesh"
export const WEB_APP = "https://agent-mesh.luisotee.com"
export const RELEASES = `${REPO}/releases/latest`
export const doc = (path: string) => `${REPO}/blob/main/docs/${path}`

export const INSTALL = `git clone ${REPO} && agent-mesh/install.sh`
export const ASK = "/delegate how does shop-api compute restockedAt, and is it ever null?"
export const CHANGE = "/delegate add a restockedAt field to GET /products/:id in shop-api"

export const NEEDS = "You need git, Go, gh logged in for pull requests, and at least one agent CLI signed in."
export const SYSTEMS = "The daemon runs on Linux, macOS (not run on a Mac yet) and Windows, WSL included. The desktop app is for Linux and Windows; there is an Android app, and the browser client needs no install."
export const PERMISSIONS =
  "Workers run with --dangerously-skip-permissions: they can run any command on your machine without asking. They are held by their own worktree and branch, and by a rule never to merge or deploy. You can turn this off."
export const COST = "It spends your subscription: every worker and reviewer is a full agent session."
export const RELAY = "Remote access is on by default, through a hosted relay. It is encrypted and nothing is kept; the relay sees IP addresses, timing and volume. You can turn it off."
