import { describe, expect, it } from "vitest"

import { getProviderApiKeyUrl } from "./provider-registry"

describe("getProviderApiKeyUrl", () => {
  it("returns the provider's key portal", () => {
    expect(getProviderApiKeyUrl("openai")).toBe(
      "https://platform.openai.com/api-keys",
    )
  })

  it("resolves provider aliases and omits providers without a known portal", () => {
    const providers = [
      {
        id: "qwen-portal",
        aliases: ["qwen"],
        default_api_base: "",
        empty_api_key_allowed: false,
        create_allowed: true,
        default_model_allowed: true,
      },
    ]

    expect(getProviderApiKeyUrl("qwen", providers)).toBe(
      "https://dashscope.console.aliyun.com/apiKey",
    )
    expect(getProviderApiKeyUrl("local-provider", providers)).toBeUndefined()
  })
})
