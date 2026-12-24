import { Hammer } from "lucide-react"
import { createContext, type ReactNode, use, useCallback, useEffect, useMemo, useRef, useState } from "react"
import { type Agent, type Lead, type Line, PROJECTS, type Project, type State } from "./data"

export type Place = "limits" | "computers" | "settings" | "sign-in" | "changes" | "terminal"

export interface Found {
  project: Project
  lead: Lead
  agent: Agent
}

/** The address, so that Back, bookmarks and Cmd-click work: `#/`, `#/p/<project>`, `#/new`, `#/new/<project>`, `#/a/<agent>`, `#/a/<agent>/<place>`. */
export interface Route {
  at: "home" | "project" | "new" | "agent"
  id?: string
  place?: Place
}

export const link = {
  home: "#/",
  project: (id: string) => `#/p/${id}`,
  add: (project?: string) => (project ? `#/new/${project}` : "#/new"),
  agent: (id: string, place?: Place) => (place ? `#/a/${id}/${place}` : `#/a/${id}`),
}

function readRoute(): Route {
  const [, first, id, place] = location.hash.split("/")
  if (first === "new") return { at: "new", id }
  if (first === "p" && id) return { at: "project", id }
  if (first === "a" && id) return { at: "agent", id, place: place as Place | undefined }
  return { at: "home" }
}

function useRoute(): Route {
  const [route, setRoute] = useState(readRoute)
  useEffect(() => {
    const read = () => setRoute(readRoute())
    window.addEventListener("hashchange", read)
    return () => window.removeEventListener("hashchange", read)
  }, [])
  return route
}

const now = () => new Date().toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" })
export const agentsOf = (lead: Lead): Agent[] => [lead, ...lead.workers]
export const asksOf = (lead: Lead) => agentsOf(lead).filter((a) => a.ask)
export const waitingIn = (project: Project) => project.leads.reduce((n, l) => n + asksOf(l).length, 0)
export const unreadIn = (project: Project) => project.leads.some((l) => l.unread)
export const works = (state: State) => state === "building" || state === "review" || state === "planning"

const REPLY = "This is a design with made-up data, so nobody is working on that. In the client your agent answers here."

function useStore() {
  const [projects, setProjects] = useState(PROJECTS)
  const [place, setPlace] = useState<Place>()
  const route = useRoute()
  const timers = useRef<number[]>([])
  useEffect(() => () => timers.current.forEach(clearTimeout), [])
  const later = (ms: number, run: () => void) => timers.current.push(window.setTimeout(run, ms))

  const change = useCallback((id: string, to: (a: Agent) => Partial<Lead>) => {
    const edit = <T extends Agent>(a: T): T => (a.id === id ? { ...a, ...to(a) } : a)
    setProjects((ps) => ps.map((p) => ({ ...p, leads: p.leads.map((l) => ({ ...edit(l), workers: edit(l).workers.map(edit) })) })))
  }, [])
  const say = useCallback((id: string, from: Line["from"], text: string, more: Partial<Lead> = {}) => change(id, (a) => ({ ...more, lines: [...a.lines, { from, text, at: now() }] })), [change])

  const all = useMemo(() => projects.flatMap((project) => project.leads.flatMap((lead) => agentsOf(lead).map((agent): Found => ({ project, lead, agent })))), [projects])
  const find = (id?: string) => all.find((f) => f.agent.id === id)

  // Opening a lead is reading it.
  const opened = route.at === "agent" ? route.id : undefined
  useEffect(() => {
    if (opened) change(opened, () => ({ unread: false }))
  }, [opened, change])

  const waiting = all.filter((f) => f.agent.ask)
  useEffect(() => {
    const name = opened ? find(opened)?.agent.name : undefined
    document.title = `${waiting.length ? `(${waiting.length}) ` : ""}${name ?? "agent-mesh"}`
  })

  const answer = (agent: Agent, text: string) => {
    say(agent.id, "you", text, { ask: undefined, state: "building", doing: "Building" })
    later(900, () => say(agent.id, "agent", agent.ask?.kind === "plan" ? "Building it now, in this same conversation." : `${text}. Starting now.`))
    if (agent.ask?.kind === "plan") later(5000, () => say(agent.id, "agent", "The checks pass and #88 is open. Antigravity reviews it.", { state: "review", doing: "#88 in review", pr: "#88" }))
  }
  const send = (id: string, text: string) => {
    say(id, "you", text)
    later(800, () => say(id, "agent", REPLY))
  }
  const start = (projectId: string, text: string, pick: Pick<Agent, "cli" | "model" | "effort">) => {
    const id = `new${Date.now()}`
    const lead: Lead = { ...pick, id, name: text.length > 40 ? `${text.slice(0, 40).trimEnd()}…` : text, icon: Hammer, state: "planning", at: now(), doing: "Reading the repo", lines: [{ from: "you", text, at: now() }], workers: [] }
    setProjects((ps) => ps.map((p) => (p.id === projectId ? { ...p, leads: [lead, ...p.leads] } : p)))
    location.hash = link.agent(id)
    later(1200, () => say(id, "agent", "Reading the repo first. I come back with a plan or a question."))
  }

  return { projects, all, find, waiting, route, place, setPlace, answer, send, start }
}

const Context = createContext<ReturnType<typeof useStore> | null>(null)
export const MeshProvider = ({ children }: { children: ReactNode }) => <Context value={useStore()}>{children}</Context>
export function useMesh() {
  const mesh = use(Context)
  if (!mesh) throw new Error("useMesh needs a MeshProvider")
  return mesh
}
