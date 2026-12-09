import { afterEach, describe, expect, it, vi } from "vitest"

import { setToolState } from "./tools"

afterEach(() => {
  vi.unstubAllGlobals()
})

function okResponse() {
  return new Response(JSON.stringify({ status: "ok" }), {
    status: 200,
    headers: { "content-type": "application/json" },
  })
}

describe("setToolState", () => {
  it("sends the optional self write flag", async () => {
    const fetchMock = vi.fn().mockResolvedValue(okResponse())
    vi.stubGlobal("fetch", fetchMock)

    await setToolState("self", true, true)

    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(url).toBe("/api/tools/self/state")
    expect(init.method).toBe("PUT")
    expect(JSON.parse(String(init.body))).toEqual({
      enabled: true,
      write: true,
    })
  })

  it("omits write for regular tool toggles", async () => {
    const fetchMock = vi.fn().mockResolvedValue(okResponse())
    vi.stubGlobal("fetch", fetchMock)

    await setToolState("exec", false)

    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(JSON.parse(String(init.body))).toEqual({ enabled: false })
  })
})
