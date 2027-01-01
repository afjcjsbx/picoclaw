import { fireEvent, render, screen, waitFor } from "@testing-library/react"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { getSubagentConversation } from "@/api/subagents"
import type { SubagentActiveTask } from "@/api/subagents"

import { SubagentActivity } from "./subagent-activity"

vi.mock("@/api/subagents", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api/subagents")>()),
  getSubagentConversation: vi.fn(),
}))

vi.mock("react-i18next", async (importOriginal) => ({
  ...(await importOriginal<typeof import("react-i18next")>()),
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
  goal: "Review the pending patch against repository coding standards.",
  task: "Review the pending patch against repository coding standards.",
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
  goal: "Verify the implementation matches the requested behavior.",
  task: "Verify the implementation matches the requested behavior.",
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
  vi.mocked(getSubagentConversation).mockReset()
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

  it("reveals the handled request when a subagent row is clicked", async () => {
    render(
      <SubagentActivity
        sessionId="session-1"
        active={[ACTIVE_TASK]}
        recent={[RECENT_TASK]}
      />,
    )

    fireEvent.click(screen.getByRole("button", { name: /2 subagents/i }))
    const row = await screen.findByRole("button", {
      name: /Standards review PR 831/i,
    })
    expect(row).toHaveAttribute("aria-expanded", "false")
    expect(
      screen.queryByText(
        "Review the pending patch against repository coding standards.",
      ),
    ).not.toBeInTheDocument()

    fireEvent.click(row)
    expect(row).toHaveAttribute("aria-expanded", "true")
    expect(
      screen.getByText(
        "Review the pending patch against repository coding standards.",
      ),
    ).toBeVisible()
    expect(screen.getByText("Request")).toBeVisible()

    fireEvent.click(row)
    expect(row).toHaveAttribute("aria-expanded", "false")
    expect(
      screen.queryByText(
        "Review the pending patch against repository coding standards.",
      ),
    ).not.toBeInTheDocument()
  })

  it("opens an ephemeral conversation when the request is clicked", async () => {
    vi.mocked(getSubagentConversation).mockResolvedValue({
      runtime_available: true,
      found: true,
      task: ACTIVE_TASK,
      messages: [
        {
          role: "user",
          content:
            "Review the pending patch against repository coding standards.",
          created_at: ACTIVE_TASK.started_at,
        },
        {
          role: "assistant",
          content: "Found two standards violations.",
          created_at: ACTIVE_TASK.started_at,
        },
      ],
    })

    render(
      <SubagentActivity
        sessionId="session-1"
        active={[ACTIVE_TASK]}
        recent={[RECENT_TASK]}
      />,
    )

    fireEvent.click(screen.getByRole("button", { name: /2 subagents/i }))
    fireEvent.click(
      await screen.findByRole("button", {
        name: /Standards review PR 831/i,
      }),
    )
    fireEvent.click(
      screen.getByRole("button", {
        name: /Review the pending patch against repository coding standards/i,
      }),
    )

    await waitFor(() => {
      expect(getSubagentConversation).toHaveBeenCalledWith(
        "subturn-1",
        "pico:session-1",
        expect.any(AbortSignal),
      )
    })
    expect(await screen.findByRole("dialog")).toBeVisible()
    expect(
      await screen.findByText("Found two standards violations."),
    ).toBeVisible()
    expect(screen.getByText("Ephemeral")).toBeVisible()
    expect(screen.getByText("Standards review PR 831")).toBeVisible()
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
