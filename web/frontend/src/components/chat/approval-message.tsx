import {
  IconCheck,
  IconClockHour4,
  IconTerminal2,
  IconX,
} from "@tabler/icons-react"
import { useEffect, useState } from "react"
import { useTranslation } from "react-i18next"
import { toast } from "sonner"

import { Button } from "@/components/ui/button"
import type { ChatApproval, ChatApprovalField } from "@/store/chat"

interface ApprovalMessageProps {
  approval: ChatApproval
  onApprove: (content?: Record<string, unknown>) => boolean
  onDeny: () => boolean
}

function formatRemaining(ms: number): string {
  const totalSeconds = Math.max(0, Math.ceil(ms / 1000))
  const minutes = Math.floor(totalSeconds / 60)
  const seconds = totalSeconds % 60
  return `${minutes}:${String(seconds).padStart(2, "0")}`
}

function initialFieldValue(field: ChatApprovalField): string | boolean {
  if (field.type === "boolean") {
    return field.default === true
  }
  if (field.default !== undefined && field.default !== null) {
    if (Array.isArray(field.default)) {
      return field.default.map(String).join(", ")
    }
    return String(field.default)
  }
  return ""
}

function initialFieldValues(
  fields: ChatApprovalField[] | undefined,
): Record<string, string | boolean> {
  const values: Record<string, string | boolean> = {}
  for (const field of fields ?? []) {
    values[field.name] = initialFieldValue(field)
  }
  return values
}

export function ApprovalMessage({
  approval,
  onApprove,
  onDeny,
}: ApprovalMessageProps) {
  const { t } = useTranslation()
  const [decision, setDecision] = useState<"approve" | "deny" | null>(null)
  const [now, setNow] = useState(() => Date.now())
  const [values, setValues] = useState<Record<string, string | boolean>>(() =>
    initialFieldValues(approval.fields),
  )

  useEffect(() => {
    if (approval.expiresAt === undefined) return
    const tick = () => setNow(Date.now())
    tick()
    const timer = window.setInterval(tick, 1000)
    return () => window.clearInterval(timer)
  }, [approval.expiresAt])

  const expired = approval.expiresAt !== undefined && now >= approval.expiresAt
  const disabled = decision !== null || expired
  const isElicitation = approval.kind === "mcp_elicitation"
  const fields = approval.fields ?? []

  const buildContent = (): Record<string, unknown> | undefined => {
    if (fields.length === 0) return undefined
    const content: Record<string, unknown> = {}
    for (const field of fields) {
      const value = values[field.name]
      if (typeof value === "boolean") {
        content[field.name] = value
        continue
      }
      const trimmed = (value ?? "").trim()
      if (!trimmed && !field.required) continue
      content[field.name] = trimmed
    }
    return content
  }

  const respond = (action: "approve" | "deny") => {
    if (disabled) return
    const sent =
      action === "approve" ? onApprove(buildContent()) : onDeny()
    if (!sent) {
      toast.error(t("chat.approval.sendFailed"))
      return
    }
    setDecision(action)
  }

  const status = (() => {
    if (decision === "approve") return t("chat.approval.approved")
    if (decision === "deny") return t("chat.approval.denied")
    if (expired) return t("chat.approval.expired")
    if (approval.expiresAt !== undefined) {
      return t("chat.approval.expiresIn", {
        time: formatRemaining(approval.expiresAt - now),
      })
    }
    return ""
  })()

  return (
    <div className="rounded-2xl border border-amber-500/30 bg-amber-500/5 p-4 shadow-sm">
      <div className="flex items-start gap-3">
        <span className="mt-0.5 inline-flex size-8 shrink-0 items-center justify-center rounded-full bg-amber-500/10 text-amber-600 dark:text-amber-400">
          <IconTerminal2 className="size-4" aria-hidden="true" />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-start justify-between gap-2">
            <div>
              <h3 className="text-sm font-semibold">
                {isElicitation
                  ? t("chat.approval.mcpTitle")
                  : t("chat.approval.title")}
              </h3>
              <p className="text-muted-foreground mt-0.5 text-xs">
                {isElicitation
                  ? t("chat.approval.mcpDescription")
                  : t("chat.approval.description")}
              </p>
            </div>
            {status ? (
              <span className="text-muted-foreground inline-flex shrink-0 items-center gap-1 text-xs">
                <IconClockHour4 className="size-3.5" aria-hidden="true" />
                {status}
              </span>
            ) : null}
          </div>

          {approval.reason ? (
            <p className="text-muted-foreground mt-3 text-xs">
              <span className="text-foreground/80 font-medium">
                {t("chat.approval.reason")}:
              </span>{" "}
              {approval.reason}
            </p>
          ) : null}

          {isElicitation && approval.server ? (
            <p className="text-muted-foreground mt-2 text-xs">
              <span className="text-foreground/80 font-medium">
                {t("chat.approval.server")}:
              </span>{" "}
              <code>{approval.server}</code>
            </p>
          ) : null}

          {approval.command && fields.length === 0 ? (
            <div className="mt-3">
              <p className="text-muted-foreground mb-1 text-xs font-medium">
                {t("chat.approval.command")}
              </p>
              <pre className="border-border/60 bg-background/70 max-h-48 overflow-auto rounded-lg border px-3 py-2 text-xs break-all whitespace-pre-wrap">
                <code>{approval.command}</code>
              </pre>
            </div>
          ) : null}

          {fields.length > 0 ? (
            <div className="mt-3 space-y-2">
              <p className="text-muted-foreground text-xs font-medium">
                {t("chat.approval.fields")}
              </p>
              {fields.map((field) => {
                const label = field.title || field.name
                const value = values[field.name]
                const inputId = `${approval.token}-${field.name}`
                return (
                  <div key={field.name} className="space-y-1">
                    <label
                      htmlFor={inputId}
                      className="text-foreground/90 block text-xs font-medium"
                    >
                      {label}
                      {field.required ? " *" : ""}
                      <span className="text-muted-foreground font-normal">
                        {" "}
                        ({field.type || "string"})
                      </span>
                    </label>
                    {field.description ? (
                      <p className="text-muted-foreground text-xs">
                        {field.description}
                      </p>
                    ) : null}
                    {field.type === "boolean" ? (
                      <input
                        id={inputId}
                        type="checkbox"
                        checked={value === true}
                        disabled={disabled}
                        onChange={(event) =>
                          setValues((prev) => ({
                            ...prev,
                            [field.name]: event.target.checked,
                          }))
                        }
                        className="size-4 accent-amber-600"
                      />
                    ) : field.enum && field.enum.length > 0 ? (
                      <select
                        id={inputId}
                        value={typeof value === "string" ? value : ""}
                        disabled={disabled}
                        onChange={(event) =>
                          setValues((prev) => ({
                            ...prev,
                            [field.name]: event.target.value,
                          }))
                        }
                        className="border-border/60 bg-background/70 w-full rounded-md border px-2 py-1.5 text-xs"
                      >
                        {!field.required ? <option value="">—</option> : null}
                        {field.enum.map((option) => (
                          <option key={option} value={option}>
                            {option}
                          </option>
                        ))}
                      </select>
                    ) : (
                      <input
                        id={inputId}
                        type={
                          field.type === "number" || field.type === "integer"
                            ? "number"
                            : "text"
                        }
                        value={typeof value === "string" ? value : ""}
                        disabled={disabled}
                        onChange={(event) =>
                          setValues((prev) => ({
                            ...prev,
                            [field.name]: event.target.value,
                          }))
                        }
                        className="border-border/60 bg-background/70 w-full rounded-md border px-2 py-1.5 text-xs"
                      />
                    )}
                  </div>
                )
              })}
            </div>
          ) : null}

          <div className="mt-3 flex flex-wrap items-center gap-2">
            <Button
              type="button"
              size="sm"
              onClick={() => respond("approve")}
              disabled={disabled}
              className="bg-brand text-brand-foreground hover:bg-brand-hover gap-1.5"
            >
              <IconCheck className="size-3.5" aria-hidden="true" />
              {fields.length > 0
                ? t("chat.approval.submit")
                : t("chat.approval.approve")}
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => respond("deny")}
              disabled={disabled}
              className="gap-1.5"
            >
              <IconX className="size-3.5" aria-hidden="true" />
              {t("chat.approval.deny")}
            </Button>
          </div>
        </div>
      </div>
    </div>
  )
}
