import readme from "../../../README.md?raw"

export interface Column {
  name: string
  href?: string
}

/** The comparison table of the README, read from it at build so that the two never differ. */
function read() {
  const start = readme.indexOf("## How it compares")
  const lines = readme.slice(start, readme.indexOf("## Install", start)).split("\n").filter((l) => l.startsWith("|"))
  const cells = (line: string) => line.split("|").slice(1, -1).map((c) => c.trim())
  const columns: Column[] = cells(lines[0]).slice(1).map((c) => {
    const link = c.match(/^\[(.+)\]\((.+)\)$/)
    return link ? { name: link[1], href: link[2] } : { name: c.replaceAll("*", "") }
  })
  const rows = lines
    .slice(2)
    .map(cells)
    // The new desktop app has no macOS build yet.
    .filter(([feature]) => feature !== "Desktop app on macOS")
    .map(([feature, ...values]) => ({ feature, values }))
  if (columns.length !== 7 || rows.length < 10) throw new Error("the README's comparison table was not found")
  return { columns, rows }
}

export const compare = read()
