const VERSIONS = [
  { path: "task/", name: "One task", idea: "Follow one message through the app, from the first sentence to the report.", ground: "bg-[#ffd84d] text-[#14171f]" },
  { path: "rail/", name: "Rail", idea: "Six rooms, one for each thing it does. Try the parts.", ground: "bg-[#113d3a] text-white" },
]

export function HomePage() {
  return (
    <main className="mx-auto flex min-h-svh max-w-5xl flex-col gap-8 px-5 py-12 sm:px-8">
      <h1 className="text-3xl font-bold">Two directions for the agent-mesh website</h1>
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
