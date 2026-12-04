import { describe, expect, it } from "vitest"

import type { ChatMessage } from "@/store/chat"

import { type ChatRenderMessage, buildChatRenderItems } from "./activity-groups"

function message(
  id: string,
  kind: ChatMessage["kind"],
  role: ChatMessage["role"] = "assistant",
): ChatRenderMessage {
  return {
    message: { id, role, content: id, timestamp: 0, kind },
    offset: 0,
  }
}

function ids(item: ReturnType<typeof buildChatRenderItems>[number]) {
  return item.type === "activity"
    ? item.items.map(({ message: itemMessage }) => itemMessage.id)
    : [item.item.message.id]
}

describe("buildChatRenderItems", () => {
  it("keeps approval prompts inside the running turn activity", () => {
    const items = buildChatRenderItems([
      message("thought-1", "thought"),
      message("tool-1", "tool_calls"),
      message("approval-1", "approval"),
      message("tool-2", "tool_calls"),
      message("thought-2", "thought"),
    ])

    expect(items).toHaveLength(1)
    expect(items[0].type).toBe("activity")
    expect(ids(items[0])).toEqual([
      "thought-1",
      "tool-1",
      "approval-1",
      "tool-2",
      "thought-2",
    ])
  })

  it("groups model failover notices with the turn activity", () => {
    const items = buildChatRenderItems([
      message("thought-1", "thought"),
      message("failover-1", "model_failover"),
      message("tool-1", "tool_calls"),
    ])

    expect(items).toHaveLength(1)
    expect(items[0].type).toBe("activity")
    expect(ids(items[0])).toEqual(["thought-1", "failover-1", "tool-1"])
  })

  it("does not start an activity card from an approval alone", () => {
    const items = buildChatRenderItems([message("approval-1", "approval")])

    expect(items).toEqual([
      {
        type: "message",
        item: expect.objectContaining({
          message: expect.objectContaining({ id: "approval-1" }),
        }),
      },
    ])
  })

  it("still splits activity across a regular assistant reply", () => {
    const items = buildChatRenderItems([
      message("thought-1", "thought"),
      message("reply-1", "normal"),
      message("thought-2", "thought"),
    ])

    expect(items.map((item) => item.type)).toEqual([
      "activity",
      "message",
      "activity",
    ])
  })
})
