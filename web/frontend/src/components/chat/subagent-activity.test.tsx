import { fireEvent, render, screen } from "@testing-library/react"
import { beforeEach, describe, expect, it, vi } from "vitest"

import type { SubagentActiveTask } from "@/api/subagents"

import { SubagentActivity } from "./subagent-activity"

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string, options?: Record<string, unknown>) => {
      const template =
        typeof options?.defaultValue === "string" ? options.defaultValue : key
      return template.replace(/{{\s*(\w+)\s*}}/g, (_, name: string) =>
        String(options?.[name] ?? ""),
      )
    },
  }),
}))

const ACTIVE_TASK: SubagentActiveTask = {
  turn_id: "subturn-1",
  child_id: "subturn-1",
  label: "Standards review PR 831",
  agent_id: "general",
  agent_name: "general",
  model: "deepseek-v4.1-flash",
  thinking_level: "xhigh",
  total_tokens: 322_700,
  phase: "tools",
  iteration: 2,
  depth: 1,
  started_at: new Date(Date.now() - 12_000).toISOString(),
  status: "running",
}

const RECENT_TASK: SubagentActiveTask = {
  turn_id: "subturn-2",
  child_id: "subturn-2",
  label: "Spec review PR 831",
  agent_id: "general",
  agent_name: "general",
  model: "deepseek-v4.1-flash",
  thinking_level: "xhigh",
  total_tokens: 2_298_200,
  phase: "",
  iteration: 4,
  depth: 1,
  started_at: new Date(Date.now() - 20_000).toISOString(),
  finished_at: new Date().toISOString(),
  duration_ms: 5000,
  status: "completed",
}

beforeEach(() => {
  window.localStorage.clear()
})

describe("SubagentActivity", () => {
  it("renders nothing when there are no subagents", () => {
    const { container } = render(
      <SubagentActivity sessionId="session-1" active={[]} recent={[]} />,
    )
    expect(container).toBeEmptyDOMElement()
  })

  it("shows active and finished subagents in the popover", async () => {
    render(
      <SubagentActivity
        sessionId="session-1"
        active={[ACTIVE_TASK]}
        recent={[RECENT_TASK]}
      />,
    )

    const trigger = screen.getByRole("button", { name: /2 subagents/i })
    fireEvent.click(trigger)

    expect(await screen.findByText("Standards review PR 831")).toBeVisible()
    expect(screen.getByText("Spec review PR 831")).toBeVisible()
    expect(screen.getByText(/322\.7K tokens/)).toHaveTextContent(
      "general · deepseek-v4.1-flash · Max · 322.7K tokens",
    )
    expect(screen.getByText(/2\.3M tokens/)).toBeVisible()
  })

  it("archives finished subagents while keeping the active ones", async () => {
    render(
      <SubagentActivity
        sessionId="session-1"
        active={[ACTIVE_TASK]}
        recent={[RECENT_TASK]}
      />,
    )

    fireEvent.click(screen.getByRole("button", { name: /2 subagents/i }))
    expect(await screen.findByText("Spec review PR 831")).toBeVisible()

    fireEvent.click(
      screen.getByRole("button", { name: /Archive finished subagents/i }),
    )

    expect(screen.queryByText("Spec review PR 831")).not.toBeInTheDocument()
    expect(screen.getByText("Standards review PR 831")).toBeVisible()
    expect(
      screen.getByRole("button", { name: /1 subagent/i }),
    ).toBeInTheDocument()
  })
})
