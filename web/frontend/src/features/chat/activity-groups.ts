import type { ChatMessage } from "@/store/chat"

export interface ChatRenderMessage {
  message: ChatMessage
  offset: number
  toolName?: string
}

export type ChatRenderItem =
  | { type: "message"; item: ChatRenderMessage }
  | {
      type: "activity"
      items: ChatRenderMessage[]
      label: string
      startIndex: number
    }

const ACTIVITY_KINDS = new Set([
  "thought",
  "tool_calls",
  "tool_feedback",
  "model_failover",
])

function isActivityMessage(message: ChatMessage): boolean {
  return message.role === "assistant" && ACTIVITY_KINDS.has(message.kind ?? "")
}

// Approval prompts are control messages that interrupt the model stream while
// the user decides. They belong to the same turn activity as the surrounding
// reasoning and tool calls, so they must not split it into separate cards.
function continuesActivity(message: ChatMessage): boolean {
  return (
    isActivityMessage(message) ||
    (message.role === "assistant" && message.kind === "approval")
  )
}

export function buildChatRenderItems(
  messages: readonly ChatRenderMessage[],
): ChatRenderItem[] {
  const renderItems: ChatRenderItem[] = []

  messages.forEach((item, index) => {
    const previous = renderItems.at(-1)

    if (continuesActivity(item.message) && previous?.type === "activity") {
      previous.items.push(item)
    } else if (isActivityMessage(item.message)) {
      renderItems.push({
        type: "activity",
        items: [item],
        label: "",
        startIndex: index,
      })
    } else {
      renderItems.push({ type: "message", item })
    }
  })

  return renderItems
}
