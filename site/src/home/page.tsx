const VERSIONS = [
  { path: "rail/", name: "Rail", idea: "The first screen is the app itself. Click around in it.", ground: "bg-[#113d3a] text-white" },
  { path: "task/", name: "One task", idea: "Scroll one sentence all the way to a merged pull request.", ground: "bg-[#ffd84d] text-[#14171f]" },
  { path: "manual/", name: "Text first", idea: "A page of a good manual: the claim, the command, the comparison.", ground: "bg-white text-[#1a1a1a] ring-1 ring-black/15 ring-inset" },
  { path: "mesh/", name: "The mesh", idea: "One picture of machines, repos and agents that you travel through.", ground: "bg-[#1b36e0] text-white" },
]

export function HomePage() {
  return (
    <main className="mx-auto flex min-h-svh max-w-5xl flex-col gap-8 px-5 py-12 sm:px-8">
      <h1 className="text-3xl font-bold">Four directions for the agent-mesh website</h1>
      <ul className="grid flex-1 auto-rows-fr gap-3">
        {VERSIONS.map((v) => (
          <li key={v.path}>
            <a href={`${v.path}index.html`} className={`flex h-full flex-col justify-end gap-1 rounded-2xl p-6 outline-offset-4 focus-visible:outline-2 focus-visible:outline-black sm:p-8 ${v.ground}`}>
              <span className="text-2xl font-bold sm:text-3xl">{v.name}</span>
              <span className="text-base sm:text-lg">{v.idea}</span>
            </a>
          </li>
        ))}
      </ul>
    </main>
  )
}
