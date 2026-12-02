import { useState } from "react"
import { useTranslation } from "react-i18next"

import type { DailyRow } from "@/api/usage"
import { Card, CardContent } from "@/components/ui/card"
import {
  type Bucket,
  type Granularity,
  OTHER,
  axisTokens,
  bucketLabel,
  bucketTitle,
  buildBuckets,
  compactTokens,
  fmtInt,
  latestDay,
  niceScale,
  rankModels,
  seriesColor,
  sharePercent,
  stackSegments,
} from "@/features/usage/usage"
import { cn } from "@/lib/utils"

const CHART_H = 260
const GRANULARITIES: Granularity[] = ["daily", "weekly", "monthly"]
// Label every Nth bar, counted back from the newest, so labels never collide.
const LABEL_EVERY: Record<Granularity, number> = {
  daily: 3,
  weekly: 2,
  monthly: 1,
}
const RANKING_PREVIEW = 10

function GranularitySelector({
  value,
  onChange,
}: {
  value: Granularity
  onChange: (g: Granularity) => void
}) {
  const { t } = useTranslation()
  return (
    <div className="border-border flex shrink-0 overflow-hidden rounded-lg border">
      {GRANULARITIES.map((g, i) => (
        <button
          key={g}
          type="button"
          aria-pressed={value === g}
          onClick={() => onChange(g)}
          className={cn(
            "px-3 py-1.5 text-sm transition-colors",
            i > 0 && "border-border border-l",
            value === g
              ? "bg-primary text-primary-foreground font-medium"
              : "text-muted-foreground hover:bg-accent hover:text-foreground",
          )}
        >
          {t(`pages.agent.usage.chart.${g}`)}
        </button>
      ))}
    </div>
  )
}

function Swatch({ color }: { color: string }) {
  return (
    <span
      className="h-3.5 w-1 shrink-0 rounded-sm"
      style={{ backgroundColor: color }}
      aria-hidden="true"
    />
  )
}

function Chart({
  buckets,
  order,
  granularity,
}: {
  buckets: Bucket[]
  order: string[]
  granularity: Granularity
}) {
  const { t, i18n } = useTranslation()
  const [active, setActive] = useState<number | null>(null)
  const scale = niceScale(Math.max(...buckets.map((b) => b.total)))
  const every = LABEL_EVERY[granularity]
  const name = (model: string) =>
    model === OTHER ? t("pages.agent.usage.chart.other") : model

  const tipBucket = active === null ? undefined : buckets[active]
  const tipSegments = tipBucket
    ? stackSegments(tipBucket, order).sort((a, b) => b.tokens - a.tokens)
    : []
  // The tooltip sits beside the hovered bar, on the side with more room.
  const tipOnRight = active !== null && active < buckets.length / 2

  return (
    <div onMouseLeave={() => setActive(null)}>
      <div className="flex">
        <div
          className="relative w-12 shrink-0"
          style={{ height: CHART_H }}
          aria-hidden="true"
        >
          {scale.ticks.map((v) => (
            <span
              key={v}
              className="text-muted-foreground absolute right-2 translate-y-1/2 text-[11px] tabular-nums"
              style={{ bottom: `${(v / scale.max) * 100}%` }}
            >
              {axisTokens(v)}
            </span>
          ))}
        </div>

        <div className="relative min-w-0 flex-1" style={{ height: CHART_H }}>
          {scale.ticks.map((v) => (
            <div
              key={v}
              aria-hidden="true"
              className={cn(
                "absolute inset-x-0 border-t",
                v === 0 ? "border-border" : "border-border/40",
              )}
              style={{ bottom: `${(v / scale.max) * 100}%` }}
            />
          ))}

          <div className="absolute inset-0 flex gap-1">
            {buckets.map((b, i) => (
              <div
                key={b.start}
                tabIndex={0}
                aria-label={`${bucketTitle(b, granularity, i18n.language)}: ${fmtInt(b.total)} tokens`}
                onMouseEnter={() => setActive(i)}
                onFocus={() => setActive(i)}
                onBlur={() => setActive(null)}
                className={cn(
                  "flex min-w-0 flex-1 flex-col-reverse rounded-t-[4px] outline-none",
                  active === i && "bg-muted/60",
                )}
              >
                {b.total > 0 && (
                  <div
                    className="flex flex-col-reverse overflow-hidden rounded-t-[4px]"
                    style={{
                      height: `${(b.total / scale.max) * 100}%`,
                      minHeight: 2,
                    }}
                  >
                    {stackSegments(b, order).map((seg) => (
                      <div
                        key={seg.model}
                        // 2px surface gap between stacked segments
                        className="border-card border-t-2 first:border-t-0"
                        style={{
                          height: `${(seg.tokens / b.total) * 100}%`,
                          backgroundColor: seg.color,
                        }}
                      />
                    ))}
                  </div>
                )}
              </div>
            ))}
          </div>

          {tipBucket && tipBucket.total > 0 && (
            <div
              role="status"
              className="bg-popover text-popover-foreground pointer-events-none absolute top-0 z-10 w-56 rounded-lg border p-3 text-sm shadow-md"
              style={
                tipOnRight
                  ? {
                      left: `calc(${((active! + 1) / buckets.length) * 100}% + 8px)`,
                    }
                  : {
                      right: `calc(${((buckets.length - active!) / buckets.length) * 100}% + 8px)`,
                    }
              }
            >
              <p className="mb-2 font-medium">
                {bucketTitle(tipBucket, granularity, i18n.language)}
              </p>
              <ul className="space-y-1.5">
                {tipSegments.map((seg) => (
                  <li key={seg.model} className="flex items-center gap-2">
                    <Swatch color={seg.color} />
                    <span className="min-w-0 flex-1 truncate">
                      {name(seg.model)}
                    </span>
                    <span className="tabular-nums">
                      {compactTokens(seg.tokens)}
                    </span>
                  </li>
                ))}
              </ul>
              <p className="border-border mt-2 flex justify-between border-t pt-2 font-medium">
                <span>{t("pages.agent.usage.chart.total")}</span>
                <span className="tabular-nums">
                  {compactTokens(tipBucket.total)}
                </span>
              </p>
            </div>
          )}
        </div>
      </div>

      <div className="flex gap-1 pl-12" aria-hidden="true">
        {buckets.map((b, i) => (
          <div key={b.start} className="relative h-6 min-w-0 flex-1">
            {(buckets.length - 1 - i) % every === 0 && (
              <span className="text-muted-foreground absolute top-1.5 left-1/2 -translate-x-1/2 text-[11px] whitespace-nowrap">
                {bucketLabel(b, granularity, i18n.language)}
              </span>
            )}
          </div>
        ))}
      </div>
    </div>
  )
}

function Legend({ buckets, order }: { buckets: Bucket[]; order: string[] }) {
  const { t } = useTranslation()
  const colors = new Map<string, string>()
  for (const b of buckets) {
    for (const seg of stackSegments(b, order)) colors.set(seg.model, seg.color)
  }
  const items = [...colors].sort(
    ([a], [b]) =>
      (a === OTHER ? Infinity : order.indexOf(a)) -
      (b === OTHER ? Infinity : order.indexOf(b)),
  )
  return (
    <ul className="mt-2 flex flex-wrap gap-x-4 gap-y-1.5 text-xs">
      {items.map(([model, color]) => (
        <li key={model} className="flex min-w-0 items-center gap-1.5">
          <Swatch color={color} />
          <span className="text-muted-foreground max-w-48 truncate">
            {model === OTHER ? t("pages.agent.usage.chart.other") : model}
          </span>
        </li>
      ))}
    </ul>
  )
}

function Ranking({
  buckets,
  order,
  granularity,
}: {
  buckets: Bucket[]
  order: string[]
  granularity: Granularity
}) {
  const { t } = useTranslation()
  const [showAll, setShowAll] = useState(false)
  const ranking = rankModels(buckets)
  const total = ranking.reduce((sum, r) => sum + r.tokens, 0)
  const rows = showAll ? ranking : ranking.slice(0, RANKING_PREVIEW)

  return (
    <Card className="shadow-none">
      <CardContent className="py-5">
        <h3 className="mb-2 font-medium">
          {t(`pages.agent.usage.ranking.${granularity}`)}
        </h3>
        <ol>
          {rows.map(({ model, tokens }, i) => (
            <li
              key={model}
              className="border-border/50 flex items-center gap-3 border-b py-3 last:border-0"
            >
              <span className="text-muted-foreground w-6 shrink-0 text-right tabular-nums">
                {i + 1}.
              </span>
              <Swatch color={seriesColor(model, order)} />
              <div className="min-w-0 flex-1">
                <p className="truncate font-medium" title={model}>
                  {model}
                </p>
                <p className="text-muted-foreground text-xs tabular-nums">
                  {sharePercent(tokens, total)}
                </p>
              </div>
              <span className="shrink-0 tabular-nums">
                {compactTokens(tokens)}{" "}
                <span className="text-muted-foreground">
                  {t("pages.agent.usage.ranking.tokens")}
                </span>
              </span>
            </li>
          ))}
        </ol>
        {ranking.length > RANKING_PREVIEW && (
          <button
            type="button"
            className="text-muted-foreground hover:text-foreground mt-2 text-sm underline-offset-4 hover:underline"
            onClick={() => setShowAll((v) => !v)}
          >
            {showAll
              ? t("pages.agent.usage.table.show_less")
              : t("pages.agent.usage.table.show_all", {
                  count: ranking.length,
                })}
          </button>
        )}
      </CardContent>
    </Card>
  )
}

/**
 * Tokens per model as a stacked histogram by day, week, or month, with a
 * ranking of the models in the shown window. `order` is the models by size
 * over the whole history; it fixes the colors.
 */
export function ModelUsage({
  daily,
  order,
}: {
  daily: DailyRow[]
  order: string[]
}) {
  const { t } = useTranslation()
  const [granularity, setGranularity] = useState<Granularity>("daily")
  const buckets = buildBuckets(daily, granularity, latestDay(daily))
  const hasUsage = buckets.some((b) => b.total > 0)

  return (
    <div className="space-y-4">
      <Card className="shadow-none">
        <CardContent className="space-y-4 py-5">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <h3 className="font-medium">
              {t("pages.agent.usage.chart.title")}
            </h3>
            <GranularitySelector
              value={granularity}
              onChange={setGranularity}
            />
          </div>
          {hasUsage ? (
            <div>
              <Chart
                key={granularity}
                buckets={buckets}
                order={order}
                granularity={granularity}
              />
              <Legend buckets={buckets} order={order} />
            </div>
          ) : (
            <p className="text-muted-foreground py-10 text-center text-sm">
              {t("pages.agent.usage.chart.empty")}
            </p>
          )}
        </CardContent>
      </Card>
      {hasUsage && (
        <Ranking
          key={granularity}
          buckets={buckets}
          order={order}
          granularity={granularity}
        />
      )}
    </div>
  )
}
