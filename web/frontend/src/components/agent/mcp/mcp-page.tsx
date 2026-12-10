import {
  IconAlertTriangle,
  IconChevronDown,
  IconLoader2,
  IconPencil,
  IconPlugConnected,
  IconPlus,
  IconRefresh,
  IconSearch,
  IconServer,
  IconTerminal2,
  IconTool,
  IconTrash,
} from "@tabler/icons-react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useDeferredValue, useMemo, useState } from "react"
import { useTranslation } from "react-i18next"
import { toast } from "sonner"

import { getAppConfig } from "@/api/channels"
import type { MCPConnectionStatus, MCPServer, MCPTool } from "@/api/mcp"
import {
  getMCPDashboard,
  reconnectMCPServer,
  removeMCPServer,
  updateMCPServer,
  updateMCPServerSettings,
} from "@/api/mcp"
import { PageHeader } from "@/components/page-header"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader } from "@/components/ui/card"
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/collapsible"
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

import { MCPCatalogTab } from "./mcp-catalog-tab"
import {
  type MCPServerForm,
  buildMCPConfigForm,
  buildMCPServerPatch,
} from "./mcp-form"
import { MCPServerDialog } from "./mcp-server-dialog"
import { MCPSettingsTab } from "./mcp-settings-tab"
import { MCPStatusBadge } from "./mcp-status-badge"
import { type MCPPageTab, MCPTabs } from "./mcp-tabs"

type StatusFilter = "all" | MCPConnectionStatus

export function MCPPage() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [search, setSearch] = useState("")
  const deferredSearch = useDeferredValue(search)
  const [statusFilter, setStatusFilter] = useState<StatusFilter>("all")
  const [editingServer, setEditingServer] = useState<MCPServer | null>(null)
  const [deletingServer, setDeletingServer] = useState<MCPServer | null>(null)
  const [addingServer, setAddingServer] = useState(false)
  const [reconnectingAll, setReconnectingAll] = useState(false)
  const [activeTab, setActiveTab] = useState<MCPPageTab>("servers")
  const query = useQuery({
    queryKey: ["agents", "mcp"],
    queryFn: getMCPDashboard,
    refetchInterval: 3000,
    refetchOnWindowFocus: true,
  })
  const configQuery = useQuery({
    queryKey: ["config"],
    queryFn: getAppConfig,
  })
  const mcpConfig = useMemo(
    () => buildMCPConfigForm(configQuery.data),
    [configQuery.data],
  )
  const configReady = configQuery.isSuccess

  const refreshAfterMutation = () => {
    void queryClient.invalidateQueries({ queryKey: ["agents", "mcp"] })
    void queryClient.invalidateQueries({ queryKey: ["config"] })
  }
  const saveServerMutation = useMutation({
    mutationFn: ({
      name,
      form,
    }: {
      mode: "add" | "edit"
      name: string
      form: MCPServerForm
    }) =>
      updateMCPServer(
        name,
        buildMCPServerPatch(name, form, mcpConfig.servers[name]),
      ),
    onSuccess: (_data, variables) => {
      setEditingServer(null)
      setAddingServer(false)
      refreshAfterMutation()
      toast.success(
        variables.mode === "add"
          ? t("pages.agent.mcp.create_success")
          : t("pages.agent.mcp.save_success"),
      )
    },
    onError: (error) =>
      toast.error(
        error instanceof Error
          ? error.message
          : t("pages.agent.mcp.mutation_error"),
      ),
  })
  const removeMutation = useMutation({
    mutationFn: (name: string) => removeMCPServer(name),
    onSuccess: () => {
      setDeletingServer(null)
      refreshAfterMutation()
      toast.success(t("pages.agent.mcp.remove_success"))
    },
    onError: () => toast.error(t("pages.agent.mcp.mutation_error")),
  })
  const settingsMutation = useMutation({
    mutationFn: ({
      name,
      settings,
    }: {
      name: string
      settings: { enabled?: boolean; deferred?: boolean | null }
    }) => updateMCPServerSettings(name, settings),
    onSuccess: () => {
      refreshAfterMutation()
      toast.success(t("pages.agent.mcp.settings_success"))
    },
    onError: () => toast.error(t("pages.agent.mcp.mutation_error")),
  })
  const reconnectMutation = useMutation({
    mutationFn: (name: string) => reconnectMCPServer(name),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["agents", "mcp"] })
      toast.success(
        t("pages.agent.mcp.reconnect_success", "MCP server reconnected."),
      )
    },
    onError: (error) =>
      toast.error(
        error instanceof Error
          ? error.message
          : t(
              "pages.agent.mcp.reconnect_error",
              "Could not reconnect the MCP server.",
            ),
      ),
  })

  const servers = useMemo(() => {
    const needle = deferredSearch.trim().toLowerCase()
    return (query.data?.servers ?? []).filter((server) => {
      if (statusFilter !== "all" && server.status !== statusFilter) return false
      if (!needle) return true
      return [
        server.name,
        server.command ?? "",
        server.transport,
        ...server.tools.flatMap((tool) => [tool.name, tool.description ?? ""]),
      ].some((value) => value.toLowerCase().includes(needle))
    })
  }, [deferredSearch, query.data?.servers, statusFilter])

  // An idle lazy server has its tools registered and starts on the next call,
  // so it counts as available, like the tools it contributes below.
  const connectedCount =
    query.data?.servers.filter(
      (server) => server.status === "connected" || server.status === "idle",
    ).length ?? 0
  const toolCount =
    query.data?.servers.reduce(
      (total, server) => total + server.tool_count,
      0,
    ) ?? 0

  const installedNames = useMemo(
    () => new Set((query.data?.servers ?? []).map((server) => server.name)),
    [query.data?.servers],
  )

  const reconnectAll = async () => {
    const enabled = (query.data?.servers ?? []).filter(
      (server) => server.configured_enabled,
    )
    // An idle lazy server would be started just to be "reconnected".
    const names = enabled
      .filter((server) => server.status !== "idle")
      .map((server) => server.name)
    if (names.length === 0) {
      if (enabled.length > 0) {
        toast.info(
          t(
            "pages.agent.mcp.reconnect_all_idle",
            "All enabled MCP servers are idle; they start on the next tool call.",
          ),
        )
      }
      return
    }

    setReconnectingAll(true)
    try {
      for (const name of names) {
        await reconnectMCPServer(name)
      }
      void queryClient.invalidateQueries({ queryKey: ["agents", "mcp"] })
      toast.success(
        t(
          "pages.agent.mcp.reconnect_all_success",
          "MCP servers reconnected.",
        ),
      )
    } catch (error) {
      toast.error(
        error instanceof Error
          ? error.message
          : t(
              "pages.agent.mcp.reconnect_error",
              "Could not reconnect the MCP server.",
            ),
      )
    } finally {
      setReconnectingAll(false)
    }
  }

  return (
    <div className="bg-background flex h-full flex-col">
      <PageHeader title={t("navigation.mcp", "MCP")}>
        {activeTab === "servers" && (
          <>
            <Button
              type="button"
              size="sm"
              disabled={saveServerMutation.isPending || !configReady}
              onClick={() => setAddingServer(true)}
            >
              <IconPlus className="size-4" />
              {t("pages.agent.mcp.add", "Add server")}
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={
                reconnectingAll ||
                reconnectMutation.isPending ||
                query.isFetching ||
                query.data?.enabled === false ||
                query.data?.runtime_available !== true
              }
              onClick={() => void reconnectAll()}
            >
              {reconnectingAll ? (
                <IconLoader2 className="size-4 animate-spin" />
              ) : (
                <IconPlugConnected className="size-4" />
              )}
              {t("pages.agent.mcp.reconnect_all", "Reconnect all")}
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={query.isFetching || reconnectingAll}
              onClick={() => void query.refetch()}
            >
              <IconRefresh
                className={cn("size-4", query.isFetching && "animate-spin")}
              />
              {t("pages.agent.mcp.refresh", "Refresh")}
            </Button>
          </>
        )}
      </PageHeader>

      <MCPTabs activeTab={activeTab} onChange={setActiveTab} />

      {activeTab === "catalog" ? (
        <MCPCatalogTab
          installedNames={installedNames}
          onInstalled={refreshAfterMutation}
        />
      ) : activeTab === "settings" ? (
        <MCPSettingsTab />
      ) : (
        <div className="flex-1 overflow-auto px-6 py-6 pb-20">
          <div className="animate-in fade-in mx-auto w-full max-w-6xl space-y-6 pt-2 duration-300 md:duration-500">
            <div className="flex flex-col gap-5 md:flex-row md:items-end md:justify-between">
              <div className="hidden max-w-sm space-y-2 md:block">
                <h1 className="text-foreground/90 text-2xl font-semibold tracking-tight">
                  {t("pages.agent.mcp.title", "MCP Servers")}
                </h1>
                <p className="text-muted-foreground/80 text-[14px] leading-relaxed">
                  {t(
                    "pages.agent.mcp.description",
                    "Monitor configured Model Context Protocol servers and inspect their exposed tools.",
                  )}
                </p>
              </div>
              <div className="flex w-full flex-col gap-3 sm:flex-row sm:items-center md:w-auto">
                <div className="group relative flex-1 md:w-80">
                  <IconSearch className="text-muted-foreground/60 group-focus-within:text-foreground/80 absolute top-1/2 left-3.5 size-4 -translate-y-1/2 transition-colors" />
                  <Input
                    value={search}
                    onChange={(event) => setSearch(event.target.value)}
                    placeholder={t(
                      "pages.agent.mcp.search_placeholder",
                      "Search servers or tools...",
                    )}
                    className="bg-muted/40 hover:bg-muted/60 focus-visible:bg-background focus-visible:border-border/80 focus-visible:ring-foreground/5 h-11 w-full rounded-xl border-transparent pl-10 shadow-none transition-all duration-300"
                  />
                </div>
                <Select
                  value={statusFilter}
                  onValueChange={(value) =>
                    setStatusFilter(value as StatusFilter)
                  }
                >
                  <SelectTrigger className="bg-muted/40 hover:bg-muted/60 focus:ring-foreground/5 focus:border-border/80 h-11 w-full rounded-xl border-transparent shadow-none transition-all duration-300 sm:w-40">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent className="border-border/40 rounded-xl shadow-lg">
                    {(
                      [
                        "all",
                        "connected",
                        "connecting",
                        "idle",
                        "error",
                        "disconnected",
                        "disabled",
                      ] as const
                    ).map((status) => (
                      <SelectItem key={status} value={status}>
                        {t(`pages.agent.mcp.status.${status}`, status)}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            </div>

            {query.data &&
              (!query.data.enabled || !query.data.runtime_available) && (
                <RuntimeNotice
                  enabled={query.data.enabled}
                  onOpenSettings={() => setActiveTab("settings")}
                />
              )}

            <div className="grid gap-4 sm:grid-cols-3">
              <SummaryCard
                icon={IconServer}
                label={t(
                  "pages.agent.mcp.summary.servers",
                  "Configured servers",
                )}
                value={query.data?.servers.length ?? 0}
              />
              <SummaryCard
                icon={IconPlugConnected}
                label={t("pages.agent.mcp.summary.connected", "Connected")}
                value={connectedCount}
              />
              <SummaryCard
                icon={IconTool}
                label={t("pages.agent.mcp.summary.tools", "Discovered tools")}
                value={toolCount}
              />
            </div>

            {query.isLoading ? (
              <LoadingState />
            ) : query.error ? (
              <div className="border-destructive/20 bg-destructive/5 text-destructive rounded-2xl border p-8 text-center text-sm">
                {t("pages.agent.mcp.load_error", "Failed to load MCP status.")}
              </div>
            ) : servers.length === 0 ? (
              <div className="border-border/40 flex flex-col items-center justify-center rounded-2xl border border-dashed px-6 py-16 text-center">
                <div className="bg-muted/30 ring-border/10 mb-6 rounded-full p-6 shadow-xs ring-1">
                  <IconServer className="text-muted-foreground/60 size-8" />
                </div>
                <h3 className="text-foreground/80 mb-2 text-xl font-semibold tracking-tight">
                  {t("pages.agent.mcp.empty", "No MCP servers found")}
                </h3>
                <p className="text-muted-foreground max-w-sm text-sm leading-relaxed">
                  {t(
                    "pages.agent.mcp.empty_hint",
                    "Add an MCP server from the Servers tab to see it here.",
                  )}
                </p>
              </div>
            ) : (
              <div className="space-y-4">
                {servers.map((server) => {
                  const configured = mcpConfig.servers[server.name]
                  const deferredMode =
                    configured?.deferred === true
                      ? "deferred"
                      : configured?.deferred === false
                        ? "eager"
                        : "inherit"
                  return (
                    <ServerCard
                      key={server.name}
                      server={server}
                      deferredMode={deferredMode}
                      actionsDisabled={
                        !configReady ||
                        saveServerMutation.isPending ||
                        removeMutation.isPending ||
                        settingsMutation.isPending ||
                        reconnectMutation.isPending ||
                        reconnectingAll
                      }
                      reconnectDisabled={
                        query.data?.enabled === false ||
                        query.data?.runtime_available !== true
                      }
                      reconnecting={
                        reconnectMutation.isPending &&
                        reconnectMutation.variables === server.name
                      }
                      onReconnect={(target) =>
                        reconnectMutation.mutate(target.name)
                      }
                      onEdit={setEditingServer}
                      onRemove={setDeletingServer}
                      onUpdateSettings={(settings) =>
                        settingsMutation.mutate({
                          name: server.name,
                          settings,
                        })
                      }
                    />
                  )
                })}
              </div>
            )}
          </div>
        </div>
      )}

      {editingServer && (
        <MCPServerDialog
          key={editingServer.name}
          mode="edit"
          server={
            mcpConfig.servers[editingServer.name] ??
            dashboardServerToForm(editingServer)
          }
          saving={saveServerMutation.isPending}
          onClose={() => setEditingServer(null)}
          onSave={(form) =>
            saveServerMutation.mutate({
              mode: "edit",
              name: editingServer.name,
              form,
            })
          }
        />
      )}
      {addingServer && (
        <MCPServerDialog
          mode="add"
          existingNames={query.data?.servers.map((server) => server.name) ?? []}
          saving={saveServerMutation.isPending}
          onClose={() => setAddingServer(false)}
          onSave={(form) =>
            saveServerMutation.mutate({
              mode: "add",
              name: form.name,
              form,
            })
          }
        />
      )}
      {deletingServer && (
        <RemoveMCPServerDialog
          server={deletingServer}
          removing={removeMutation.isPending}
          onClose={() => setDeletingServer(null)}
          onRemove={() => removeMutation.mutate(deletingServer.name)}
        />
      )}
    </div>
  )
}

function RuntimeNotice({
  enabled,
  onOpenSettings,
}: {
  enabled: boolean
  onOpenSettings: () => void
}) {
  const { t } = useTranslation()
  return (
    <div className="flex items-start gap-3 rounded-2xl border border-amber-500/20 bg-amber-500/5 p-4 text-sm">
      <IconAlertTriangle className="mt-0.5 size-5 shrink-0 text-amber-600 dark:text-amber-400" />
      <div className="space-y-1">
        <p className="font-medium">
          {!enabled
            ? t(
                "pages.agent.mcp.integration_disabled",
                "MCP integration is disabled",
              )
            : t(
                "pages.agent.mcp.runtime_unavailable",
                "Gateway runtime is unavailable",
              )}
        </p>
        <p className="text-muted-foreground">
          {!enabled
            ? t(
                "pages.agent.mcp.integration_disabled_hint",
                "Enable MCP in MCP Settings, then restart or reload the gateway.",
              )
            : t(
                "pages.agent.mcp.runtime_unavailable_hint",
                "Configured servers are shown, but live connection and tool data are unavailable.",
              )}
          {!enabled && (
            <>
              {" "}
              <button
                type="button"
                onClick={onOpenSettings}
                className="text-primary underline underline-offset-4"
              >
                {t("pages.agent.mcp.open_settings", "Open Settings")}
              </button>
            </>
          )}
        </p>
      </div>
    </div>
  )
}

function SummaryCard({
  icon: Icon,
  label,
  value,
}: {
  icon: typeof IconServer
  label: string
  value: number
}) {
  return (
    <Card
      size="sm"
      className="border-border/40 gap-2 shadow-none transition-all duration-300 sm:rounded-2xl"
    >
      <CardContent className="flex items-center gap-3">
        <div className="bg-muted/60 flex size-9 items-center justify-center rounded-lg">
          <Icon className="text-muted-foreground size-4" />
        </div>
        <div>
          <div className="text-xl font-semibold tabular-nums">{value}</div>
          <div className="text-muted-foreground text-xs">{label}</div>
        </div>
      </CardContent>
    </Card>
  )
}

function ServerCard({
  server,
  deferredMode,
  actionsDisabled,
  reconnecting,
  reconnectDisabled,
  onReconnect,
  onEdit,
  onRemove,
  onUpdateSettings,
}: {
  server: MCPServer
  deferredMode: "inherit" | "deferred" | "eager"
  actionsDisabled: boolean
  reconnecting: boolean
  reconnectDisabled: boolean
  onReconnect: (server: MCPServer) => void
  onEdit: (server: MCPServer) => void
  onRemove: (server: MCPServer) => void
  onUpdateSettings: (settings: {
    enabled?: boolean
    deferred?: boolean | null
  }) => void
}) {
  const { t } = useTranslation()
  return (
    <Card className="border-border/40 hover:border-border/80 gap-4 py-5 shadow-none transition-all duration-300 hover:shadow-[0_4px_20px_-4px_rgba(0,0,0,0.05)] sm:rounded-2xl dark:hover:shadow-[0_4px_20px_-4px_rgba(255,255,255,0.02)]">
      <CardHeader className="grid-cols-[1fr_auto] px-5">
        <div className="min-w-0 space-y-2">
          <div className="flex flex-wrap items-center gap-2">
            <h2 className="font-mono text-base font-semibold break-all">
              {server.name}
            </h2>
            <MCPStatusBadge status={server.status} />
            <Badge variant={server.enabled ? "secondary" : "outline"}>
              {server.enabled
                ? t("pages.agent.mcp.enabled", "Enabled")
                : t("pages.agent.mcp.disabled", "Disabled")}
            </Badge>
            <Badge
              variant="outline"
              className="text-muted-foreground uppercase"
            >
              {server.transport || "unknown"}
            </Badge>
            {server.deferred && (
              <Badge variant="secondary">
                {t("pages.agent.mcp.deferred", "Deferred")}
              </Badge>
            )}
          </div>
          <div className="text-muted-foreground flex items-center gap-2 text-xs">
            <IconTool className="size-3.5" />
            {t("pages.agent.mcp.tool_count", {
              defaultValue: "{{count}} tools",
              count: server.tool_count,
            })}
          </div>
        </div>
        <div className="flex flex-wrap items-center justify-end gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={
              actionsDisabled || reconnectDisabled || reconnecting
            }
            onClick={() => onReconnect(server)}
          >
            {reconnecting ? (
              <IconLoader2 className="size-4 animate-spin" />
            ) : (
              <IconRefresh className="size-4" />
            )}
            {t("pages.agent.mcp.reconnect", "Reconnect")}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={actionsDisabled}
            onClick={() => onEdit(server)}
          >
            <IconPencil className="size-4" />
            {t("pages.agent.mcp.edit", "Edit")}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={actionsDisabled}
            className="text-destructive hover:text-destructive"
            onClick={() => onRemove(server)}
          >
            <IconTrash className="size-4" />
            {t("pages.agent.mcp.remove", "Remove")}
          </Button>
        </div>
      </CardHeader>
      <CardContent className="space-y-4 px-5">
        <div className="bg-muted/30 flex flex-wrap items-center gap-x-5 gap-y-3 rounded-lg px-3 py-2.5">
          <label className="flex cursor-pointer items-center gap-2 text-sm">
            <Switch
              size="sm"
              checked={server.configured_enabled ?? server.enabled}
              disabled={actionsDisabled}
              onCheckedChange={(enabled) => onUpdateSettings({ enabled })}
            />
            {t("pages.agent.mcp.server_enabled", "Server enabled")}
          </label>
          <label className="flex items-center gap-2 text-sm">
            {t("pages.agent.mcp.deferred_mode_label", "Discovery mode")}
            <Select
              value={deferredMode}
              disabled={actionsDisabled}
              onValueChange={(value) =>
                onUpdateSettings({
                  deferred: value === "inherit" ? null : value === "deferred",
                })
              }
            >
              <SelectTrigger className="h-9 w-52">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="inherit">
                  {t(
                    "pages.agent.mcp.deferred_inherit",
                    "Follow global discovery mode",
                  )}
                </SelectItem>
                <SelectItem value="deferred">
                  {t("pages.agent.mcp.deferred_true", "Deferred discovery")}
                </SelectItem>
                <SelectItem value="eager">
                  {t("pages.agent.mcp.deferred_false", "Eager registration")}
                </SelectItem>
              </SelectContent>
            </Select>
          </label>
        </div>
        {server.command && (
          <div className="space-y-2">
            <div className="text-muted-foreground flex items-center gap-2 text-xs font-medium uppercase">
              <IconTerminal2 className="size-3.5" />
              {t("pages.agent.mcp.command", "Launch command")}
            </div>
            <code className="bg-muted/60 block overflow-x-auto rounded-lg px-3 py-2.5 text-xs leading-relaxed break-all whitespace-pre-wrap">
              {server.command}
            </code>
          </div>
        )}
        {server.error && (
          <div className="border-destructive/20 bg-destructive/5 text-destructive rounded-lg border p-3 text-xs leading-relaxed break-words">
            <div className="mb-1 flex items-center gap-2 font-semibold">
              <IconAlertTriangle className="size-4" />
              {t("pages.agent.mcp.error_details", "Connection error")}
            </div>
            {server.error}
          </div>
        )}
        <ToolList tools={server.tools} />
      </CardContent>
    </Card>
  )
}

function dashboardServerToForm(server: MCPServer): MCPServerForm {
  const transport =
    server.transport === "http" || server.transport === "streamable-http"
      ? "http"
      : server.transport === "sse"
        ? "sse"
        : "stdio"

  return {
    name: server.name,
    enabled: server.configured_enabled ?? server.enabled,
    deferred: null,
    type: transport,
    url: "",
    command: server.launch_command ?? server.command ?? "",
    argsText: (server.args ?? []).join("\n"),
    envText: "{}",
    envFile: "",
    inheritEnv: false,
    headersText: "{}",
  }
}

function RemoveMCPServerDialog({
  server,
  removing,
  onClose,
  onRemove,
}: {
  server: MCPServer
  removing: boolean
  onClose: () => void
  onRemove: () => void
}) {
  const { t } = useTranslation()
  return (
    <AlertDialog open onOpenChange={(open) => !open && !removing && onClose()}>
      <AlertDialogContent size="sm">
        <AlertDialogHeader>
          <AlertDialogTitle>
            {t("pages.agent.mcp.remove_title")}
          </AlertDialogTitle>
          <AlertDialogDescription>
            {t("pages.agent.mcp.remove_description", { name: server.name })}
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel onClick={onClose} disabled={removing}>
            {t("common.cancel")}
          </AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            onClick={onRemove}
            disabled={removing}
          >
            {removing && <IconLoader2 className="size-4 animate-spin" />}
            {t("pages.agent.mcp.remove", "Remove")}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

function ToolList({ tools }: { tools: MCPTool[] }) {
  const { t } = useTranslation()
  if (tools.length === 0) {
    return (
      <p className="text-muted-foreground text-sm">
        {t("pages.agent.mcp.no_tools", "No tools discovered for this server.")}
      </p>
    )
  }
  return (
    <Collapsible className="group/tools border-border/50 rounded-lg border">
      <CollapsibleTrigger className="hover:bg-muted/40 flex w-full items-center justify-between gap-4 px-4 py-3 text-left">
        <div className="flex items-center gap-2 text-sm font-medium">
          <IconTool className="text-muted-foreground size-4" />
          {t("pages.agent.mcp.tools_section", {
            defaultValue: "Tools ({{count}})",
            count: tools.length,
          })}
        </div>
        <IconChevronDown className="text-muted-foreground size-4 shrink-0 transition-transform group-data-[state=open]/tools:rotate-180" />
      </CollapsibleTrigger>
      <CollapsibleContent>
        <div className="border-border/50 space-y-2 border-t p-3">
          {tools.map((tool) => (
            <Collapsible
              key={tool.name}
              className="group/tool border-border/50 rounded-lg border"
            >
              <CollapsibleTrigger className="hover:bg-muted/40 flex w-full items-center justify-between gap-4 px-4 py-3 text-left">
                <div className="min-w-0">
                  <div className="font-mono text-sm font-medium break-all">
                    {tool.name}
                  </div>
                  {tool.description && (
                    <div className="text-muted-foreground mt-1 line-clamp-2 text-xs">
                      {tool.description}
                    </div>
                  )}
                </div>
                <IconChevronDown className="text-muted-foreground size-4 shrink-0 transition-transform group-data-[state=open]/tool:rotate-180" />
              </CollapsibleTrigger>
              <CollapsibleContent>
                <div className="border-border/50 border-t px-4 py-3">
                  {tool.parameters.length === 0 ? (
                    <p className="text-muted-foreground text-xs">
                      {t("pages.agent.mcp.no_parameters", "No parameters")}
                    </p>
                  ) : (
                    <div className="overflow-x-auto">
                      <table className="w-full min-w-[520px] text-left text-xs">
                        <thead className="text-muted-foreground">
                          <tr>
                            <th className="pb-2 font-medium">
                              {t("pages.agent.mcp.parameter", "Parameter")}
                            </th>
                            <th className="pb-2 font-medium">
                              {t("pages.agent.mcp.type", "Type")}
                            </th>
                            <th className="pb-2 font-medium">
                              {t("pages.agent.mcp.requirement", "Requirement")}
                            </th>
                            <th className="pb-2 font-medium">
                              {t(
                                "pages.agent.mcp.parameter_description",
                                "Description",
                              )}
                            </th>
                          </tr>
                        </thead>
                        <tbody>
                          {tool.parameters.map((parameter) => (
                            <tr
                              key={parameter.name}
                              className="border-border/40 border-t align-top"
                            >
                              <td className="py-2 pr-4 font-mono font-medium break-all">
                                {parameter.name}
                              </td>
                              <td className="text-muted-foreground py-2 pr-4 font-mono">
                                {parameter.type || "—"}
                              </td>
                              <td className="py-2 pr-4">
                                <Badge
                                  variant={
                                    parameter.required ? "default" : "outline"
                                  }
                                >
                                  {parameter.required
                                    ? t("pages.agent.mcp.required", "Required")
                                    : t("pages.agent.mcp.optional", "Optional")}
                                </Badge>
                              </td>
                              <td className="text-muted-foreground py-2 leading-relaxed">
                                {parameter.description || "—"}
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </div>
              </CollapsibleContent>
            </Collapsible>
          ))}
        </div>
      </CollapsibleContent>
    </Collapsible>
  )
}

function LoadingState() {
  return (
    <div className="space-y-4">
      {[0, 1].map((item) => (
        <Card
          key={item}
          className="border-border/40 gap-4 py-5 shadow-none sm:rounded-2xl"
        >
          <CardContent className="space-y-4 px-5">
            <div className="flex gap-3">
              <Skeleton className="h-6 w-40" />
              <Skeleton className="h-6 w-24" />
            </div>
            <Skeleton className="h-16 w-full" />
            <Skeleton className="h-12 w-full" />
          </CardContent>
        </Card>
      ))}
    </div>
  )
}
