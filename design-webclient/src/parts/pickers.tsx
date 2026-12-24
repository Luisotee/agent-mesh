import { ChevronDown, Folder, FolderSearch, Plus } from "lucide-react"
import { useState } from "react"
import { Mark } from "@/components/marks"
import { Button } from "@/components/ui/button"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList, CommandSeparator, CommandShortcut } from "@/components/ui/command"
import { DropdownMenu, DropdownMenuContent, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { type Agent, EFFORTS, MODELS } from "@/data"
import { useMesh } from "@/store"
import { Repos, Tile } from "./agent"

export type Pick3 = Pick<Agent, "cli" | "model" | "effort">

/** Model and effort, by the composer. */
export function ModelPicker({ value, onChange }: { value: Pick3; onChange: (v: Pick3) => void }) {
  return (
    <span className="flex min-w-0 items-center">
      <DropdownMenu>
        <DropdownMenuTrigger render={<Button type="button" variant="ghost" size="sm" className="touch min-w-0 text-foreground" aria-label={`Model: ${value.model}`} />}>
          <Mark cli={value.cli} className="size-3.5" />
          <span className="truncate">{value.model}</span>
          <ChevronDown className="opacity-60" />
        </DropdownMenuTrigger>
        <DropdownMenuContent className="w-52">
          <DropdownMenuRadioGroup
            value={value.model}
            onValueChange={(model: string) => {
              const next = MODELS.find((m) => m.model === model)
              if (next) onChange({ ...value, ...next })
            }}
          >
            {MODELS.map((m) => (
              <DropdownMenuRadioItem key={m.model} value={m.model} className="touch">
                <Mark cli={m.cli} className="size-3.5" />
                {m.model}
              </DropdownMenuRadioItem>
            ))}
          </DropdownMenuRadioGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      <DropdownMenu>
        <DropdownMenuTrigger render={<Button type="button" variant="ghost" size="sm" className="touch text-foreground" aria-label={`Effort: ${value.effort}`} />}>
          {value.effort}
          <ChevronDown className="opacity-60" />
        </DropdownMenuTrigger>
        <DropdownMenuContent>
          <DropdownMenuRadioGroup value={value.effort} onValueChange={(effort: string) => onChange({ ...value, effort })}>
            {EFFORTS.map((e) => (
              <DropdownMenuRadioItem key={e} value={e} className="touch">
                {e}
              </DropdownMenuRadioItem>
            ))}
          </DropdownMenuRadioGroup>
        </DropdownMenuContent>
      </DropdownMenu>
    </span>
  )
}

/** The Where? field: a project, a folder of the computer, or a GitHub link. */
export function Where({ value, onChange, compact }: { value?: string; onChange: (id: string) => void; compact?: boolean }) {
  const { projects } = useMesh()
  const [open, setOpen] = useState(false)
  const project = projects.find((p) => p.id === value)
  const pick = (id: string) => {
    onChange(id)
    setOpen(false)
  }
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          compact ? (
            <Button type="button" variant="ghost" size="sm" className="touch text-foreground" aria-label="Where?" />
          ) : (
            <Button type="button" variant="outline" className="h-14 w-full justify-start gap-3 px-3 text-base" aria-label="Where?" />
          )
        }
      >
        {project ? <Tile project={project} className={compact ? "size-5 rounded" : "size-9 rounded-lg"} /> : <FolderSearch className={compact ? "size-4" : "mx-2 size-5"} />}
        <span className="truncate">{project?.id ?? (compact ? "Where?" : "Pick or add a project")}</span>
        <ChevronDown className={compact ? "opacity-60" : "ml-auto opacity-60"} />
      </PopoverTrigger>
      <PopoverContent align="start" className={compact ? "w-80 p-0" : "w-(--anchor-width) p-0"}>
        <Command>
          <CommandInput placeholder="Search, or paste a GitHub link" className="max-md:text-base" />
          <CommandList>
            <CommandEmpty>No project or folder with that name.</CommandEmpty>
            <CommandGroup>
              {projects.map((p) => (
                <CommandItem key={p.id} value={p.id} onSelect={() => pick(p.id)} className="touch">
                  <Tile project={p} className="size-6 rounded-md" />
                  {p.id} <Repos project={p} />
                  <CommandShortcut className="tracking-normal">{p.computer}</CommandShortcut>
                </CommandItem>
              ))}
            </CommandGroup>
            <CommandSeparator />
            <CommandGroup>
              <CommandItem disabled className="touch">
                <Folder /> ~/projects/shop-docs <CommandShortcut className="tracking-normal">studio-mac</CommandShortcut>
              </CommandItem>
              <CommandItem disabled className="touch">
                <Plus /> New empty project
              </CommandItem>
            </CommandGroup>
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}
