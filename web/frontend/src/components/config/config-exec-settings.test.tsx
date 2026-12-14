import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRouter,
} from "@tanstack/react-router"
import { fireEvent, render, screen, waitFor } from "@testing-library/react"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { ConfigPage } from "@/components/config/config-page"
import { SidebarProvider } from "@/components/ui/sidebar"
import i18n from "@/i18n"

vi.mock("@/hooks/use-mobile", () => ({ useIsMobile: () => false }))

const localLabel = "Allow Local Workbench Commands"
const remoteLabel = "Allow Remote Commands"

function renderConfig(exec: Record<string, unknown> = {}) {
  let savedExec = exec
  const patches: Record<string, unknown>[] = []
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const router = createRouter({
    routeTree: createRootRoute({ component: ConfigPage }),
    history: createMemoryHistory(),
  })

  vi.spyOn(window, "scrollTo").mockImplementation(() => undefined)
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    switch (input) {
      case "/api/config": {
        if (init?.method === "PATCH") {
          const request = JSON.parse(String(init.body)) as {
            tools: { exec: Record<string, unknown> }
          }
          const patch = request.tools.exec
          patches.push(patch)
          savedExec = { ...savedExec, ...patch }
          return Response.json({ status: "ok" })
        }
        return Response.json({
          agents: { defaults: { workspace: "test-workspace" } },
          tools: { exec: savedExec },
        })
      }
      case "/api/models":
        return Response.json({ models: [] })
      case "/api/system/launcher-config":
        return Response.json({ port: 18800, public: false })
      case "/api/system/autostart":
        return Response.json({ supported: false })
      case "/api/system/version":
        return Response.json({ version: "test" })
      case "/api/gateway/status":
        return Response.json({ gateway_status: "running" })
      default:
        throw new Error(`Unexpected request to ${String(input)}`)
    }
  })

  render(
    <QueryClientProvider client={queryClient}>
      <SidebarProvider>
        <RouterProvider router={router} />
      </SidebarProvider>
    </QueryClientProvider>,
  )
  return { patches, queryClient }
}

beforeEach(async () => {
  await i18n.changeLanguage("en")
})

describe("workbench command settings", () => {
  it("defaults missing permissions to off and applies a local change only on save", async () => {
    const { patches, queryClient } = renderConfig()
    const local = await screen.findByRole("switch", { name: localLabel })
    const remote = screen.getByRole("switch", { name: remoteLabel })

    expect(local).not.toBeChecked()
    expect(local).toHaveAccessibleDescription(
      /workspace restrictions and command rules still apply/i,
    )
    expect(remote).not.toBeChecked()

    fireEvent.click(screen.getByText(localLabel))
    expect(local).toBeChecked()
    expect(patches).toHaveLength(0)

    fireEvent.click(screen.getByRole("button", { name: "Reset" }))
    expect(local).not.toBeChecked()
    expect(patches).toHaveLength(0)

    fireEvent.click(local)
    fireEvent.click(screen.getByRole("button", { name: "Save" }))
    await waitFor(() => expect(patches).toHaveLength(1))
    expect(patches[0]).toMatchObject({ allow_local_workbench: true })
    expect(patches[0]).not.toHaveProperty("allow_remote")
    await waitFor(() =>
      expect(queryClient.getQueryData(["config"])).toMatchObject({
        tools: { exec: { allow_local_workbench: true } },
      }),
    )
    expect(local).toBeChecked()
    expect(remote).not.toBeChecked()
  })

  it("saves a local revocation while preserving an explicit remote permission", async () => {
    const { patches } = renderConfig({
      allow_local_workbench: true,
      allow_remote: true,
    })
    const local = await screen.findByRole("switch", {
      name: localLabel,
      checked: true,
    })
    const remote = screen.getByRole("switch", { name: remoteLabel })
    expect(remote).toBeChecked()

    fireEvent.click(local)
    fireEvent.click(screen.getByRole("button", { name: "Save" }))
    await waitFor(() => expect(patches).toHaveLength(1))
    expect(patches[0]).toMatchObject({ allow_local_workbench: false })
    expect(patches[0]).not.toHaveProperty("allow_remote")
    expect(remote).toBeChecked()
  })
})
