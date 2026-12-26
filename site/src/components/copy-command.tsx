import { Check, Copy } from "lucide-react"
import { Fragment, useState } from "react"
import { Button } from "@/components/ui/button"
import { t } from "@/lang"
import { cn } from "@/lib/utils"

/** A command or prompt and the button that copies it. */
export function CopyCommand({
  command,
  className,
  label,
  prose = false,
}: {
  command: string
  className?: string
  label?: string
  /** Set in the page's text face for the lines of a prompt, not a command. */
  prose?: boolean
}) {
  const [copied, setCopied] = useState(false)
  const copy = async () => {
    await navigator.clipboard.writeText(command)
    setCopied(true)
    setTimeout(() => setCopied(false), 2000)
  }
  const lines = command.split("\n")
  return (
    <div className={cn("flex min-w-0 flex-col items-end gap-1 rounded-xl py-3 pr-3 pl-4 sm:flex-row sm:items-center sm:gap-3 sm:pl-5", className)}>
      {/* It wraps at its spaces alone: an address broken in the middle reads as another command. */}
      <code
        className={cn(
          "w-full min-w-0 leading-relaxed sm:w-auto sm:flex-1",
          prose ? "font-sans text-base break-words sm:text-lg" : "font-mono text-[clamp(0.625rem,3.1vw,0.875rem)]",
        )}
      >
        {lines.map((line, l) => (
          <span key={l} className={lines.length > 1 ? "block" : undefined}>
            {prose
              ? // An address breaks after a "/", never inside a word.
                line.split("/").map((part, i) => (
                  <Fragment key={i}>
                    {i > 0 && "/"}
                    {i > 0 && <wbr />}
                    {part}
                  </Fragment>
                ))
              : line.split(" ").map((word, i) => (
                  <Fragment key={i}>
                    {i > 0 && " "}
                    <span className="whitespace-nowrap">{word}</span>
                  </Fragment>
                ))}
          </span>
        ))}
      </code>
      <Button data-count="copy" variant="ghost" size="icon-lg" onClick={copy} aria-label={label ?? t("Copy the command")} className="hover:bg-current/10 hover:text-inherit">
        {copied ? <Check /> : <Copy />}
      </Button>
      {/* Said aloud: the icon changing says it to the eye alone. */}
      <span role="status" className="sr-only">
        {copied ? t("Copied") : ""}
      </span>
    </div>
  )
}
