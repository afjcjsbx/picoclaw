import { IconFileInfo, IconTrash } from "@tabler/icons-react"
import { useTranslation } from "react-i18next"

import type { SkillSupportItem } from "@/api/skills"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"

interface SkillCardProps {
  skill: SkillSupportItem
  onView: () => void
  onDelete: () => void
}

export function SkillCard({ skill, onView, onDelete }: SkillCardProps) {
  const { t } = useTranslation()

  return (
    <Card
      className="group border-border bg-card hover:border-border-strong relative overflow-hidden transition-colors"
      size="sm"
    >
      <div className="from-pc-orange/30 via-pc-orange to-pc-tangerine absolute inset-x-0 top-0 h-[2px] bg-gradient-to-r opacity-0 transition-opacity duration-300 group-hover:opacity-100" />
      <CardHeader className="pb-3">
        <div className="flex items-start justify-between gap-4">
          <div className="min-w-0 flex-1 space-y-2">
            <div className="flex flex-wrap items-center gap-2">
              <CardTitle className="text-base font-medium tracking-[-0.015em]">
                {skill.name}
              </CardTitle>
              {skill.registry_name ? (
                <span className="border-border bg-surface text-muted-foreground font-label inline-flex items-center rounded-md border px-2 py-0.5 text-[10px] font-medium tracking-wider uppercase">
                  {skill.registry_name}
                </span>
              ) : null}
              {skill.plugin_id ? (
                <span className="border-border bg-surface text-brand font-label inline-flex items-center rounded-md border px-2 py-0.5 text-[10px] font-medium tracking-wider uppercase">
                  {t("pages.agent.skills.plugin_badge", {
                    id: skill.plugin_id,
                  })}
                </span>
              ) : null}
            </div>
            <CardDescription className="line-clamp-2 text-sm leading-relaxed">
              {skill.description || t("pages.agent.skills.no_description")}
            </CardDescription>
          </div>
          <div className="flex items-center gap-1 opacity-80 transition-opacity group-hover:opacity-100">
            <Button
              variant="ghost"
              size="icon-sm"
              className="text-muted-foreground hover:bg-muted hover:text-foreground"
              onClick={onView}
              title={t("pages.agent.skills.view")}
            >
              <IconFileInfo className="size-4" />
            </Button>
            {skill.source === "workspace" ? (
              <Button
                variant="ghost"
                size="icon-sm"
                className="text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
                onClick={onDelete}
                title={t("pages.agent.skills.delete")}
              >
                <IconTrash className="size-4" />
              </Button>
            ) : null}
          </div>
        </div>
      </CardHeader>
      <CardContent>
        {skill.registry_url ? (
          <a
            href={skill.registry_url}
            target="_blank"
            rel="noreferrer"
            className="text-brand hover:text-brand-hover inline-flex items-center text-xs transition-colors hover:underline hover:underline-offset-4"
          >
            {skill.registry_url}
          </a>
        ) : null}
      </CardContent>
    </Card>
  )
}
