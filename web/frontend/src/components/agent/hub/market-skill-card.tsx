import {
  IconCheck,
  IconFileInfo,
  IconLoader2,
  IconPlus,
} from "@tabler/icons-react"
import { useTranslation } from "react-i18next"

import {
  type SkillRegistrySearchResult,
  type SkillSupportItem,
} from "@/api/skills"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip"

export function MarketSkillCard({
  result,
  canInstall,
  installPending,
  installedSkill,
  onInstall,
  onViewInstalled,
}: {
  result: SkillRegistrySearchResult
  canInstall: boolean
  installPending: boolean
  installedSkill: SkillSupportItem | null
  onInstall: () => void
  onViewInstalled: () => void
}) {
  const { t } = useTranslation()

  const installDisabledReason = (() => {
    if (installPending)
      return t("pages.agent.skills.marketplace_installDisabled.installing")
    if (result.installed)
      return t("pages.agent.skills.marketplace_installDisabled.installed")
    if (!canInstall)
      return t("pages.agent.skills.marketplace_installDisabled.cannotInstall")
    return t("pages.agent.skills.marketplace_install_action")
  })()
  const installDisabled = !canInstall || result.installed || installPending

  return (
    <Card
      className="group border-border bg-card hover:border-border-strong relative overflow-hidden transition-colors"
      size="sm"
    >
      {result.installed && (
        <div className="from-pc-orange/30 via-pc-orange to-pc-tangerine absolute inset-x-0 top-0 h-[2px] bg-gradient-to-r" />
      )}
      <CardHeader className="pb-3">
        <div className="flex items-start justify-between gap-4">
          <div className="min-w-0 flex-1 space-y-2">
            <div className="mb-1 flex flex-wrap items-center gap-2">
              <CardTitle className="text-base font-medium tracking-[-0.015em]">
                {result.display_name || result.slug}
              </CardTitle>
              <span className="border-border bg-surface text-muted-foreground font-label inline-flex items-center rounded-md border px-2 py-0.5 text-[10px] font-medium tracking-wider uppercase">
                {result.registry_name}
              </span>
              {result.installed ? (
                <span className="border-pc-orange/30 bg-pc-orange/10 text-brand font-label inline-flex items-center rounded-md border px-2 py-0.5 text-[10px] font-medium tracking-wide uppercase">
                  {t("pages.agent.skills.marketplace_installed")}
                </span>
              ) : null}
            </div>
            <div className="text-muted-foreground font-mono text-xs opacity-80">
              {result.slug}
              {result.version ? (
                <span className="text-muted-foreground/60">
                  {" "}
                  · v{result.version}
                </span>
              ) : null}
            </div>
            <CardDescription className="mt-2 line-clamp-2 text-sm leading-relaxed">
              {result.summary}
            </CardDescription>
            {result.url ? (
              <div className="pt-1">
                <a
                  href={result.url}
                  target="_blank"
                  rel="noreferrer"
                  className="text-brand hover:text-brand-hover inline-flex text-xs transition-colors hover:underline hover:underline-offset-4"
                >
                  {result.url}
                </a>
              </div>
            ) : null}
          </div>
          <div className="flex shrink-0 flex-col items-end gap-2">
            <Tooltip delayDuration={installDisabled ? 0 : 700}>
              <TooltipTrigger asChild>
                <span
                  className={installDisabled ? "cursor-not-allowed" : undefined}
                  tabIndex={installDisabled ? 0 : undefined}
                >
                  <Button
                    size="sm"
                    variant={result.installed ? "secondary" : "default"}

                    disabled={installDisabled}
                    onClick={onInstall}
                  >
                    {installPending ? (
                      <IconLoader2 className="size-4 animate-spin" />
                    ) : result.installed ? (
                      <IconCheck className="size-4" />
                    ) : (
                      <IconPlus className="size-4" />
                    )}
                    {result.installed
                      ? t("pages.agent.skills.marketplace_installed")
                      : t("pages.agent.skills.marketplace_install_action")}
                  </Button>
                </span>
              </TooltipTrigger>
              <TooltipContent>{installDisabledReason}</TooltipContent>
            </Tooltip>
            {result.installed && installedSkill ? (
              <Button
                variant="outline"
                size="xs"
                onClick={onViewInstalled}
                className="hover:bg-muted w-full"
              >
                <IconFileInfo className="mr-1 size-3.5" />
                {t("pages.agent.skills.marketplace_view_installed")}
              </Button>
            ) : null}
          </div>
        </div>
      </CardHeader>
      {result.installed_name ? (
        <CardContent className="pt-0 pb-4">
          <div className="border-border bg-surface text-muted-foreground rounded-lg border px-3 py-2 text-xs">
            {t("pages.agent.skills.marketplace_installed_hint", {
              name: result.installed_name,
            })}
          </div>
        </CardContent>
      ) : null}
    </Card>
  )
}
