import { useTranslation } from "react-i18next"

import type { ToolSupportItem } from "@/api/tools"
import { cn } from "@/lib/utils"

interface ToolStatusBadgeProps {
  status: ToolSupportItem["status"]
}

export function ToolStatusBadge({ status }: ToolStatusBadgeProps) {
  const { t } = useTranslation()

  return (
    <span
      className={cn(
        "border-border font-label inline-flex shrink-0 items-center rounded-md border px-2 py-0.5 text-[10px] font-medium tracking-wide uppercase",
        status === "enabled" &&
          "bg-emerald-500/10 text-emerald-700 dark:text-emerald-400",
        status === "blocked" && "bg-pc-yellow/10 text-brand",
        status === "disabled" &&
          "bg-muted text-muted-foreground/80 dark:bg-muted-foreground/20 dark:text-muted-foreground",
      )}
    >
      {t(`pages.agent.tools.status.${status}`, status)}
    </span>
  )
}
