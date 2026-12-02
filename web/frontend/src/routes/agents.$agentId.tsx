import { useQuery } from "@tanstack/react-query"
import { Link, createFileRoute } from "@tanstack/react-router"
import { useTranslation } from "react-i18next"

import { getAgents } from "@/api/agents"
import { ChatPage } from "@/components/chat/chat-page"
import { PageHeader } from "@/components/page-header"
import { Button } from "@/components/ui/button"
import { Card, CardContent } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"

export const Route = createFileRoute("/agents/$agentId")({
  component: AgentChatPage,
})

function AgentChatPage() {
  const { agentId } = Route.useParams()
  const { t } = useTranslation()
  const agentsQuery = useQuery({
    queryKey: ["agents"],
    queryFn: getAgents,
    staleTime: 60_000,
  })
  const agent = agentsQuery.data?.agents.find((item) => item.id === agentId)

  if (agentsQuery.isLoading) {
    return (
      <div className="bg-background flex h-full flex-col">
        <PageHeader title={t("navigation.agents", "Agents")} />
        <div className="flex-1 p-6">
          <Skeleton className="h-72 rounded-2xl" />
        </div>
      </div>
    )
  }

  if (agentsQuery.isError || !agent) {
    return (
      <div className="bg-background flex h-full flex-col">
        <PageHeader title={t("navigation.agents", "Agents")} />
        <div className="flex flex-1 items-center justify-center p-6">
          <Card className="w-full max-w-md shadow-none">
            <CardContent className="flex flex-col items-center gap-4 py-10 text-center">
              <p className="text-destructive font-medium">
                {agentsQuery.isError
                  ? t("pages.agents.load_error", "Failed to load agents.")
                  : t("pages.agents.not_found", "Agent not found.")}
              </p>
              <Button asChild variant="outline" size="sm">
                <Link to="/agents">
                  {t("pages.agents.back", "Back to agents")}
                </Link>
              </Button>
            </CardContent>
          </Card>
        </div>
      </div>
    )
  }

  return <ChatPage agentId={agent.id} />
}
