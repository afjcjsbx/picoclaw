import { describe, expect, it } from "vitest"

import { EMPTY_FORM, buildFormFromConfig } from "./form-model"

describe("buildFormFromConfig auxiliary models", () => {
  it("reads compaction, vision and subagent model names", () => {
    const form = buildFormFromConfig({
      agents: {
        defaults: {
          auxiliary: {
            compaction: "cheap-model",
            vision: "vision-model",
            subagent: "subagent-model",
          },
        },
      },
    })

    expect(form.auxiliaryCompaction).toBe("cheap-model")
    expect(form.auxiliaryVision).toBe("vision-model")
    expect(form.auxiliarySubagent).toBe("subagent-model")
  })

  it("defaults missing auxiliary slots to empty", () => {
    const form = buildFormFromConfig({
      agents: { defaults: {} },
    })

    expect(form.auxiliaryCompaction).toBe(EMPTY_FORM.auxiliaryCompaction)
    expect(form.auxiliaryVision).toBe(EMPTY_FORM.auxiliaryVision)
    expect(form.auxiliarySubagent).toBe(EMPTY_FORM.auxiliarySubagent)
  })

  it("ignores non-string auxiliary values", () => {
    const form = buildFormFromConfig({
      agents: {
        defaults: {
          auxiliary: {
            compaction: 42,
            vision: ["not-a-model"],
            subagent: { name: "not-a-model" },
          },
        },
      },
    })

    expect(form.auxiliaryCompaction).toBe("")
    expect(form.auxiliaryVision).toBe("")
    expect(form.auxiliarySubagent).toBe("")
  })
})
