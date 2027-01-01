import {
  IconAlertTriangle,
  IconLoader2,
  IconMessage2,
  IconRefresh,
  IconRobot,
} from "@tabler/icons-react"
import type { ReactNode } from "react"
import { useEffect, useMemo, useRef, useState } from "react"
import { useTranslation } from "react-i18next"

import {
  type SubagentActiveTask,
  type SubagentConversationResponse,
  getSubagentConversation,
} from "@/api/subagents"
import { AssistantMessage } from "@/components/chat/assistant-message"
import { UserMessage } from "@/components/chat/user-message"
import { Button } from "@/components/ui/button"
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { mapSessionHistoryMessages } from "@/features/chat/history"
import {
  formatThinkingLevel,
  subagentChildId,
  subagentTitle,
} from "@/features/chat/subagents"
import { formatCompactTokenCount } from "@/features/chat/usage"

interface SubagentConversationSheetProps {
  sessionId: string
  task: SubagentActiveTask | null
  open: boolean
  onOpenChange: (open: boolean) => void
  defaultModelName?: string
  onOpenFile?: (path: string) => void
}

interface ConversationState {
  data?: SubagentConversationResponse
  loading: boolean
  error: boolean
}

const CONVERSATION_POLL_MS = 1200

function useSubagentConversation(
  childId: string,
  chatId: string,
  open: boolean,
  runningHint: boolean,
) {
  const [state, setState] = useState<ConversationState>({
    loading: false,
    error: false,
  })
  const [reloadKey, setReloadKey] = useState(0)

  useEffect(() => {
    if (!open || !childId) {
      setState({ loading: false, error: false })
      return
    }

    let cancelled = false
    let timer: number | undefined
    const controller = new AbortController()
    const currentChildId = childId

    setState((previous) => ({
      data:
        previous.data?.task?.child_id === currentChildId ||
        previous.data?.task?.turn_id === currentChildId
          ? previous.data
          : undefined,
      loading: true,
      error: false,
    }))

    const load = async () => {
      try {
        const data = await getSubagentConversation(
          currentChildId,
          chatId || undefined,
          controller.signal,
        )
        if (cancelled) return
        setState({ data, loading: false, error: false })
        const status = data.task?.status?.trim().toLowerCase()
        const stillRunning = data.runtime_available
          ? data.found
            ? status === "running"
            : runningHint
          : false
        if (stillRunning) {
          timer = window.setTimeout(() => void load(), CONVERSATION_POLL_MS)
        }
      } catch {
        if (cancelled) return
        setState((previous) => ({
          ...previous,
          loading: false,
          error: true,
        }))
        if (runningHint) {
          timer = window.setTimeout(() => void load(), CONVERSATION_POLL_MS)
        }
      }
    }

    void load()
    return () => {
      cancelled = true
      controller.abort()
      if (timer !== undefined) window.clearTimeout(timer)
    }
  }, [childId, chatId, open, runningHint, reloadKey])

  return {
    ...state,
    retry: () => setReloadKey((key) => key + 1),
  }
}

export function SubagentConversationSheet({
  sessionId,
  task,
  open,
  onOpenChange,
  defaultModelName,
  onOpenFile,
}: SubagentConversationSheetProps) {
  const { t } = useTranslation()
  const childId = subagentChildId(task)
  const chatId = sessionId ? `pico:${sessionId}` : ""
  const runningHint =
    (task?.status ?? "running").trim().toLowerCase() === "running"
  const { data, loading, error, retry } = useSubagentConversation(
    childId,
    chatId,
    open,
    runningHint,
  )

  const effectiveTask = data?.task ?? task
  const messages = useMemo(() => {
    if (!data?.found) return []
    return mapSessionHistoryMessages(data.messages ?? [], {
      start: 0,
      fallbackTimestamp: data.task?.started_at ?? task?.started_at ?? "",
      idPrefix: "subagent",
    })
  }, [data, task?.started_at])

  const running = data
    ? data.found
      ? data.task?.status?.trim().toLowerCase() === "running"
      : runningHint
    : runningHint
  const title = effectiveTask
    ? subagentTitle(
        effectiveTask,
        t("chat.subagents.untitled", { defaultValue: "Subagent" }),
      )
    : t("chat.subagents.conversationTitle", {
        defaultValue: "Subagent conversation",
      })
  const status = effectiveTask?.status?.trim().toLowerCase() ?? ""
  const statusLabel =
    status === "running"
      ? t("chat.subagents.status.running", { defaultValue: "running" })
      : status && status !== "completed"
        ? t(`chat.subagents.status.${status}`, { defaultValue: status })
        : ""
  const metadata = effectiveTask
    ? [
        effectiveTask.agent_name?.trim() || effectiveTask.agent_id?.trim(),
        effectiveTask.model?.trim(),
        effectiveTask.thinking_level?.trim() &&
        effectiveTask.thinking_level.trim().toLowerCase() !== "off"
          ? formatThinkingLevel(effectiveTask.thinking_level)
          : "",
        effectiveTask.total_tokens && effectiveTask.total_tokens > 0
          ? t("chat.subagents.tokens", {
              tokens: formatCompactTokenCount(effectiveTask.total_tokens),
              defaultValue: "{{tokens}} tokens",
            })
          : "",
        statusLabel,
      ]
        .filter(Boolean)
        .join(" · ")
    : ""

  const scrollRef = useRef<HTMLDivElement>(null)
  const stickToBottomRef = useRef(true)

  useEffect(() => {
    if (open) stickToBottomRef.current = true
  }, [open, childId])

  useEffect(() => {
    const element = scrollRef.current
    if (!element || !stickToBottomRef.current) return
    element.scrollTop = element.scrollHeight
  }, [messages, running, open])

  let content: ReactNode
  if (loading && !data) {
    content = (
      <ConversationStateMessage
        icon={<IconLoader2 className="size-5 animate-spin" />}
        title={t("chat.subagents.conversationLoading", {
          defaultValue: "Loading subagent conversation...",
        })}
      />
    )
  } else if (error && !data) {
    content = (
      <ConversationStateMessage
        icon={<IconAlertTriangle className="size-5" />}
        title={t("chat.subagents.conversationLoadFailed", {
          defaultValue: "Failed to load the subagent conversation.",
        })}
        action={
          <Button type="button" variant="outline" size="sm" onClick={retry}>
            <IconRefresh className="size-3.5" />
            {t("chat.subagents.retry", { defaultValue: "Retry" })}
          </Button>
        }
      />
    )
  } else if (!data) {
    content = (
      <ConversationStateMessage
        icon={<IconMessage2 className="size-5" />}
        title={t("chat.subagents.conversationUnavailable", {
          defaultValue: "The subagent conversation is no longer available.",
        })}
      />
    )
  } else if (!data.runtime_available) {
    content = (
      <ConversationStateMessage
        icon={<IconAlertTriangle className="size-5" />}
        title={t("chat.subagents.conversationRuntimeUnavailable", {
          defaultValue: "The gateway runtime is unavailable.",
        })}
        description={t("chat.subagents.conversationRuntimeUnavailableHint", {
          defaultValue: "Start the gateway to inspect subagent conversations.",
        })}
        action={
          <Button type="button" variant="outline" size="sm" onClick={retry}>
            <IconRefresh className="size-3.5" />
            {t("chat.subagents.retry", { defaultValue: "Retry" })}
          </Button>
        }
      />
    )
  } else if (!data.found) {
    content = (
      <ConversationStateMessage
        icon={<IconMessage2 className="size-5" />}
        title={t("chat.subagents.conversationUnavailable", {
          defaultValue: "The subagent conversation is no longer available.",
        })}
        description={t("chat.subagents.conversationUnavailableHint", {
          defaultValue:
            "Finished subagents keep their transcript only for a short time.",
        })}
        action={
          <Button type="button" variant="outline" size="sm" onClick={retry}>
            <IconRefresh className="size-3.5" />
            {t("chat.subagents.retry", { defaultValue: "Retry" })}
          </Button>
        }
      />
    )
  } else if (messages.length === 0) {
    content = (
      <ConversationStateMessage
        icon={
          running ? (
            <IconLoader2 className="size-5 animate-spin" />
          ) : (
            <IconMessage2 className="size-5" />
          )
        }
        title={
          running
            ? t("chat.subagents.conversationWaiting", {
                defaultValue: "Waiting for the subagent to start...",
              })
            : t("chat.subagents.conversationEmpty", {
                defaultValue: "No messages recorded.",
              })
        }
      />
    )
  } else {
    content = (
      <div className="mx-auto flex w-full max-w-[49.5rem] flex-col gap-6">
        {messages.map((message) => (
          <div key={message.id} className="w-full">
            {message.role === "assistant" ? (
              <AssistantMessage
                content={message.content}
                attachments={message.attachments}
                kind={message.kind}
                modelName={message.modelName}
                isDefaultModel={
                  Boolean(message.modelName) &&
                  message.modelName === defaultModelName
                }
                onOpenFile={onOpenFile}
                toolCalls={message.toolCalls}
                timestamp={message.timestamp}
                usage={message.usage}
              />
            ) : (
              <UserMessage
                content={message.content}
                attachments={message.attachments}
                timestamp={message.timestamp}
              />
            )}
          </div>
        ))}
      </div>
    )
  }

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent
        side="right"
        className="flex w-full flex-col gap-0 p-0 data-[side=right]:!w-full data-[side=right]:sm:!w-[720px] data-[side=right]:sm:!max-w-[720px]"
      >
        <SheetHeader className="bg-surface border-border border-b px-6 py-5">
          <div className="flex items-start gap-3 pr-8">
            <div className="bg-pc-orange/10 border-border text-brand flex size-10 shrink-0 items-center justify-center rounded-lg border">
              {running ? (
                <IconLoader2 className="size-5 animate-spin" />
              ) : (
                <IconRobot className="size-5" />
              )}
            </div>
            <div className="min-w-0 flex-1 space-y-1 text-left">
              <SheetTitle className="truncate text-lg font-medium tracking-tight">
                {title}
              </SheetTitle>
              <SheetDescription asChild>
                <div className="text-muted-foreground flex flex-wrap items-center gap-x-2 gap-y-1 text-[12px]">
                  <span className="border-border bg-background text-foreground/80 inline-flex items-center rounded-full border px-2 py-0.5 text-[10px] font-medium tracking-wide uppercase">
                    {t("chat.subagents.ephemeral", {
                      defaultValue: "Ephemeral",
                    })}
                  </span>
                  {metadata && <span>{metadata}</span>}
                </div>
              </SheetDescription>
            </div>
          </div>
        </SheetHeader>

        <div
          ref={scrollRef}
          onScroll={(event) => {
            const element = event.currentTarget
            stickToBottomRef.current =
              element.scrollHeight - element.scrollTop <=
              element.clientHeight + 16
          }}
          className="chat-scroll-fade min-h-0 flex-1 overflow-y-auto px-5 py-5"
        >
          {content}
        </div>

        <div className="border-border text-muted-foreground flex items-center justify-between gap-3 border-t px-6 py-3 text-[11px]">
          <span>
            {t("chat.subagents.ephemeralNotice", {
              defaultValue:
                "This transcript is ephemeral and exists only while the subagent is retained in memory.",
            })}
          </span>
          {running && (
            <span className="text-pc-orange inline-flex shrink-0 items-center gap-1.5">
              <IconLoader2 className="size-3.5 animate-spin" />
              {t("chat.subagents.running", { defaultValue: "Working..." })}
            </span>
          )}
        </div>
      </SheetContent>
    </Sheet>
  )
}

function ConversationStateMessage({
  icon,
  title,
  description,
  action,
}: {
  icon: ReactNode
  title: string
  description?: string
  action?: ReactNode
}) {
  return (
    <div className="border-border bg-muted/20 mx-auto flex max-w-md flex-col items-center gap-3 rounded-lg border border-dashed px-6 py-10 text-center">
      <div className="bg-background text-muted-foreground border-border flex size-10 items-center justify-center rounded-lg border">
        {icon}
      </div>
      <div className="space-y-1">
        <p className="text-foreground text-sm font-medium">{title}</p>
        {description && (
          <p className="text-muted-foreground text-[12px]">{description}</p>
        )}
      </div>
      {action}
    </div>
  )
}
