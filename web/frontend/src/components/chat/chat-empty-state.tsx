import { IconPlugConnectedX, IconRobotOff, IconStar } from "@tabler/icons-react"
import { Link } from "@tanstack/react-router"
import type { ReactNode } from "react"
import { useTranslation } from "react-i18next"

import { Button } from "@/components/ui/button"

interface ChatEmptyStateProps {
  hasAvailableModels: boolean
  defaultModelName: string
  isConnected: boolean
}

function EmptyNotice({
  icon,
  title,
  description,
  children,
}: {
  icon: ReactNode
  title: string
  description: string
  children?: ReactNode
}) {
  return (
    <div className="pc-frame-corners border-border bg-surface relative mx-auto flex w-full max-w-2xl flex-col items-center border px-6 py-14 text-center sm:px-12">
      <div className="text-pc-orange border-border bg-background mb-6 flex size-14 items-center justify-center rounded-lg border">
        {icon}
      </div>
      <h3 className="font-display mb-2 text-2xl leading-tight font-medium tracking-[-0.02em]">
        {title}
      </h3>
      <p className="text-muted-foreground max-w-md text-sm leading-relaxed">
        {description}
      </p>
      {children}
    </div>
  )
}

export function ChatEmptyState({
  hasAvailableModels,
  defaultModelName,
  isConnected,
}: ChatEmptyStateProps) {
  const { t } = useTranslation()

  if (!hasAvailableModels) {
    return (
      <EmptyNotice
        icon={<IconRobotOff className="size-7" />}
        title={t("chat.empty.noConfiguredModel")}
        description={t("chat.empty.noConfiguredModelDescription")}
      >
        <Button asChild variant="outline" size="sm" className="mt-5 px-4">
          <Link to="/models">{t("chat.empty.goToModels")}</Link>
        </Button>
      </EmptyNotice>
    )
  }

  if (!defaultModelName) {
    return (
      <EmptyNotice
        icon={<IconStar className="size-7" />}
        title={t("chat.empty.noSelectedModel")}
        description={t("chat.empty.noSelectedModelDescription")}
      />
    )
  }

  if (!isConnected) {
    return (
      <EmptyNotice
        icon={<IconPlugConnectedX className="size-7" />}
        title={t("chat.empty.notRunning")}
        description={t("chat.empty.notRunningDescription")}
      />
    )
  }

  return (
    <div className="pc-frame-corners border-border bg-surface relative mx-auto flex w-full max-w-3xl flex-col items-center border px-6 py-14 text-center sm:px-12 sm:py-16">
      <div className="border-border bg-background text-muted-foreground font-label inline-flex items-center gap-2 rounded-md border px-2.5 py-1.5 text-[10px] tracking-[0.08em] uppercase">
        <span aria-hidden="true" className="bg-pc-orange size-1.5" />
        PicoClaw Web UI · Open source · Written in Go
      </div>
      <h3 className="font-display mt-6 mb-3 max-w-xl text-3xl leading-[1.05] font-medium tracking-[-0.03em] sm:text-4xl">
        {t("chat.welcome")}
      </h3>
      <p className="text-muted-foreground max-w-lg text-[15px] leading-relaxed">
        {t("chat.welcomeDesc")}
      </p>
    </div>
  )
}
