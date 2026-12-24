import { ArrowUp, Paperclip } from "lucide-react"
import { type FormEvent, type ReactNode, useState } from "react"
import { InputGroup, InputGroupAddon, InputGroupButton, InputGroupTextarea } from "@/components/ui/input-group"
import { type Agent, MODELS } from "@/data"
import { cn } from "@/lib/utils"
import { useMesh } from "@/store"
import { ModelPicker, type Pick3, Where } from "./pickers"

function Box({ label, onSend, before, sendLabel = "Send", disabled, className, rows = 1, top, children }: { label: string; onSend: (text: string) => void; before?: ReactNode; sendLabel?: string; disabled?: boolean; className?: string; rows?: number; top?: ReactNode; children: ReactNode }) {
  const [text, setText] = useState("")
  const empty = !text.trim() || disabled
  const submit = (e?: FormEvent) => {
    e?.preventDefault()
    if (empty) return
    onSend(text.trim())
    setText("")
  }
  return (
    <form onSubmit={submit} className={className}>
      {before}
      <InputGroup className="rounded-xl bg-field dark:bg-field">
        <InputGroupTextarea
          value={text}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
              e.preventDefault()
              submit()
            }
          }}
          rows={rows}
          aria-label={label}
          placeholder={label}
          className={cn("max-h-40 px-3.5 pt-3 text-base md:text-base", rows > 1 ? "min-h-24" : "min-h-11")}
        />
        {top && (
          <InputGroupAddon align="block-start" className="px-1.5 pt-1.5">
            {top}
          </InputGroupAddon>
        )}
        {/* The button is aria-disabled: a disabled one makes InputGroup fade everything in it. */}
        <InputGroupAddon align="block-end" className="gap-0.5 px-1.5 pb-1.5">
          {children}
          <InputGroupButton size="icon-sm" className="touch-square ml-auto" aria-label="Attach a file">
            <Paperclip />
          </InputGroupButton>
          <InputGroupButton type="submit" variant="default" size={sendLabel === "Send" ? "icon-sm" : "sm"} className={cn("aria-disabled:opacity-45", sendLabel === "Send" ? "touch-square" : "touch px-4 font-semibold")} aria-label={sendLabel} aria-disabled={empty}>
            {sendLabel === "Send" ? <ArrowUp /> : sendLabel}
          </InputGroupButton>
        </InputGroupAddon>
      </InputGroup>
    </form>
  )
}

export function Composer({ agent, lead, className }: { agent: Agent; lead?: boolean; className?: string }) {
  const { send } = useMesh()
  const [pick, setPick] = useState<Pick3>(agent)
  return (
    <Box label={lead ? "Message the lead" : "Message the worker"} onSend={(t) => send(agent.id, t)} className={className}>
      <ModelPicker value={pick} onChange={setPick} />
    </Box>
  )
}

/** New lead. `compact` keeps Where? inside the composer. */
export function NewLead({ project, compact, className }: { project?: string; compact?: boolean; className?: string }) {
  const { start } = useMesh()
  const [where, setWhere] = useState(project)
  const [pick, setPick] = useState<Pick3>({ ...MODELS[0], effort: "high" })
  return (
    <Box
      label="What should the lead do?"
      sendLabel="Start"
      rows={3}
      disabled={!where}
      onSend={(text) => where && start(where, text, pick)}
      className={className}
      top={compact && <Where compact value={where} onChange={setWhere} />}
      before={
        !compact && (
          <div className="mb-5">
            <p className="mb-2 font-semibold">Where?</p>
            <Where value={where} onChange={setWhere} />
          </div>
        )
      }
    >
      <ModelPicker value={pick} onChange={setPick} />
    </Box>
  )
}
