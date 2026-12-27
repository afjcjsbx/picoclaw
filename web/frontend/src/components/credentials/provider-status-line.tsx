import { useTranslation } from "react-i18next"

import type { OAuthProviderStatus } from "@/api/oauth"

interface ProviderStatusLineProps {
  status: OAuthProviderStatus["status"]
  authMethod?: string
}

export function ProviderStatusLine({
  status,
  authMethod,
}: ProviderStatusLineProps) {
  const { t } = useTranslation()

  const style =
    status === "connected"
      ? "bg-emerald-500/10 text-[#2d8a61] dark:text-[#62c79a]"
      : status === "needs_refresh"
        ? "bg-pc-yellow/10 text-brand"
        : status === "expired"
          ? "bg-destructive/10 text-destructive"
          : "bg-muted text-muted-foreground"

  return (
    <div className="flex items-center justify-between gap-2">
      <span
        className={`border-border font-label rounded-md border px-2 py-1 text-[10px] font-medium tracking-wide uppercase ${style}`}
      >
        {status === "connected"
          ? t("credentials.status.connected")
          : status === "needs_refresh"
            ? t("credentials.status.needsRefresh")
            : status === "expired"
              ? t("credentials.status.expired")
              : t("credentials.status.notLoggedIn")}
      </span>
      {authMethod && (
        <span className="text-muted-foreground font-label text-[10px] tracking-wide uppercase">
          {authMethod}
        </span>
      )}
    </div>
  )
}
