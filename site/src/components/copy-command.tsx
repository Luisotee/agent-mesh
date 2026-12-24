import { Check, Copy } from "lucide-react"
import { useState } from "react"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

/** A command and the button that copies it. */
export function CopyCommand({ command, className }: { command: string; className?: string }) {
  const [copied, setCopied] = useState(false)
  const copy = async () => {
    await navigator.clipboard.writeText(command)
    setCopied(true)
    setTimeout(() => setCopied(false), 2000)
  }
  return (
    <div className={cn("flex min-w-0 items-center gap-3 rounded-xl py-3 pr-3 pl-5", className)}>
      <code className="min-w-0 flex-1 font-mono text-sm leading-relaxed [overflow-wrap:anywhere]">{command}</code>
      <Button data-count="copy" variant="ghost" size="icon-lg" onClick={copy} aria-label={copied ? "Copied" : "Copy the command"} className="hover:bg-current/10 hover:text-inherit">
        {copied ? <Check /> : <Copy />}
      </Button>
    </div>
  )
}
