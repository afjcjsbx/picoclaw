import { fireEvent, render, screen, within } from "@testing-library/react"
import { beforeAll, describe, expect, it, vi } from "vitest"

import type { ModelInfo, ModelProviderOption } from "@/api/models"

import { ModelSelector } from "./model-selector"

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key }),
}))

function model(
  index: number,
  modelName: string,
  provider: string,
  authMethod?: string,
): ModelInfo {
  return {
    index,
    model_name: modelName,
    provider,
    model: modelName,
    api_key: "",
    auth_method: authMethod,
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
  {
    id: "antigravity",
    display_name: "Google Code Assist",
    default_api_base: "",
    empty_api_key_allowed: true,
    create_allowed: true,
    default_model_allowed: true,
  },
  {
    id: "ollama",
    display_name: "Ollama",
    default_api_base: "http://localhost:11434/v1",
    empty_api_key_allowed: true,
    create_allowed: true,
    default_model_allowed: true,
    local: true,
  },
]

beforeAll(() => {
  Element.prototype.hasPointerCapture = () => false
  Element.prototype.releasePointerCapture = () => {}
  Element.prototype.setPointerCapture = () => {}
  Element.prototype.scrollIntoView = () => {}
})

describe("ModelSelector", () => {
  it("groups the popup options by auth method and provider", () => {
    render(
      <ModelSelector
        defaultModelName="gpt-4o-openai"
        apiKeyModels={[
          model(0, "gpt-4o-openai", "openai"),
          model(1, "gpt-4o-openrouter", "openrouter"),
        ]}
        oauthModels={[model(2, "gemini-oauth", "antigravity", "oauth")]}
        localModels={[model(3, "llama-local", "ollama")]}
        providerOptions={PROVIDER_OPTIONS}
        onValueChange={() => {}}
      />,
    )

    fireEvent.keyDown(screen.getByRole("combobox"), { key: "ArrowDown" })

    expect(screen.getByText("chat.modelGroup.apikey")).toBeInTheDocument()
    expect(screen.getByText("chat.modelGroup.oauth")).toBeInTheDocument()
    expect(screen.getByText("chat.modelGroup.local")).toBeInTheDocument()

    const openaiGroup = screen.getByRole("group", { name: "OpenAI" })
    expect(
      within(openaiGroup).getByRole("option", { name: "gpt-4o-openai" }),
    ).toBeInTheDocument()
    const openrouterGroup = screen.getByRole("group", {
      name: "OpenRouter",
    })
    expect(
      within(openrouterGroup).getByRole("option", {
        name: "gpt-4o-openrouter",
      }),
    ).toBeInTheDocument()
    expect(
      within(
        screen.getByRole("group", { name: "Google Code Assist" }),
      ).getByRole("option", { name: "gemini-oauth" }),
    ).toBeInTheDocument()
    expect(
      within(screen.getByRole("group", { name: "Ollama" })).getByRole(
        "option",
        { name: "llama-local" },
      ),
    ).toBeInTheDocument()
  })
})
