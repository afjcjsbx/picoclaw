import {
  IconArchive,
  IconChevronDown,
  IconLoader2,
  IconMessages,
  IconRobot,
  IconUsers,
} from "@tabler/icons-react"
import type { TFunction } from "i18next"
import { useEffect, useId, useMemo, useState } from "react"
import { useTranslation } from "react-i18next"

import type { SubagentActiveTask } from "@/api/subagents"
import { SubagentConversationSheet } from "@/components/chat/subagent-conversation-sheet"
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/popover"
import {
  formatThinkingLevel,
  subagentRequest,
  subagentTitle,
} from "@/features/chat/subagents"
import { formatCompactTokenCount } from "@/features/chat/usage"
import { cn } from "@/lib/utils"

interface SubagentActivityProps {
  sessionId: string
  active: SubagentActiveTask[]
  recent: SubagentActiveTask[]
  defaultModelName?: string
  onOpenFile?: (path: string) => void
}

interface SubagentEntry {
  key: string
  task: SubagentActiveTask
  running: boolean
}

const ARCHIVE_STORAGE_PREFIX = "picoclaw:archived-subagents:"

function subagentKey(task: SubagentActiveTask): string {
  const id = task.child_id || task.turn_id || task.agent_id
  return `${id}:${task.started_at ?? ""}`
}

function readArchivedSubagents(sessionId: string): Set<string> {
  if (!sessionId) return new Set()
  try {
    const raw = globalThis.localStorage?.getItem(
      `${ARCHIVE_STORAGE_PREFIX}${sessionId}`,
    )
    if (!raw) return new Set()
    const parsed: unknown = JSON.parse(raw)
    if (!Array.isArray(parsed)) return new Set()
    return new Set(
      parsed.filter((value): value is string => typeof value === "string"),
    )
  } catch {
    return new Set()
  }
}

function persistArchivedSubagents(sessionId: string, ids: Set<string>) {
  if (!sessionId) return
  try {
    const key = `${ARCHIVE_STORAGE_PREFIX}${sessionId}`
    if (ids.size === 0) {
      globalThis.localStorage?.removeItem(key)
      return
    }
    globalThis.localStorage?.setItem(key, JSON.stringify([...ids]))
  } catch {
    // Storage can be unavailable (private mode, quota); archive stays in memory.
  }
}

function formatDurationSeconds(seconds: number): string {
  if (seconds < 60) return `${seconds}s`
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return `${minutes}m ${seconds % 60}s`
  return `${Math.floor(minutes / 60)}h ${minutes % 60}m`
}

function formatElapsed(startedAt: string | undefined, now: number): string {
  if (!startedAt) return ""
  const started = Date.parse(startedAt)
  if (Number.isNaN(started)) return ""
  return formatDurationSeconds(Math.max(0, Math.floor((now - started) / 1000)))
}

function formatDurationMs(durationMs: number | undefined): string {
  if (!durationMs || durationMs <= 0) return ""
  return formatDurationSeconds(Math.max(0, Math.floor(durationMs / 1000)))
}

function useNow(enabled: boolean): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!enabled) return
    setNow(Date.now())
    const timer = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [enabled])
  return now
}

export function SubagentActivity({
  sessionId,
  active,
  recent,
  defaultModelName,
  onOpenFile,
}: SubagentActivityProps) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const [conversationTask, setConversationTask] =
    useState<SubagentActiveTask | null>(null)
  const [archivedIds, setArchivedIds] = useState<Set<string>>(() =>
    readArchivedSubagents(sessionId),
  )

  useEffect(() => {
    setArchivedIds(readArchivedSubagents(sessionId))
    setConversationTask(null)
  }, [sessionId])

  const activeTasks = useMemo(
    () => active.filter((task) => (task.status ?? "running") === "running"),
    [active],
  )
  const activeKeys = useMemo(
    () => new Set(activeTasks.map(subagentKey)),
    [activeTasks],
  )
  const finishedTasks = useMemo(() => {
    const seen = new Set(activeKeys)
    const finished: SubagentActiveTask[] = []
    for (const task of recent) {
      const key = subagentKey(task)
      if (seen.has(key) || archivedIds.has(key)) continue
      seen.add(key)
      finished.push(task)
    }
    return finished.sort((left, right) => {
      const leftTime = Date.parse(left.finished_at ?? "") || 0
      const rightTime = Date.parse(right.finished_at ?? "") || 0
      return rightTime - leftTime
    })
  }, [activeKeys, archivedIds, recent])

  const entries = useMemo<SubagentEntry[]>(
    () => [
      ...activeTasks.map((task) => ({
        key: subagentKey(task),
        task,
        running: true,
      })),
      ...finishedTasks.map((task) => ({
        key: subagentKey(task),
        task,
        running: false,
      })),
    ],
    [activeTasks, finishedTasks],
  )

  const hasActive = activeTasks.length > 0
  const now = useNow(hasActive)

  useEffect(() => {
    if (entries.length === 0) setOpen(false)
  }, [entries.length])

  if (entries.length === 0 && !conversationTask) return null

  const handleArchiveFinished = () => {
    if (finishedTasks.length === 0) return
    const next = new Set(archivedIds)
    for (const task of finishedTasks) {
      next.add(subagentKey(task))
    }
    setArchivedIds(next)
    persistArchivedSubagents(sessionId, next)
  }

  const handleOpenConversation = (task: SubagentActiveTask) => {
    setOpen(false)
    setConversationTask(task)
  }

  return (
    <>
      {entries.length > 0 && (
        <div className="pointer-events-none relative z-10 shrink-0 bg-[var(--conversation-background)] px-4 pt-2 md:px-8 lg:px-24 xl:px-48">
          <div className="pointer-events-auto mx-auto flex w-full max-w-[49.5rem]">
            <Popover open={open} onOpenChange={setOpen}>
              <PopoverTrigger asChild>
                <button
                  type="button"
                  className="border-border bg-surface text-foreground hover:bg-accent focus-visible:ring-ring inline-flex items-center gap-2 rounded-full border px-3.5 py-1.5 text-[13px] font-medium shadow-none transition-colors focus-visible:ring-2 focus-visible:outline-none"
                >
                  {hasActive ? (
                    <IconLoader2 className="text-pc-orange size-3.5 shrink-0 animate-spin" />
                  ) : (
                    <IconUsers className="text-muted-foreground size-3.5 shrink-0" />
                  )}
                  <span>
                    {t("chat.subagents.count", {
                      count: entries.length,
                      defaultValue:
                        entries.length === 1
                          ? "{{count}} subagent"
                          : "{{count}} subagents",
                    })}
                  </span>
                  <IconChevronDown
                    className={cn(
                      "text-muted-foreground size-3.5 shrink-0 transition-transform",
                      open && "rotate-180",
                    )}
                  />
                </button>
              </PopoverTrigger>
              <PopoverContent
                side="top"
                align="start"
                sideOffset={8}
                className="w-[27rem] max-w-[calc(100vw-2rem)] p-0"
              >
                <button
                  type="button"
                  disabled={finishedTasks.length === 0}
                  onClick={handleArchiveFinished}
                  className="border-border hover:bg-muted/50 text-foreground flex w-full items-center gap-2.5 border-b px-4 py-3 text-left text-[14px] font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-50"
                >
                  <IconArchive className="text-muted-foreground size-4 shrink-0" />
                  {t("chat.subagents.archiveFinished", {
                    defaultValue: "Archive finished subagents",
                  })}
                </button>
                <div className="max-h-[22rem] overflow-y-auto p-2">
                  {entries.map((entry) => (
                    <SubagentRow
                      key={entry.key}
                      task={entry.task}
                      running={entry.running}
                      now={now}
                      onOpenConversation={handleOpenConversation}
                    />
                  ))}
                </div>
              </PopoverContent>
            </Popover>
          </div>
        </div>
      )}
      <SubagentConversationSheet
        sessionId={sessionId}
        task={conversationTask}
        open={conversationTask !== null}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) setConversationTask(null)
        }}
        defaultModelName={defaultModelName}
        onOpenFile={onOpenFile}
      />
    </>
  )
}

function SubagentRow({
  task,
  running,
  now,
  onOpenConversation,
}: {
  task: SubagentActiveTask
  running: boolean
  now: number
  onOpenConversation: (task: SubagentActiveTask) => void
}) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  const detailsId = useId()
  const title = subagentTitle(
    task,
    t("chat.subagents.untitled", { defaultValue: "Subagent" }),
  )
  const metadata = subagentMetadata({ task, running, now, t })
  const request = subagentRequest(task)
  const tooltip = [request, task.reason]
    .map((value) => value?.trim())
    .filter(Boolean)
    .join("\n")

  return (
    <div className="rounded-lg">
      <button
        type="button"
        title={tooltip || undefined}
        aria-expanded={expanded}
        aria-controls={expanded ? detailsId : undefined}
        onClick={() => setExpanded((value) => !value)}
        className="hover:bg-muted/40 focus-visible:ring-ring flex w-full items-start gap-3 rounded-lg px-2 py-2.5 text-left transition-colors focus-visible:ring-2 focus-visible:outline-none"
      >
        <div className="border-border bg-background text-muted-foreground relative flex size-7 shrink-0 items-center justify-center rounded-md border">
          <IconRobot className="size-4" />
          {running && (
            <span
              aria-hidden="true"
              className="bg-pc-orange border-background absolute -right-0.5 -bottom-0.5 size-2 animate-pulse rounded-full border"
            />
          )}
        </div>
        <div className="min-w-0 flex-1">
          <p className="text-foreground truncate text-[14px] leading-5 font-medium">
            {title}
          </p>
          {metadata && (
            <p className="text-muted-foreground truncate text-[12px] leading-4">
              {metadata}
            </p>
          )}
        </div>
        <IconChevronDown
          className={cn(
            "text-muted-foreground mt-0.5 size-3.5 shrink-0 transition-transform",
            expanded && "rotate-180",
          )}
        />
      </button>
      {expanded && (
        <div id={detailsId} className="mr-3 mb-2 ml-11">
          {request ? (
            <button
              type="button"
              onClick={() => onOpenConversation(task)}
              title={t("chat.subagents.openConversation", {
                defaultValue: "Open conversation",
              })}
              className="border-border bg-background/50 hover:bg-muted focus-visible:ring-ring block w-full rounded-md border px-2.5 py-2 text-left transition-colors focus-visible:ring-2 focus-visible:outline-none"
            >
              <span className="mb-1 flex items-center justify-between gap-2">
                <span className="text-muted-foreground font-label text-[10px] tracking-wider uppercase">
                  {t("chat.subagents.request", { defaultValue: "Request" })}
                </span>
                <span className="text-muted-foreground inline-flex items-center gap-1 text-[10px] font-medium tracking-wide uppercase">
                  <IconMessages className="size-3.5" />
                  {t("chat.subagents.openConversation", {
                    defaultValue: "Open conversation",
                  })}
                </span>
              </span>
              <span className="text-foreground/80 block max-h-48 overflow-y-auto text-[12px] leading-5 [overflow-wrap:anywhere] whitespace-pre-wrap">
                {request}
              </span>
            </button>
          ) : (
            <>
              <p className="text-muted-foreground font-label mb-1 text-[10px] tracking-wider uppercase">
                {t("chat.subagents.request", { defaultValue: "Request" })}
              </p>
              <p className="text-muted-foreground text-[12px] leading-5">
                {t("chat.subagents.requestUnavailable", {
                  defaultValue: "No request details available.",
                })}
              </p>
            </>
          )}
        </div>
      )}
    </div>
  )
}

function subagentMetadata({
  task,
  running,
  now,
  t,
}: {
  task: SubagentActiveTask
  running: boolean
  now: number
  t: TFunction
}): string {
  const parts: string[] = []
  const agent = task.agent_name?.trim() || task.agent_id?.trim()
  if (agent) parts.push(agent)
  const model = task.model?.trim()
  if (model) parts.push(model)
  const thinking = task.thinking_level?.trim()
  if (thinking && thinking.toLowerCase() !== "off") {
    parts.push(formatThinkingLevel(thinking))
  }
  if (task.total_tokens && task.total_tokens > 0) {
    parts.push(
      t("chat.subagents.tokens", {
        tokens: formatCompactTokenCount(task.total_tokens),
        defaultValue: "{{tokens}} tokens",
      }),
    )
  }
  if (running) {
    const elapsed = formatElapsed(task.started_at, now)
    if (elapsed) parts.push(elapsed)
  } else {
    const status = task.status?.trim().toLowerCase()
    if (status && status !== "completed") {
      parts.push(
        t(`chat.subagents.status.${status}`, {
          defaultValue: status,
        }),
      )
    } else {
      const duration = formatDurationMs(task.duration_ms)
      if (duration) parts.push(duration)
    }
  }
  return parts.join(" · ")
}
