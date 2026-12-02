import {
  IconBrain,
  IconFolder,
  IconMessageCircle,
  IconPlus,
  IconRefresh,
  IconRobot,
  IconSearch,
} from "@tabler/icons-react"
import { useQueries, useQuery } from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import { useMemo, useState } from "react"
import { useTranslation } from "react-i18next"

import { getAgents } from "@/api/agents"
import { getSessions } from "@/api/sessions"
import { PageHeader } from "@/components/page-header"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import { usePicoChat } from "@/hooks/use-pico-chat"
import { cn } from "@/lib/utils"

export function AgentsPage() {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const { newChat, switchSession } = usePicoChat()
  const [search, setSearch] = useState("")
  const agentsQuery = useQuery({
    queryKey: ["agents"],
    queryFn: getAgents,
    staleTime: 60_000,
  })
  const agents = useMemo(
    () => agentsQuery.data?.agents ?? [],
    [agentsQuery.data],
  )
  const sessionQueries = useQueries({
    queries: agents.map((agent) => ({
      queryKey: ["agents", agent.id, "sessions"],
      queryFn: () => getSessions(0, 3, agent.id),
      staleTime: 30_000,
    })),
  })
  const sessionsByAgent = useMemo(
    () =>
      Object.fromEntries(
        agents.map((agent, index) => [
          agent.id,
          sessionQueries[index]?.data ?? [],
        ]),
      ),
    [agents, sessionQueries],
  )
  const filteredAgents = agents.filter((agent) => {
    const query = search.trim().toLowerCase()
    if (!query) return true
    return [agent.name, agent.id, agent.model, agent.workspace].some((value) =>
      value?.toLowerCase().includes(query),
    )
  })

  const openAgentChat = async (agentId: string) => {
    await newChat(agentId, true)
    await navigate({ to: "/agents/$agentId", params: { agentId } })
  }

  const openAgentSession = async (agentId: string, sessionId: string) => {
    await switchSession(sessionId, agentId)
    await navigate({ to: "/agents/$agentId", params: { agentId } })
  }

  return (
    <div className="bg-background flex h-full flex-col">
      <PageHeader title={t("navigation.agents", "Agents")}>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={agentsQuery.isFetching}
          onClick={() => {
            void agentsQuery.refetch()
            sessionQueries.forEach((query) => void query.refetch())
          }}
        >
          <IconRefresh
            className={cn("size-4", agentsQuery.isFetching && "animate-spin")}
          />
          {t("pages.agents.refresh", "Refresh")}
        </Button>
      </PageHeader>

      <div className="flex-1 overflow-auto px-6 py-6 pb-20">
        <div className="animate-in fade-in mx-auto w-full max-w-6xl space-y-6 pt-2 duration-300">
          <div className="max-w-2xl space-y-2">
            <h1 className="text-foreground/90 text-2xl font-semibold tracking-tight">
              {t("pages.agents.title", "Agents")}
            </h1>
            <p className="text-muted-foreground/80 text-[14px] leading-relaxed">
              {t(
                "pages.agents.description",
                "Choose a configured agent and start a dedicated conversation with its own model, workspace, and history.",
              )}
            </p>
          </div>

          {agentsQuery.isError ? (
            <Card className="shadow-none">
              <CardContent className="flex flex-col items-center gap-4 py-14 text-center">
                <p className="text-destructive font-medium">
                  {t("pages.agents.load_error", "Failed to load agents.")}
                </p>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => void agentsQuery.refetch()}
                >
                  {t("pages.agents.retry", "Retry")}
                </Button>
              </CardContent>
            </Card>
          ) : agentsQuery.isLoading ? (
            <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
              {[1, 2, 3].map((item) => (
                <Skeleton key={item} className="h-64 rounded-2xl" />
              ))}
            </div>
          ) : (
            <>
              {!agentsQuery.data?.configured && (
                <div className="border-border/50 bg-muted/30 flex flex-col gap-3 rounded-2xl border px-4 py-3 text-[13px] sm:flex-row sm:items-center sm:justify-between">
                  <p className="text-muted-foreground">
                    {t(
                      "pages.agents.implicit_hint",
                      "PicoClaw is using the implicit main agent. Add agents.list to configure more agents.",
                    )}
                  </p>
                  <Button asChild variant="outline" size="sm">
                    <Link to="/config/raw">
                      {t("pages.agents.open_config", "Open raw config")}
                    </Link>
                  </Button>
                </div>
              )}

              <div className="relative max-w-md">
                <IconSearch className="text-muted-foreground pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2" />
                <input
                  type="search"
                  value={search}
                  onChange={(event) => setSearch(event.target.value)}
                  placeholder={t("pages.agents.search", "Search agents...")}
                  aria-label={t("pages.agents.search", "Search agents...")}
                  className="bg-background border-border focus-visible:ring-ring h-10 w-full rounded-xl border pr-3 pl-9 text-sm outline-none focus-visible:ring-2"
                />
              </div>

              {filteredAgents.length === 0 ? (
                <Card className="shadow-none">
                  <CardContent className="py-12 text-center">
                    <p className="text-muted-foreground text-sm">
                      {t("pages.agents.empty", "No agents match your search.")}
                    </p>
                  </CardContent>
                </Card>
              ) : (
                <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
                  {filteredAgents.map((agent) => {
                    const sessions = sessionsByAgent[agent.id] ?? []
                    return (
                      <Card
                        key={agent.id}
                        className="hover:border-primary/40 shadow-none transition-colors"
                      >
                        <CardContent className="flex h-full flex-col gap-5 py-5">
                          <div className="flex items-start gap-3">
                            <div className="bg-primary/10 text-primary flex size-11 shrink-0 items-center justify-center rounded-2xl">
                              <IconRobot className="size-5" />
                            </div>
                            <div className="min-w-0 flex-1 space-y-1">
                              <div className="flex flex-wrap items-center gap-2">
                                <h2 className="min-w-0 truncate text-base font-semibold">
                                  {agent.name || agent.id}
                                </h2>
                                {agent.default && (
                                  <Badge variant="secondary">
                                    {t("pages.agents.default", "Default")}
                                  </Badge>
                                )}
                                {agent.implicit && (
                                  <Badge variant="outline">
                                    {t("pages.agents.implicit", "Implicit")}
                                  </Badge>
                                )}
                              </div>
                              <p className="text-muted-foreground truncate font-mono text-xs">
                                {agent.id}
                              </p>
                            </div>
                          </div>

                          <div className="space-y-2 text-xs">
                            <div className="flex items-center gap-2">
                              <IconBrain className="text-muted-foreground size-4 shrink-0" />
                              <span className="text-muted-foreground shrink-0">
                                {t("pages.agents.model", "Model")}
                              </span>
                              <span className="min-w-0 truncate">
                                {agent.model ||
                                  t("pages.agents.not_set", "Not set")}
                              </span>
                            </div>
                            <div className="flex items-center gap-2">
                              <IconFolder className="text-muted-foreground size-4 shrink-0" />
                              <span className="text-muted-foreground shrink-0">
                                {t("pages.agents.workspace", "Workspace")}
                              </span>
                              <span
                                className="min-w-0 truncate"
                                title={agent.workspace}
                              >
                                {agent.workspace}
                              </span>
                            </div>
                          </div>

                          {sessions.length > 0 && (
                            <div className="space-y-1">
                              <p className="text-muted-foreground text-[11px] font-semibold tracking-wide uppercase">
                                {t(
                                  "pages.agents.recent",
                                  "Recent conversations",
                                )}
                              </p>
                              {sessions.map((session) => (
                                <button
                                  key={session.id}
                                  type="button"
                                  onClick={() =>
                                    void openAgentSession(agent.id, session.id)
                                  }
                                  className="hover:bg-muted/60 flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left text-xs"
                                >
                                  <IconMessageCircle className="text-muted-foreground size-3.5 shrink-0" />
                                  <span className="min-w-0 flex-1 truncate">
                                    {session.title || t("chat.newChat")}
                                  </span>
                                </button>
                              ))}
                            </div>
                          )}

                          <Button
                            type="button"
                            size="sm"
                            className="mt-auto w-full gap-2"
                            onClick={() => void openAgentChat(agent.id)}
                          >
                            <IconPlus className="size-4" />
                            {t("pages.agents.start_chat", "Start chat")}
                          </Button>
                        </CardContent>
                      </Card>
                    )
                  })}
                </div>
              )}
            </>
          )}
        </div>
      </div>
    </div>
  )
}
