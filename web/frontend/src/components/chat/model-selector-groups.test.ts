import { describe, expect, it } from "vitest"

import type { ModelInfo, ModelProviderOption } from "@/api/models"

import { groupModelsByProvider } from "./model-selector-groups"

function model(index: number, modelName: string, provider?: string): ModelInfo {
  return {
    index,
    model_name: modelName,
    provider,
    model: modelName,
    api_key: "",
    enabled: true,
    available: true,
    status: "available",
    is_default: false,
    is_virtual: false,
  }
}

const PROVIDER_OPTIONS: ModelProviderOption[] = [
  {
    id: "openai",
    display_name: "OpenAI",
    icon_slug: "openai",
    domain: "openai.com",
    default_api_base: "https://api.openai.com/v1",
    empty_api_key_allowed: false,
    create_allowed: true,
    default_model_allowed: true,
    aliases: ["gpt"],
  },
  {
    id: "openrouter",
    display_name: "OpenRouter",
    icon_slug: "openrouter",
    domain: "openrouter.ai",
    default_api_base: "https://openrouter.ai/api/v1",
    empty_api_key_allowed: false,
    create_allowed: true,
    default_model_allowed: true,
  },
]

describe("groupModelsByProvider", () => {
  it("groups models by provider and keeps provider display metadata", () => {
    const groups = groupModelsByProvider(
      [
        model(0, "gpt-4o", "openai"),
        model(1, "claude-sonnet", "openrouter"),
        model(2, "gpt-4o-mini", "gpt"),
      ],
      PROVIDER_OPTIONS,
      "Unknown provider",
    )

    expect(groups.map((group) => group.provider.label)).toEqual([
      "OpenAI",
      "OpenRouter",
    ])
    expect(groups[0].provider).toMatchObject({
      key: "openai",
      label: "OpenAI",
      iconSlug: "openai",
    })
    expect(groups[0].models.map((entry) => entry.model_name)).toEqual([
      "gpt-4o",
      "gpt-4o-mini",
    ])
    expect(groups[1].models.map((entry) => entry.model_name)).toEqual([
      "claude-sonnet",
    ])
  })

  it("falls back to the raw provider id or the unknown label", () => {
    const groups = groupModelsByProvider(
      [
        model(0, "custom-a", "custom"),
        model(1, "custom-b", " "),
        model(2, "custom-c", undefined),
      ],
      PROVIDER_OPTIONS,
      "Unknown provider",
    )

    expect(groups.map((group) => group.provider.label)).toEqual([
      "custom",
      "Unknown provider",
    ])
    expect(groups[1].models.map((entry) => entry.model_name)).toEqual([
      "custom-b",
      "custom-c",
    ])
  })
})
