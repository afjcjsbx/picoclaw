import { describe, expect, it } from "vitest"

import { buildPicoSocketUrl } from "./websocket"

describe("buildPicoSocketUrl", () => {
  it("pins the connection to the selected agent", () => {
    const url = new URL(buildPicoSocketUrl("v1:support:session-1", "support"))

    expect(url.pathname).toBe("/pico/ws")
    expect(url.searchParams.get("session_id")).toBe("v1:support:session-1")
    expect(url.searchParams.get("agent_id")).toBe("support")
  })

  it("keeps default-agent connections backward compatible", () => {
    const url = new URL(buildPicoSocketUrl("legacy-session"))

    expect(url.searchParams.get("session_id")).toBe("legacy-session")
    expect(url.searchParams.has("agent_id")).toBe(false)
  })
})
