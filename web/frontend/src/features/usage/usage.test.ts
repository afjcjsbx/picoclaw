import { describe, expect, it } from "vitest"

import type { DailyRow } from "@/api/usage"

import {
  OTHER,
  axisTokens,
  bucketTitle,
  buildBuckets,
  compactTokens,
  fmtInt,
  formatCost,
  latestDay,
  niceScale,
  rankModels,
  sharePercent,
  stackSegments,
  tokenCategories,
} from "./usage"

describe("tokenCategories", () => {
  it("computes fresh input = input minus cache tokens", () => {
    const cats = tokenCategories({
      input_tokens: 1000,
      output_tokens: 200,
      cache_read_tokens: 400,
      cache_creation_tokens: 100,
      reasoning_tokens: 50,
    })
    expect(cats.freshInput).toBe(500)
    expect(cats.cacheRead).toBe(400)
    expect(cats.cacheWrite).toBe(100)
    expect(cats.answer).toBe(150)
    expect(cats.reasoning).toBe(50)
  })

  it("clamps freshInput and answer to 0 when cache exceeds input", () => {
    const cats = tokenCategories({
      input_tokens: 100,
      output_tokens: 10,
      cache_read_tokens: 60,
      cache_creation_tokens: 60,
      reasoning_tokens: 20,
    })
    expect(cats.freshInput).toBe(0)
    expect(cats.answer).toBe(0)
  })

  it("handles missing optional fields", () => {
    const cats = tokenCategories({ input_tokens: 500, output_tokens: 100 })
    expect(cats.freshInput).toBe(500)
    expect(cats.cacheRead).toBe(0)
    expect(cats.cacheWrite).toBe(0)
    expect(cats.answer).toBe(100)
    expect(cats.reasoning).toBe(0)
  })

  it("handles empty totals", () => {
    const cats = tokenCategories({})
    expect(cats.freshInput).toBe(0)
    expect(cats.answer).toBe(0)
  })
})

describe("sharePercent", () => {
  it("returns one decimal", () => {
    expect(sharePercent(1, 3)).toBe("33.3%")
    expect(sharePercent(500, 1000)).toBe("50.0%")
  })

  it("returns <0.1% for tiny nonzero", () => {
    expect(sharePercent(1, 10_000)).toBe("<0.1%")
  })

  it("returns 0.0% when total is 0", () => {
    expect(sharePercent(0, 0)).toBe("0.0%")
  })
})

describe("compactTokens", () => {
  it("formats millions", () => {
    expect(compactTokens(1_234_567)).toBe("1.2M")
    expect(compactTokens(10_000_000)).toBe("10.0M")
  })

  it("formats thousands", () => {
    expect(compactTokens(1_234)).toBe("1.2K")
    expect(compactTokens(999_900)).toBe("999.9K")
  })

  it("passes through small counts", () => {
    expect(compactTokens(999)).toBe("999")
    expect(compactTokens(0)).toBe("0")
  })
})

describe("formatCost", () => {
  it("returns dash for undefined or 0", () => {
    expect(formatCost(undefined)).toBe("—")
    expect(formatCost(0)).toBe("—")
  })

  it("formats tiny cost", () => {
    expect(formatCost(0.00001)).toBe("<$0.0001")
  })

  it("formats sub-cent costs with 4 decimals", () => {
    expect(formatCost(0.0042)).toBe("$0.0042")
  })

  it("formats sub-dollar costs with 3 decimals", () => {
    expect(formatCost(0.125)).toBe("$0.125")
  })

  it("formats dollar+ costs with 2 decimals", () => {
    expect(formatCost(1.5)).toBe("$1.50")
    expect(formatCost(12.34)).toBe("$12.34")
  })
})

describe("fmtInt", () => {
  it("formats with thousands separators", () => {
    expect(fmtInt(1_234_567)).toBe("1,234,567")
  })

  it("returns dash for undefined", () => {
    expect(fmtInt(undefined)).toBe("—")
  })
})

const row = (date: string, ...models: [string, number][]): DailyRow => ({
  date,
  models: models.map(([model, total_tokens]) => ({ model, total_tokens })),
})

describe("latestDay", () => {
  it("keeps a reported day that is ahead of the browser's today", () => {
    expect(latestDay([row("2999-01-02")])).toBe("2999-01-02")
  })

  it("falls back to today", () => {
    const d = new Date()
    const today = [
      d.getFullYear(),
      String(d.getMonth() + 1).padStart(2, "0"),
      String(d.getDate()).padStart(2, "0"),
    ].join("-")
    expect(latestDay([])).toBe(today)
  })
})

describe("buildBuckets", () => {
  // 2026-12-02 is a Wednesday.
  const today = "2026-12-02"

  it("makes one continuous bucket per day, ending today", () => {
    const b = buildBuckets([row("2026-12-01", ["a", 5])], "daily", today)
    expect(b).toHaveLength(30)
    expect(b[29].start).toBe("2026-12-02")
    expect(b[28]).toMatchObject({ start: "2026-12-01", total: 5 })
    expect(b[0].start).toBe("2026-11-03")
  })

  it("groups weeks from Monday and drops rows before the window", () => {
    const b = buildBuckets(
      [
        row("2026-11-29", ["a", 1]), // Sunday, previous week
        row("2026-11-30", ["a", 2], ["b", 4]), // Monday
        row("2026-12-02", ["a", 8]),
        row("2025-01-01", ["a", 99]), // far before 12 weeks
      ],
      "weekly",
      today,
    )
    expect(b).toHaveLength(12)
    expect(b[11]).toMatchObject({
      start: "2026-11-30",
      total: 14,
      models: { a: 10, b: 4 },
    })
    expect(b[10]).toMatchObject({ start: "2026-11-23", total: 1 })
    expect(b.reduce((n, x) => n + x.total, 0)).toBe(15)
  })

  it("groups months across a year boundary", () => {
    const b = buildBuckets(
      [row("2026-01-31", ["a", 3]), row("2025-12-31", ["a", 100])],
      "monthly",
      "2026-12-02",
    )
    expect(b).toHaveLength(12)
    expect(b[0]).toMatchObject({ start: "2026-01-01", total: 3 })
    expect(b[11].start).toBe("2026-12-01")
    expect(buildBuckets([], "monthly", "2026-02-10")[0].start).toBe(
      "2025-03-01",
    )
  })
})

describe("rankModels", () => {
  it("sums across buckets, biggest first, without empty models", () => {
    const b = buildBuckets(
      [
        row("2026-12-01", ["a", 1], ["b", 5], ["z", 0]),
        row("2026-12-02", ["a", 7]),
      ],
      "daily",
      "2026-12-02",
    )
    expect(rankModels(b)).toEqual([
      { model: "a", tokens: 8 },
      { model: "b", tokens: 5 },
    ])
  })
})

describe("stackSegments", () => {
  it("orders by palette slot and folds models past the palette", () => {
    const order = ["m1", "m2", "m3", "m4", "m5", "m6", "m7", "m8", "m9", "m10"]
    const bucket = {
      start: "2026-12-02",
      total: 0,
      models: { m2: 2, m1: 1, m9: 4, m10: 8 },
    }
    expect(stackSegments(bucket, order)).toEqual([
      { model: "m1", tokens: 1, color: "var(--usage-series-1)" },
      { model: "m2", tokens: 2, color: "var(--usage-series-2)" },
      { model: OTHER, tokens: 12, color: "var(--usage-series-other)" },
    ])
  })

  it("puts a model missing from the order in other", () => {
    const bucket = { start: "x", total: 0, models: { new: 3 } }
    expect(stackSegments(bucket, ["old"])).toEqual([
      { model: OTHER, tokens: 3, color: "var(--usage-series-other)" },
    ])
  })
})

describe("niceScale", () => {
  it("rounds the top up to a round tick", () => {
    expect(niceScale(32_000_000)).toEqual({
      max: 40_000_000,
      ticks: [0, 10_000_000, 20_000_000, 30_000_000, 40_000_000],
    })
    expect(niceScale(7).ticks).toEqual([0, 2, 4, 6, 8])
  })

  it("survives an empty chart", () => {
    expect(niceScale(0)).toEqual({ max: 1, ticks: [0] })
  })
})

describe("axisTokens", () => {
  it("drops a trailing .0", () => {
    expect(axisTokens(8_000_000)).toBe("8M")
    expect(axisTokens(1_500)).toBe("1.5K")
    expect(axisTokens(0)).toBe("0")
  })
})

describe("bucketTitle", () => {
  it("names a week by its first and last day", () => {
    const [b] = buildBuckets([], "weekly", "2026-12-02").slice(-1)
    expect(bucketTitle(b, "weekly", "en-US")).toBe("Nov 30, 2026 – Dec 6, 2026")
    expect(bucketTitle(b, "daily", "en-US")).toBe("November 30, 2026")
    expect(bucketTitle(b, "monthly", "en-US")).toBe("November 2026")
  })
})
