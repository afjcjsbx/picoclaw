import dayjs from "dayjs"
import { afterEach, describe, expect, it } from "vitest"

import i18n from "./index"
import en from "./locales/en.json"
import es from "./locales/es.json"

function flatten(
  value: Record<string, unknown>,
  prefix = "",
): Record<string, string> {
  return Object.fromEntries(
    Object.entries(value).flatMap(([key, entry]) => {
      const path = prefix ? `${prefix}.${key}` : key
      if (typeof entry === "string") return [[path, entry]]
      if (entry && typeof entry === "object" && !Array.isArray(entry)) {
        return Object.entries(flatten(entry as Record<string, unknown>, path))
      }
      throw new Error(`Unexpected locale value at ${path}`)
    }),
  )
}

function placeholders(value: string): string[] {
  return [...value.matchAll(/\{\{\s*([^}]+?)\s*\}\}/g)]
    .map((match) => match[1])
    .sort()
}

describe("Spanish locale", () => {
  afterEach(async () => {
    await i18n.changeLanguage("en")
  })

  it("covers exactly the current English keys with non-empty strings", () => {
    const english = flatten(en)
    const spanish = flatten(es)
    expect(Object.keys(spanish).sort()).toEqual(Object.keys(english).sort())
    for (const [key, value] of Object.entries(spanish)) {
      expect(value.trim(), key).not.toBe("")
    }
  })

  it("preserves every interpolation variable from the English source", () => {
    const spanish = flatten(es)
    for (const [key, value] of Object.entries(flatten(en))) {
      expect(placeholders(spanish[key]), key).toEqual(placeholders(value))
    }
  })

  it("resolves regional Spanish and formats dates in Spanish", async () => {
    await i18n.changeLanguage("es-MX")
    expect(i18n.resolvedLanguage).toBe("es")
    expect(i18n.t("chat.enableCodeWrap")).toBe("Ajustar líneas")
    expect(dayjs("2026-11-06T12:00:00").format("dddd")).toBe("viernes")
  })

  it("retains English fallback for unsupported browser languages", async () => {
    await i18n.changeLanguage("de-DE")
    expect(i18n.resolvedLanguage).toBe("en")
    expect(i18n.t("chat.enableCodeWrap")).toBe("Wrap lines")
    expect(dayjs.locale()).toBe("en")
  })
})
