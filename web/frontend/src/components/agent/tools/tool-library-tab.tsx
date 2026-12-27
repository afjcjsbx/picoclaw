import { IconSearch, IconSettings } from "@tabler/icons-react"
import { useTranslation } from "react-i18next"

import type { ToolSupportItem } from "@/api/tools"
import { Button } from "@/components/ui/button"
import { Card, CardContent } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { cn } from "@/lib/utils"

import { ToolStatusBadge } from "./tool-status-badge"
import type { GroupedTools, ToolStatusFilter } from "./types"

interface ToolLibraryTabProps {
  allTools: ToolSupportItem[]
  groupedTools: GroupedTools
  totalFilteredCount: number
  searchQuery: string
  statusFilter: ToolStatusFilter
  isLoading: boolean
  hasError: boolean
  pendingSelfWriteName: string | null
  pendingToolName: string | null
  onSearchQueryChange: (value: string) => void
  onStatusFilterChange: (value: ToolStatusFilter) => void
  onOpenWebSearchSettings: () => void
  onToggleSelfWrite: (name: string, write: boolean) => void
  onToggleTool: (name: string, enabled: boolean) => void
}

export function ToolLibraryTab({
  allTools,
  groupedTools,
  totalFilteredCount,
  searchQuery,
  statusFilter,
  isLoading,
  hasError,
  pendingSelfWriteName,
  pendingToolName,
  onSearchQueryChange,
  onStatusFilterChange,
  onOpenWebSearchSettings,
  onToggleSelfWrite,
  onToggleTool,
}: ToolLibraryTabProps) {
  const { t } = useTranslation()

  return (
    <div className="animate-in fade-in slide-in-from-bottom-2 space-y-12 duration-500">
      <div className="flex flex-col gap-6 pt-2 sm:flex-row sm:items-end sm:justify-between">
        <div className="hidden max-w-sm space-y-2 md:block">
          <h1 className="text-foreground/90 text-2xl font-medium tracking-tight">
            {t("pages.agent.tools.library_title", "Tool Library")}
          </h1>
          <p className="text-muted-foreground/80 text-[14px] leading-relaxed">
            {t(
              "pages.agent.tools.library_description",
              "Browse and manage the toolset available to your AI agents.",
            )}
          </p>
        </div>

        <div className="flex w-full flex-col gap-3 sm:flex-row sm:items-center md:w-auto">
          <div className="group relative flex-1 md:w-80">
            <IconSearch className="text-muted-foreground/60 group-focus-within:text-foreground/80 absolute top-1/2 left-3.5 size-4 -translate-y-1/2 transition-colors" />
            <Input
              type="text"
              placeholder={t(
                "pages.agent.tools.search_placeholder",
                "Search tools...",
              )}
              className="bg-surface focus-visible:bg-background h-10 w-full rounded-lg pl-10"
              value={searchQuery}
              onChange={(event) => onSearchQueryChange(event.target.value)}
            />
          </div>

          <Select
            value={statusFilter}
            onValueChange={(value) =>
              onStatusFilterChange(value as ToolStatusFilter)
            }
          >
            <SelectTrigger className="bg-surface h-10 w-full rounded-lg sm:w-36">
              <SelectValue
                placeholder={t("pages.agent.tools.filter.all", "All Status")}
              />
            </SelectTrigger>
            <SelectContent className="border-border rounded-lg">
              <SelectItem value="all">
                {t("pages.agent.tools.filter.all", "All Status")}
              </SelectItem>
              <SelectItem value="enabled">
                {t("pages.agent.tools.filter.enabled", "Enabled")}
              </SelectItem>
              <SelectItem value="disabled">
                {t("pages.agent.tools.filter.disabled", "Disabled")}
              </SelectItem>
              <SelectItem value="blocked">
                {t("pages.agent.tools.filter.blocked", "Blocked")}
              </SelectItem>
            </SelectContent>
          </Select>
        </div>
      </div>

      {hasError ? (
        <div className="py-20 text-center">
          <p className="text-destructive font-medium">
            {t("pages.agent.load_error", "Failed to load tools")}
          </p>
        </div>
      ) : isLoading ? (
        <LibraryLoadingState />
      ) : totalFilteredCount === 0 ? (
        <LibraryEmptyState allToolsCount={allTools.length} />
      ) : (
        <div className="space-y-12">
          {groupedTools.map(([category, items]) => (
            <section key={category} className="space-y-6">
              <div className="flex items-center">
                <h3 className="font-display text-foreground text-xl font-medium tracking-[-0.02em] capitalize">
                  {t(`pages.agent.tools.categories.${category}`, category)}
                </h3>
              </div>
              <div className="grid gap-5 lg:grid-cols-2">
                {items.map((tool) => (
                  <ToolCard
                    key={tool.name}
                    tool={tool}
                    isPending={pendingToolName === tool.name}
                    isSelfWritePending={pendingSelfWriteName === tool.name}
                    onOpenWebSearchSettings={onOpenWebSearchSettings}
                    onToggleSelfWrite={onToggleSelfWrite}
                    onToggleTool={onToggleTool}
                  />
                ))}
              </div>
            </section>
          ))}
        </div>
      )}
    </div>
  )
}

function ToolCard({
  tool,
  isPending,
  isSelfWritePending,
  onOpenWebSearchSettings,
  onToggleSelfWrite,
  onToggleTool,
}: {
  tool: ToolSupportItem
  isPending: boolean
  isSelfWritePending: boolean
  onOpenWebSearchSettings: () => void
  onToggleSelfWrite: (name: string, write: boolean) => void
  onToggleTool: (name: string, enabled: boolean) => void
}) {
  const { t } = useTranslation()
  const reasonText = tool.reason_code
    ? t(`pages.agent.tools.reasons.${tool.reason_code}`)
    : ""
  const isEnabled = tool.status === "enabled"
  const isToggledOn = tool.status !== "disabled"
  const isDisabled = tool.status === "disabled"
  const isBlocked = tool.status === "blocked"
  const isWebSearchTool = tool.name === "web_search"

  return (
    <Card
      className={cn(
        "group bg-card border-border flex flex-col transition-colors",
        isBlocked
          ? "border-l-pc-yellow bg-surface border-l-[3px]"
          : "hover:border-border-strong",
        isDisabled && "opacity-[0.80] hover:opacity-100",
      )}
    >
      <CardContent className="flex h-full flex-col px-5 py-1">
        <div className="mb-0.5 flex items-start justify-between gap-4">
          <div className="flex min-w-0 flex-1 items-center gap-3">
            <h4 className="text-foreground/90 min-w-0 font-mono text-sm font-medium tracking-tight break-all">
              {tool.name}
            </h4>
            <ToolStatusBadge status={tool.status} />
          </div>
          <div className="flex h-8 shrink-0 items-center gap-2">
            {isWebSearchTool && (
              <Button
                type="button"
                variant="ghost"
                size="icon"
                onClick={onOpenWebSearchSettings}
                className="text-muted-foreground hover:text-foreground hover:bg-muted/60 size-8 rounded-lg"
                aria-label={t(
                  "pages.agent.tools.web_search.open_settings",
                  "Open Settings",
                )}
              >
                <IconSettings className="size-4" />
              </Button>
            )}
            {tool.read_only ? (
              <span className="border-border bg-surface text-muted-foreground font-label rounded-md border px-2.5 py-1 text-[10px] font-medium tracking-wide uppercase">
                {t("pages.agent.tools.automatic", "Automatic")}
              </span>
            ) : (
              <Switch
                checked={isToggledOn}
                disabled={isPending || isSelfWritePending}
                onCheckedChange={(checked) => onToggleTool(tool.name, checked)}
                className={cn(
                  "shrink-0",
                  isEnabled && "ring-pc-orange/20 ring-1",
                )}
              />
            )}
          </div>
        </div>

        <p className="text-muted-foreground/80 flex-1 text-[14px] leading-relaxed">
          {tool.description}
        </p>

        {tool.name === "self" && (
          <div className="border-border mt-4 flex items-start justify-between gap-4 border-t pt-4">
            <div className="min-w-0 space-y-1">
              <p className="text-foreground/90 text-sm font-medium">
                {t("pages.agent.tools.self_write.label", "Allow model changes")}
              </p>
              <p className="text-muted-foreground/80 text-[13px] leading-relaxed">
                {t(
                  "pages.agent.tools.self_write.hint",
                  "Let the model switch this session to another configured model.",
                )}
              </p>
            </div>
            <Switch
              checked={tool.write_enabled === true}
              disabled={isPending || isSelfWritePending}
              onCheckedChange={(checked) =>
                onToggleSelfWrite(tool.name, checked)
              }
              aria-label={t(
                "pages.agent.tools.self_write.label",
                "Allow model changes",
              )}
            />
          </div>
        )}

        {reasonText && (
          <div className="border-border mt-4 border-t pt-4">
            <div className="border-border bg-background text-muted-foreground border-l-pc-yellow rounded-lg border border-l-[3px] px-3 py-2 text-[13px] font-medium">
              {reasonText}
            </div>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

function LibraryLoadingState() {
  return (
    <div className="space-y-12">
      {[1, 2].map((groupIndex) => (
        <div key={groupIndex} className="space-y-6">
          <Skeleton className="h-6 w-32 rounded-md" />
          <div className="grid gap-5 lg:grid-cols-2">
            {[1, 2].map((itemIndex) => (
              <Skeleton key={itemIndex} className="h-36 rounded-lg" />
            ))}
          </div>
        </div>
      ))}
    </div>
  )
}

function LibraryEmptyState({ allToolsCount }: { allToolsCount: number }) {
  const { t } = useTranslation()

  return (
    <div className="flex flex-col items-center justify-center py-32 text-center">
      <div className="border-border bg-surface mb-6 rounded-lg border p-6">
        <IconSearch className="text-muted-foreground/60 size-10" />
      </div>
      <h3 className="font-display text-foreground mb-2 text-2xl font-medium tracking-[-0.02em]">
        {allToolsCount === 0
          ? t("pages.agent.tools.empty", "No tools found")
          : t("pages.agent.tools.no_results", "No matching tools")}
      </h3>
      {allToolsCount !== 0 && (
        <p className="text-muted-foreground text-sm">
          Try adjusting your search criteria or status filters.
        </p>
      )}
    </div>
  )
}
