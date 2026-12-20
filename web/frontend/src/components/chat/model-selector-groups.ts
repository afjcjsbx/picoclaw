import type { ModelInfo, ModelProviderOption } from "@/api/models"
import {
  type ProviderCatalogEntry,
  getCanonicalProviderKey,
  getProviderCatalogMap,
} from "@/components/models/provider-registry"

export type ProviderSummary = Pick<
  ProviderCatalogEntry,
  "key" | "label" | "iconSlug" | "domain"
>

export interface ProviderModelGroup {
  provider: ProviderSummary
  models: ModelInfo[]
}

const UNKNOWN_PROVIDER_KEY = "__unknown__"

export function groupModelsByProvider(
  models: ModelInfo[],
  providerOptions: ModelProviderOption[],
  unknownProviderLabel: string,
): ProviderModelGroup[] {
  const providerMap = getProviderCatalogMap(providerOptions)
  const groups = new Map<string, ProviderModelGroup>()
  for (const model of models) {
    const canonicalKey = getCanonicalProviderKey(
      model.provider,
      providerOptions,
    )
    const catalogEntry = canonicalKey
      ? providerMap.get(canonicalKey)
      : undefined
    const groupKey = canonicalKey || UNKNOWN_PROVIDER_KEY
    let group = groups.get(groupKey)
    if (!group) {
      const rawProvider = model.provider?.trim()
      group = {
        provider: {
          key: canonicalKey || UNKNOWN_PROVIDER_KEY,
          label: catalogEntry?.label || rawProvider || unknownProviderLabel,
          iconSlug: catalogEntry?.iconSlug,
          domain: catalogEntry?.domain,
        },
        models: [],
      }
      groups.set(groupKey, group)
    }
    group.models.push(model)
  }
  return [...groups.values()].sort((a, b) =>
    a.provider.label.localeCompare(b.provider.label),
  )
}
