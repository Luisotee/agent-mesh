import { Bubble, BubbleContent } from "@/components/ui/bubble"
import { Message, MessageContent, MessageHeader } from "@/components/ui/message"
import { MessageScroller, MessageScrollerButton, MessageScrollerContent, MessageScrollerItem, MessageScrollerProvider, MessageScrollerViewport } from "@/components/ui/message-scroller"
import type { Agent } from "@/data"
import { cn } from "@/lib/utils"
import { agentsOf, type Found } from "@/store"
import { Disc } from "./agent"
import { Asks } from "./ask"
import { Composer } from "./composer"

export const asking = ({ agent, lead }: Found): Agent[] => (agent.id === lead.id ? agentsOf(lead) : [agent]).filter((a) => a.ask)

/**
 * A conversation with its composer. `dock` holds what waits for the user above the composer, always in sight, instead
 * of at the end of the messages.
 */
export function Chat({ found, dock, discs = true, width = "max-w-3xl" }: { found: Found; dock?: boolean; discs?: boolean; width?: string }) {
  const { agent, lead } = found
  const isLead = agent.id === lead.id
  const asks = <Asks agents={asking(found)} />
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <MessageScrollerProvider key={agent.id} autoScroll defaultScrollPosition="end">
        <MessageScroller className="flex-1">
          <MessageScrollerViewport aria-label="Conversation">
            <MessageScrollerContent className={cn("mx-auto w-full justify-end gap-5 px-4 py-5", width)}>
              {agent.lines.map((l, i) => (
                <MessageScrollerItem key={i} messageId={`${agent.id}${i}`} scrollAnchor={l.from === "you"}>
                  <Message align={l.from === "you" ? "end" : "start"} className="gap-3">
                    {l.from === "agent" && discs && <Disc agent={agent} lead={isLead} plain className="mt-1 size-8" />}
                    <MessageContent className="gap-1">
                      {l.from === "agent" && (
                        <MessageHeader className="gap-2 px-0 text-sm">
                          <span className="font-semibold text-foreground">{isLead ? "Lead" : agent.name}</span>
                          <time className="font-normal">{l.at}</time>
                        </MessageHeader>
                      )}
                      <Bubble align={l.from === "you" ? "end" : "start"} variant={l.from === "you" ? "secondary" : "ghost"}>
                        <BubbleContent className={cn("text-base", l.from === "you" && "rounded-2xl rounded-br-sm bg-mine! px-4 py-2.5")}>{l.text}</BubbleContent>
                      </Bubble>
                    </MessageContent>
                  </Message>
                </MessageScrollerItem>
              ))}
              {!dock && <MessageScrollerItem messageId="asks" className="[content-visibility:visible]">{asks}</MessageScrollerItem>}
            </MessageScrollerContent>
          </MessageScrollerViewport>
          <MessageScrollerButton />
        </MessageScroller>
      </MessageScrollerProvider>
      <div className={cn("mx-auto grid w-full gap-3 px-3 pb-[max(0.75rem,env(safe-area-inset-bottom))]", width)}>
        {dock && asks}
        <Composer key={agent.id} agent={agent} lead={isLead} />
      </div>
    </div>
  )
}
