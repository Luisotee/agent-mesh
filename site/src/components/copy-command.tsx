import { Check, Copy } from "lucide-react"
import { Fragment, useState } from "react"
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
    <div className={cn("flex min-w-0 flex-col items-end gap-1 rounded-xl py-3 pr-3 pl-4 sm:flex-row sm:items-center sm:gap-3 sm:pl-5", className)}>
      {/* It wraps at its spaces alone: an address broken in the middle reads as another command. */}
      <code className="w-full min-w-0 font-mono text-[clamp(0.625rem,3.1vw,0.875rem)] leading-relaxed sm:w-auto sm:flex-1">
        {command.split(" ").map((word, i) => (
          <Fragment key={i}>
            {i > 0 && " "}
            <span className="whitespace-nowrap">{word}</span>
          </Fragment>
        ))}
      </code>
      <Button data-count="copy" variant="ghost" size="icon-lg" onClick={copy} aria-label="Copy the command" className="hover:bg-current/10 hover:text-inherit">
        {copied ? <Check /> : <Copy />}
      </Button>
      {/* Said aloud: the icon changing says it to the eye alone. */}
      <span role="status" className="sr-only">
        {copied ? "Copied" : ""}
      </span>
    </div>
  )
}
