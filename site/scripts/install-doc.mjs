// docs/install.md is the one source of /install.md (the page a coding agent fetches) and of the landing page's
// prompt. prerender.mjs calls this after the build; a missing section or a README prompt that differs fails it.
const PROMPT_HEADING = "## Let your agent install it"
const AGENT_HEADING = "### For the agent installing this"
const DROPPED = ["### What each CLI can do here", "### Lint and scan tools (contributors)"]
const DOC = "https://github.com/Luisotee/agent-mesh/blob/main/docs/install.md"

function level(line) {
  const m = line.match(/^(#+) /)
  return m ? m[1].length : 0
}

/** [start, end) line indices of the section whose heading is exactly `heading`, up to the next heading of its level or higher. */
function section(lines, heading, where) {
  const start = lines.findIndex((l) => l.trim() === heading)
  if (start < 0) throw new Error(`${where}: the heading "${heading}" is missing`)
  let end = start + 1
  while (end < lines.length && !(level(lines[end]) > 0 && level(lines[end]) <= level(heading))) end++
  return [start, end]
}

function firstFence(lines, heading, end, where) {
  for (let i = heading + 1; i < end; i++) {
    const open = lines[i].match(/^```(\S*)\s*$/)
    if (!open) continue
    for (let j = i + 1; j < end; j++) {
      if (lines[j].trim() === "```") {
        const text = lines.slice(i + 1, j).join("\n").trim()
        if (!text) throw new Error(`${where}: the code block is empty`)
        return text
      }
    }
    throw new Error(`${where}: the code block is not closed`)
  }
  throw new Error(`${where}: no code block under "${lines[heading].trim()}"`)
}

/** The prompt block under "Let your agent install it": the landing page shows it and README.md must carry it. */
export function extractPrompt(install) {
  const lines = install.split("\n")
  if (!lines.some((l) => l.trim() === AGENT_HEADING)) throw new Error(`docs/install.md: the heading "${AGENT_HEADING}" is missing`)
  const [start, end] = section(lines, PROMPT_HEADING, "docs/install.md")
  return firstFence(lines, start, end, "docs/install.md")
}

/** The text of /install.md from docs/install.md: two contributor sections dropped, relative links made absolute. */
export function installPage(install, readme) {
  const prompt = extractPrompt(install)
  const readmeLines = readme.split("\n")
  const [rs, re] = section(readmeLines, "## Install", "README.md")
  const readmePrompt = firstFence(readmeLines, rs, re, "README.md")
  if (readmePrompt !== prompt) {
    throw new Error("README.md's prompt under ## Install differs from docs/install.md's (both must be the same block)")
  }

  const lines = install.split("\n")
  const drop = DROPPED.map((h) => section(lines, h, "docs/install.md"))
  const kept = lines.filter((_, i) => !drop.some(([s, e]) => i >= s && i < e))
  // Links in docs/install.md are relative to docs/: the served page lives at the site's root, so point at the repo.
  const page = kept.join("\n").replace(/\]\(([^)\s]+)\)/g, (whole, target) => {
    if (/^(?:[a-z][a-z0-9+.-]*:|#|\/)/i.test(target)) return whole
    return `](${new URL(target, DOC).href})`
  })
  return page.trimEnd() + "\n"
}
