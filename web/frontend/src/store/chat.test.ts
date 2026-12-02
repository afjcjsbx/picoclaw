import { getDefaultStore } from "jotai"
import { beforeEach, describe, expect, it } from "vitest"

import {
  getSessionAgentId,
  initializeSplitSessionState,
  setSessionAgentId,
  splitSessionStatesAtom,
} from "./chat"

beforeEach(() => {
  localStorage.clear()
})

describe("session agent bindings", () => {
  it("persists, updates, and clears an agent binding", () => {
    expect(setSessionAgentId("session-1", "support")).toBe(true)
    expect(getSessionAgentId("session-1")).toBe("support")
    expect(setSessionAgentId("session-1", "support")).toBe(false)
    expect(setSessionAgentId("session-1", "research")).toBe(true)
    expect(getSessionAgentId("session-1")).toBe("research")
    expect(setSessionAgentId("session-1", "")).toBe(true)
    expect(getSessionAgentId("session-1")).toBe("")
  })

  it("keeps cached split state aligned with loaded history", () => {
    initializeSplitSessionState("split-session", {
      messages: [],
      start: 0,
      hasMore: false,
      agentId: "support",
    })
    initializeSplitSessionState("split-session", {
      messages: [],
      start: 0,
      hasMore: false,
      agentId: "research",
    })

    expect(getSessionAgentId("split-session")).toBe("research")
    expect(
      getDefaultStore().get(splitSessionStatesAtom)["split-session"]?.agentId,
    ).toBe("research")
  })
})
