import {
  parseToolCallsFromContent,
  parseToolCallsValue,
} from "@/features/chat/tool-calls"
import type {
  AssistantMessageKind,
  ChatApproval,
  ChatApprovalField,
  ChatMessage,
  ChatModelFailover,
  ChatModelFailoverFailure,
} from "@/store/chat"

type AssistantToolCalls = ChatMessage["toolCalls"]
type ExistingAssistantMessageState = Pick<ChatMessage, "kind" | "toolCalls">

export interface AssistantMessageCreateState {
  content: string
  kind: AssistantMessageKind
  toolCalls?: AssistantToolCalls
  approval?: ChatApproval
  failover?: ChatModelFailover
}

export interface AssistantMessageUpdateState {
  content: string
  kind: AssistantMessageKind
  toolCalls?: AssistantToolCalls
}

function normalizeAssistantMessageKind(
  payload: Record<string, unknown>,
): string | undefined {
  if (typeof payload.kind !== "string") {
    return undefined
  }
  const kind = payload.kind.trim().toLowerCase()
  return kind || undefined
}

function parseAssistantMessageKind(
  payload: Record<string, unknown>,
  toolCalls?: AssistantToolCalls,
): AssistantMessageKind {
  const kind = normalizeAssistantMessageKind(payload)
  if (kind === "approval") {
    return "approval"
  }
  if (kind === "approval_notice") {
    return "approval_notice"
  }
  if (kind === "thought") {
    return "thought"
  }
  if (kind === "tool_feedback") {
    return "tool_feedback"
  }
  if (kind === "model_failover") {
    return "model_failover"
  }
  if (kind === "tool_calls" || toolCalls) {
    return "tool_calls"
  }
  return "normal"
}

function parseApproval(value: unknown): ChatApproval | undefined {
  if (!value || typeof value !== "object" || Array.isArray(value)) {
    return undefined
  }

  const raw = value as Record<string, unknown>
  const token = typeof raw.token === "string" ? raw.token.trim() : ""
  if (!token) {
    return undefined
  }

  const command =
    typeof raw.command === "string" && raw.command.trim()
      ? raw.command
      : undefined
  const reason =
    typeof raw.reason === "string" && raw.reason.trim() ? raw.reason : undefined
  const rawExpiresAt = raw.expires_at
  const numericExpiresAt =
    typeof rawExpiresAt === "number"
      ? rawExpiresAt
      : typeof rawExpiresAt === "string" && rawExpiresAt.trim()
        ? Number(rawExpiresAt)
        : Number.NaN
  const expiresAt = Number.isFinite(numericExpiresAt)
    ? numericExpiresAt
    : undefined
  const kind =
    typeof raw.kind === "string" && raw.kind.trim()
      ? raw.kind.trim()
      : undefined
  const server =
    typeof raw.server === "string" && raw.server.trim()
      ? raw.server.trim()
      : undefined
  const fields = parseApprovalFields(raw.fields)

  return {
    token,
    ...(command ? { command } : {}),
    ...(reason ? { reason } : {}),
    ...(expiresAt !== undefined ? { expiresAt } : {}),
    ...(kind ? { kind } : {}),
    ...(server ? { server } : {}),
    ...(fields.length > 0 ? { fields } : {}),
  }
}

function parseApprovalFields(value: unknown): ChatApprovalField[] {
  if (!Array.isArray(value)) return []
  const fields: ChatApprovalField[] = []
  for (const item of value) {
    if (!item || typeof item !== "object" || Array.isArray(item)) continue
    const raw = item as Record<string, unknown>
    const name = typeof raw.name === "string" ? raw.name.trim() : ""
    if (!name) continue
    const title =
      typeof raw.title === "string" && raw.title.trim()
        ? raw.title.trim()
        : undefined
    const description =
      typeof raw.description === "string" && raw.description.trim()
        ? raw.description.trim()
        : undefined
    const type =
      typeof raw.type === "string" && raw.type.trim()
        ? raw.type.trim().toLowerCase()
        : undefined
    const enumValues = Array.isArray(raw.enum)
      ? raw.enum.filter((entry): entry is string => typeof entry === "string")
      : undefined
    fields.push({
      name,
      ...(title ? { title } : {}),
      ...(description ? { description } : {}),
      ...(type ? { type } : {}),
      ...(raw.required === true ? { required: true } : {}),
      ...(enumValues && enumValues.length > 0 ? { enum: enumValues } : {}),
      ...(raw.default !== undefined ? { default: raw.default } : {}),
    })
  }
  return fields
}

function toOptionalString(value: unknown): string | undefined {
  if (typeof value !== "string") {
    return undefined
  }
  const trimmed = value.trim()
  return trimmed || undefined
}

function toOptionalNumber(value: unknown): number | undefined {
  if (value === null || value === undefined || value === "") {
    return undefined
  }
  const numeric = typeof value === "number" ? value : Number(value)
  return Number.isFinite(numeric) ? numeric : undefined
}

function parseModelFailoverFailure(
  raw: unknown,
): ChatModelFailoverFailure | undefined {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    return undefined
  }
  const value = raw as Record<string, unknown>
  const model = toOptionalString(value.model)
  const provider = toOptionalString(value.provider)
  if (!model && !provider) {
    return undefined
  }
  const displayName = toOptionalString(value.display_name)
  const reason = toOptionalString(value.reason)
  const status = toOptionalNumber(value.status)
  const message = toOptionalString(value.message)
  const durationMs = toOptionalNumber(value.duration_ms)
  return {
    ...(provider ? { provider } : {}),
    ...(model ? { model } : {}),
    ...(displayName ? { display_name: displayName } : {}),
    ...(reason ? { reason } : {}),
    ...(status !== undefined ? { status } : {}),
    ...(message ? { message } : {}),
    ...(value.skipped === true ? { skipped: true } : {}),
    ...(durationMs !== undefined ? { duration_ms: durationMs } : {}),
  }
}

function parseModelFailover(raw: unknown): ChatModelFailover | undefined {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    return undefined
  }
  const value = raw as Record<string, unknown>
  const failures = Array.isArray(value.failures)
    ? value.failures
        .map(parseModelFailoverFailure)
        .filter((failure): failure is ChatModelFailoverFailure =>
          Boolean(failure),
        )
    : []
  if (failures.length === 0) {
    return undefined
  }
  const fallbackProvider = toOptionalString(value.fallback_provider)
  const fallbackModel = toOptionalString(value.fallback_model)
  const fallbackDisplayName = toOptionalString(value.fallback_display_name)
  return {
    failures,
    ...(fallbackProvider ? { fallback_provider: fallbackProvider } : {}),
    ...(fallbackModel ? { fallback_model: fallbackModel } : {}),
    ...(fallbackDisplayName
      ? { fallback_display_name: fallbackDisplayName }
      : {}),
    ...(value.exhausted === true ? { exhausted: true } : {}),
  }
}

function hasExplicitAssistantKindPayload(
  payload: Record<string, unknown>,
): boolean {
  return (
    normalizeAssistantMessageKind(payload) !== undefined ||
    payload.tool_calls !== undefined
  )
}

function parseAssistantToolCalls(
  payload: Record<string, unknown>,
  content: string,
): AssistantToolCalls {
  return (
    parseToolCallsValue(payload.tool_calls) ??
    parseToolCallsFromContent(content)
  )
}

export function parseAssistantMessageCreateState(
  payload: Record<string, unknown>,
): AssistantMessageCreateState {
  const content = typeof payload.content === "string" ? payload.content : ""
  const toolCalls = parseAssistantToolCalls(payload, content)
  const approval = parseApproval(payload.approval)
  const failover = parseModelFailover(payload.model_failover)

  return {
    content,
    kind: parseAssistantMessageKind(payload, toolCalls),
    toolCalls,
    ...(approval ? { approval } : {}),
    ...(failover ? { failover } : {}),
  }
}

export function parseAssistantMessageUpdateState(
  payload: Record<string, unknown>,
  existing?: ExistingAssistantMessageState,
): AssistantMessageUpdateState {
  const content = typeof payload.content === "string" ? payload.content : ""
  const toolCalls = parseAssistantToolCalls(payload, content)

  if (hasExplicitAssistantKindPayload(payload)) {
    const kind = parseAssistantMessageKind(payload, toolCalls)
    return {
      content,
      kind,
      toolCalls: kind === "tool_calls" ? toolCalls : undefined,
    }
  }

  if (toolCalls) {
    return {
      content,
      kind: "tool_calls",
      toolCalls,
    }
  }

  if (existing?.kind === "thought" || existing?.kind === "tool_calls") {
    return {
      content,
      kind: "normal",
      toolCalls: undefined,
    }
  }

  if (existing?.toolCalls) {
    return {
      content,
      kind: existing.kind ?? "normal",
      toolCalls: undefined,
    }
  }

  return {
    content,
    kind: existing?.kind ?? "normal",
  }
}
