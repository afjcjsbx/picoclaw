import type { SubagentActiveTask } from "@/api/subagents"

export function firstLine(value: string | undefined): string {
  if (!value) return ""
  return (
    value
      .split(/\r?\n/)
      .map((line) => line.trim())
      .find(Boolean) ?? ""
  )
}

export function subagentTitle(
  task: SubagentActiveTask,
  fallback: string,
): string {
  return (
    task.label?.trim() ||
    firstLine(task.goal) ||
    firstLine(task.task) ||
    task.child_id?.trim() ||
    fallback
  )
}

export function subagentRequest(task: SubagentActiveTask): string {
  return task.task?.trim() || task.goal?.trim() || ""
}

export function formatThinkingLevel(level: string): string {
  const normalized = level.trim().toLowerCase()
  if (!normalized) return ""
  if (normalized === "xhigh") return "Max"
  return normalized.charAt(0).toUpperCase() + normalized.slice(1)
}

export function subagentChildId(task: SubagentActiveTask | null): string {
  return task?.child_id?.trim() || task?.turn_id?.trim() || ""
}
