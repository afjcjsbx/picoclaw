import type { DailyRow, Totals } from "@/api/usage"

export interface TokenCategories {
  freshInput: number
  cacheRead: number
  cacheWrite: number
  answer: number
  reasoning: number
}

/** Split totals into 5 display categories.
 * cache_read + cache_creation are PART of input_tokens.
 * reasoning_tokens is PART of output_tokens. */
export function tokenCategories(t: Totals): TokenCategories {
  const input = t.input_tokens ?? 0
  const output = t.output_tokens ?? 0
  const cacheRead = t.cache_read_tokens ?? 0
  const cacheWrite = t.cache_creation_tokens ?? 0
  const reasoning = t.reasoning_tokens ?? 0
  return {
    freshInput: Math.max(0, input - cacheRead - cacheWrite),
    cacheRead,
    cacheWrite,
    answer: Math.max(0, output - reasoning),
    reasoning,
  }
}

/** Share as percentage with one decimal; "<0.1%" for tiny nonzero. */
export function sharePercent(part: number, total: number): string {
  if (total <= 0) return "0.0%"
  const pct = (part / total) * 100
  if (pct > 0 && pct < 0.1) return "<0.1%"
  return `${pct.toFixed(1)}%`
}

/** Compact token count: 1,234 → "1.2K"; 1,234,567 → "1.2M". */
export function compactTokens(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}K`
  return String(Math.round(n))
}

/** Format cost: undefined/0 → "—"; positive value → "$X.XX". */
export function formatCost(cost: number | undefined): string {
  if (cost === undefined || cost === 0) return "—"
  if (cost < 0.0001) return "<$0.0001"
  if (cost < 0.01) return `$${cost.toFixed(4)}`
  if (cost < 1) return `$${cost.toFixed(3)}`
  return `$${cost.toFixed(2)}`
}

/** Integer with thousands separators. */
export function fmtInt(n: number | undefined): string {
  if (n === undefined) return "—"
  return Math.round(n).toLocaleString("en-US")
}

/** Compact count for chart axes: 8,000,000 → "8M". */
export function axisTokens(n: number): string {
  return compactTokens(n).replace(/\.0(?=[KM]$)/, "")
}

function localDateStr(d: Date): string {
  const y = d.getFullYear()
  const m = String(d.getMonth() + 1).padStart(2, "0")
  const day = String(d.getDate()).padStart(2, "0")
  return `${y}-${m}-${day}`
}

function parseDate(yyyymmdd: string): Date {
  const [y, m, d] = yyyymmdd.split("-").map(Number)
  // Local Date constructor – no timezone conversion, safe to shift
  return new Date(y, m - 1, d)
}

function addDays(yyyymmdd: string, n: number): string {
  const d = parseDate(yyyymmdd)
  d.setDate(d.getDate() + n)
  return localDateStr(d)
}

/**
 * The newest day the chart shows: today here, or the server's latest day when
 * that is later. The server picks days in its own time zone, and a browser
 * behind it must not cut off the server's latest day.
 */
export function latestDay(daily: DailyRow[]): string {
  const lastReported = daily.reduce(
    (max, row) => (row.date > max ? row.date : max),
    "",
  )
  const today = localDateStr(new Date())
  return today > lastReported ? today : lastReported
}

export type Granularity = "daily" | "weekly" | "monthly"

/** Bars per granularity: 30 days, 12 weeks, 12 months. */
export const BUCKET_COUNT: Record<Granularity, number> = {
  daily: 30,
  weekly: 12,
  monthly: 12,
}

/** History to request so every granularity has its whole window. */
export const HISTORY_DAYS = 366

export interface Bucket {
  /** First day of the bucket, YYYY-MM-DD. Weeks start on Monday. */
  start: string
  total: number
  /** Tokens per model. */
  models: Record<string, number>
}

function bucketStart(date: string, g: Granularity): string {
  if (g === "daily") return date
  const d = parseDate(date)
  if (g === "monthly") {
    return localDateStr(new Date(d.getFullYear(), d.getMonth(), 1))
  }
  return addDays(date, -((d.getDay() + 6) % 7))
}

function previousBucket(start: string, g: Granularity): string {
  if (g === "daily") return addDays(start, -1)
  if (g === "weekly") return addDays(start, -7)
  const d = parseDate(start)
  return localDateStr(new Date(d.getFullYear(), d.getMonth() - 1, 1))
}

/**
 * Sum per-model daily rows into the last BUCKET_COUNT[g] buckets ending with
 * the one that holds `today`. Buckets without usage stay empty, so the x axis
 * is continuous. Oldest first.
 */
export function buildBuckets(
  daily: DailyRow[],
  g: Granularity,
  today: string,
): Bucket[] {
  const buckets: Bucket[] = []
  let start = bucketStart(today, g)
  for (let i = 0; i < BUCKET_COUNT[g]; i++) {
    buckets.unshift({ start, total: 0, models: {} })
    start = previousBucket(start, g)
  }

  const byStart = new Map(buckets.map((b) => [b.start, b]))
  for (const row of daily) {
    const bucket = byStart.get(bucketStart(row.date, g))
    if (!bucket) continue
    for (const m of row.models ?? []) {
      const tokens = m.total_tokens ?? 0
      bucket.models[m.model] = (bucket.models[m.model] ?? 0) + tokens
      bucket.total += tokens
    }
  }
  return buckets
}

export interface ModelRank {
  model: string
  tokens: number
}

/** Models that used tokens in the buckets, biggest first. */
export function rankModels(buckets: Bucket[]): ModelRank[] {
  const sums = new Map<string, number>()
  for (const b of buckets) {
    for (const [model, tokens] of Object.entries(b.models)) {
      sums.set(model, (sums.get(model) ?? 0) + tokens)
    }
  }
  return [...sums]
    .filter(([, tokens]) => tokens > 0)
    .map(([model, tokens]) => ({ model, tokens }))
    .sort((a, b) => b.tokens - a.tokens || a.model.localeCompare(b.model))
}

/** Categorical palette slots in index.css. Models past them share "other". */
export const SERIES_COUNT = 8

/** Model name of the segment that folds the models without a palette slot. */
export const OTHER = ""

const OTHER_COLOR = "var(--usage-series-other)"

/**
 * Color of a model. `order` is the models by size over the whole history, so a
 * model keeps its color when the granularity or the window changes.
 */
export function seriesColor(model: string, order: string[]): string {
  const i = order.indexOf(model)
  return i >= 0 && i < SERIES_COUNT
    ? `var(--usage-series-${i + 1})`
    : OTHER_COLOR
}

export interface Segment {
  model: string
  tokens: number
  color: string
}

/** The segments of one bar, bottom first. */
export function stackSegments(bucket: Bucket, order: string[]): Segment[] {
  const palette = order.slice(0, SERIES_COUNT)
  const segments = palette
    .filter((model) => (bucket.models[model] ?? 0) > 0)
    .map((model) => ({
      model,
      tokens: bucket.models[model],
      color: seriesColor(model, order),
    }))
  const other = Object.entries(bucket.models)
    .filter(([model]) => !palette.includes(model))
    .reduce((sum, [, tokens]) => sum + tokens, 0)
  if (other > 0)
    segments.push({ model: OTHER, tokens: other, color: OTHER_COLOR })
  return segments
}

/** A y axis from 0 to a round maximum >= max, with about `count` gridlines. */
export function niceScale(max: number, count = 4) {
  if (max <= 0) return { max: 1, ticks: [0] }
  const raw = max / count
  const magnitude = 10 ** Math.floor(Math.log10(raw))
  const step =
    ([1, 2, 5, 10].find((f) => f * magnitude >= raw) ?? 10) * magnitude
  const top = Math.ceil(max / step) * step
  const ticks: number[] = []
  for (let i = 0; i * step <= top; i++) ticks.push(i * step)
  return { max: top, ticks }
}

/** Short x axis label of a bucket. */
export function bucketLabel(
  bucket: Bucket,
  g: Granularity,
  locale?: string,
): string {
  const opts: Intl.DateTimeFormatOptions =
    g === "monthly" ? { month: "short" } : { month: "short", day: "numeric" }
  return new Intl.DateTimeFormat(locale, opts).format(parseDate(bucket.start))
}

/** Tooltip title of a bucket: a day, a week range, or a month. */
export function bucketTitle(
  bucket: Bucket,
  g: Granularity,
  locale?: string,
): string {
  const start = parseDate(bucket.start)
  if (g === "weekly") {
    const fmt = new Intl.DateTimeFormat(locale, { dateStyle: "medium" })
    return `${fmt.format(start)} – ${fmt.format(parseDate(addDays(bucket.start, 6)))}`
  }
  const opts: Intl.DateTimeFormatOptions =
    g === "monthly" ? { month: "long", year: "numeric" } : { dateStyle: "long" }
  return new Intl.DateTimeFormat(locale, opts).format(start)
}
