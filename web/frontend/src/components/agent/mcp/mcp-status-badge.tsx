import { IconCircleFilled, IconLoader2 } from "@tabler/icons-react"
import { useTranslation } from "react-i18next"

import type { MCPConnectionStatus } from "@/api/mcp"
import { Badge } from "@/components/ui/badge"
import { cn } from "@/lib/utils"

const statusClasses: Record<MCPConnectionStatus, string> = {
  connected:
    "border-emerald-500/20 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400",
  error: "border-destructive/20 bg-destructive/10 text-destructive",
  disconnected:
    "border-border bg-muted/60 text-muted-foreground dark:bg-muted/40",
  connecting: "border-pc-yellow/30 bg-pc-yellow/10 text-brand",
  idle: "border-border bg-surface text-muted-foreground",
  disabled: "border-border bg-muted/40 text-muted-foreground",
}

export function MCPStatusBadge({ status }: { status: MCPConnectionStatus }) {
  const { t } = useTranslation()
  return (
    <Badge
      variant="outline"
      className={cn("tracking-wide uppercase", statusClasses[status])}
    >
      {status === "connecting" ? (
        <IconLoader2 className="animate-spin" />
      ) : (
        <IconCircleFilled />
      )}
      {t(`pages.agent.mcp.status.${status}`, status)}
    </Badge>
  )
}
