import { IconChartBar, IconRefresh } from "@tabler/icons-react"
import { useCallback, useEffect, useMemo, useState } from "react"
import { useTranslation } from "react-i18next"

import { getUsage, type ModelUsage, type UsageBucket, type UsageReport } from "@/api/usage"
import { PageHeader } from "@/components/page-header"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import { cn } from "@/lib/utils"

type Granularity = "day" | "week" | "month"

const GRANULARITIES: Granularity[] = ["day", "week", "month"]

// Model palette: distinct, readable colors cycled by model rank so the same
// model keeps the same color across the histogram and the ranking.
const MODEL_COLORS = [
  "#6366f1", // indigo
  "#22c55e", // green
  "#ef4444", // red
  "#f59e0b", // amber
  "#06b6d4", // cyan
  "#a855f7", // purple
  "#ec4899", // pink
  "#84cc16", // lime
  "#f97316", // orange
  "#14b8a6", // teal
  "#3b82f6", // blue
  "#eab308", // yellow
  "#8b5cf6", // violet
  "#10b981", // emerald
]

const CHART_HEIGHT = "h-56"

function formatTokens(tokens: number): string {
  if (tokens < 1000) return String(tokens)
  if (tokens < 1_000_000) {
    const k = tokens / 1000
    return `${k >= 100 ? Math.round(k) : k.toFixed(1)}k`
  }
  const m = tokens / 1_000_000
  return `${m >= 100 ? Math.round(m) : m.toFixed(1)}m`
}

function formatCost(cost?: number): string | null {
  if (!cost || cost <= 0) return null
  if (cost < 0.0001) return "<$0.0001"
  if (cost < 1) return `$${cost.toFixed(4)}`
  return `$${cost.toFixed(2)}`
}

export function UsagePage() {
  const { t } = useTranslation()
  const [granularity, setGranularity] = useState<Granularity>("day")
  const [report, setReport] = useState<UsageReport | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)

  const load = useCallback(
    async (signal?: AbortSignal) => {
      setLoading(true)
      setError(null)
      try {
        const data = await getUsage(signal)
        setReport(data)
      } catch (err) {
        if (err instanceof DOMException && err.name === "AbortError") return
        setError(err instanceof Error ? err.message : String(err))
      } finally {
        setLoading(false)
      }
    },
    [],
  )

  useEffect(() => {
    const controller = new AbortController()
    void load(controller.signal)
    return () => controller.abort()
  }, [load])

  const models = report?.models ?? []
  const colorByModel = useMemo(() => {
    const map = new Map<string, string>()
    models.forEach((m, i) => map.set(m.model, MODEL_COLORS[i % MODEL_COLORS.length]))
    return map
  }, [models])

  const buckets: UsageBucket[] = report
    ? granularity === "day"
      ? report.days
      : granularity === "week"
        ? report.weeks
        : report.months
    : []

  const maxBucketTotal = useMemo(
    () => buckets.reduce((max, b) => Math.max(max, b.total_tokens), 0),
    [buckets],
  )
  const maxModelTotal = useMemo(
    () => models.reduce((max, m) => Math.max(max, m.total_tokens), 0),
    [models],
  )
  const grandTotal = report?.total_tokens ?? 0
  const cost = formatCost(report?.cost_usd)

  const bucketLabel = (key: string) =>
    granularity === "month" ? key : key.replace(/^\d{4}-/, "")

  return (
    <div className="flex h-full flex-col">
      <PageHeader title={t("navigation.usage")}>
        <div className="flex items-center gap-1 rounded-lg bg-muted p-0.5">
          {GRANULARITIES.map((g) => (
            <Button
              key={g}
              size="sm"
              variant={granularity === g ? "default" : "ghost"}
              className="h-7 px-3 text-xs"
              onClick={() => setGranularity(g)}
            >
              {t(`pages.usage.granularity.${g}`)}
            </Button>
          ))}
        </div>
        <Button
          variant="outline"
          size="sm"
          onClick={() => void load()}
          disabled={loading}
        >
          <IconRefresh className={cn("size-4", loading && "animate-spin")} />
          {t("pages.usage.refresh")}
        </Button>
      </PageHeader>

      <div className="flex flex-1 flex-col gap-4 overflow-y-auto p-4 sm:p-8">
        {loading && !report && (
          <div className="flex flex-col gap-4">
            <Skeleton className="h-16 w-full" />
            <Skeleton className="h-72 w-full" />
            <Skeleton className="h-48 w-full" />
          </div>
        )}

        {error && !report && (
          <Card>
            <CardContent className="text-destructive text-sm">
              {t("pages.usage.error", { message: error })}
            </CardContent>
          </Card>
        )}

        {report && (
          <>
            <div className="flex flex-wrap items-center gap-2">
              <Badge variant="secondary" className="gap-1.5">
                <IconChartBar className="size-3.5" />
                {t("pages.usage.total_tokens")}: {formatTokens(grandTotal)}
              </Badge>
              <Badge variant="outline">
                {t("pages.usage.input_tokens")}: {formatTokens(report.input_tokens)}
              </Badge>
              <Badge variant="outline">
                {t("pages.usage.output_tokens")}: {formatTokens(report.output_tokens)}
              </Badge>
              {cost && (
                <Badge variant="outline">
                  {t("pages.usage.cost")}: {cost}
                </Badge>
              )}
            </div>

            <Card>
              <CardHeader>
                <CardTitle>
                  {t(`pages.usage.granularity.${granularity}`)}
                </CardTitle>
              </CardHeader>
              <CardContent>
                {buckets.length === 0 || maxBucketTotal === 0 ? (
                  <p className="text-muted-foreground py-16 text-center text-sm">
                    {t("pages.usage.empty")}
                  </p>
                ) : (
                  <div className="overflow-x-auto">
                    <div
                      className={cn(
                        "flex items-end gap-1.5 border-b border-foreground/10 pb-px",
                        CHART_HEIGHT,
                      )}
                    >
                      {buckets.map((bucket) => (
                        <div
                          key={bucket.key}
                          className="group relative flex h-full min-w-[14px] flex-1 flex-col-reverse justify-start"
                          title={`${bucketLabel(bucket.key)} · ${formatTokens(bucket.total_tokens)}`}
                        >
                          {(bucket.models ?? []).map((m: ModelUsage) => {
                            const height = (m.total_tokens / maxBucketTotal) * 100
                            if (height <= 0) return null
                            return (
                              <div
                                key={m.model}
                                style={{
                                  height: `${height}%`,
                                  backgroundColor: colorByModel.get(m.model),
                                }}
                                className="w-full first:rounded-t-[2px]"
                              />
                            )
                          })}
                        </div>
                      ))}
                    </div>
                    <div className="mt-1.5 flex gap-1.5 overflow-hidden">
                      {buckets.map((bucket) => (
                        <div
                          key={bucket.key}
                          className="text-muted-foreground min-w-[14px] flex-1 truncate text-center text-[10px]"
                        >
                          {bucketLabel(bucket.key)}
                        </div>
                      ))}
                    </div>
                  </div>
                )}
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle>{t("pages.usage.model_ranking")}</CardTitle>
              </CardHeader>
              <CardContent className="flex flex-col gap-2.5">
                {models.length === 0 ? (
                  <p className="text-muted-foreground py-8 text-center text-sm">
                    {t("pages.usage.empty")}
                  </p>
                ) : (
                  models.map((m) => {
                    const share = grandTotal > 0 ? (m.total_tokens / grandTotal) * 100 : 0
                    const barWidth = maxModelTotal > 0 ? (m.total_tokens / maxModelTotal) * 100 : 0
                    return (
                      <div key={m.model} className="flex items-center gap-3">
                        <span
                          className="size-2.5 shrink-0 rounded-full"
                          style={{ backgroundColor: colorByModel.get(m.model) }}
                        />
                        <div className="w-40 shrink-0 truncate text-sm sm:w-56">
                          {m.model}
                        </div>
                        <div className="h-2 flex-1 overflow-hidden rounded-full bg-muted">
                          <div
                            className="h-full rounded-full"
                            style={{
                              width: `${barWidth}%`,
                              backgroundColor: colorByModel.get(m.model),
                            }}
                          />
                        </div>
                        <div className="text-muted-foreground w-24 shrink-0 text-right text-xs tabular-nums">
                          {formatTokens(m.total_tokens)}
                          <span className="ml-1.5 text-[10px]">
                            {share.toFixed(0)}%
                          </span>
                        </div>
                      </div>
                    )
                  })
                )}
              </CardContent>
            </Card>
          </>
        )}
      </div>
    </div>
  )
}