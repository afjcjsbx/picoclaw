import { launcherFetch } from "@/api/http"

export interface ModelUsage {
  model: string
  requests: number
  turns: number
  input_tokens: number
  output_tokens: number
  total_tokens: number
  cache_read_tokens?: number
  cache_creation_tokens?: number
  cost_usd?: number
}

export interface UsageTotals {
  requests: number
  turns: number
  input_tokens: number
  output_tokens: number
  total_tokens: number
  cache_read_tokens?: number
  cache_creation_tokens?: number
  cost_usd?: number
}

export interface UsageBucket {
  key: string
  requests: number
  turns: number
  input_tokens: number
  output_tokens: number
  total_tokens: number
  cache_read_tokens?: number
  cache_creation_tokens?: number
  cost_usd?: number
  models: ModelUsage[]
}

export interface UsageReport extends UsageTotals {
  models: ModelUsage[]
  days: UsageBucket[]
  weeks: UsageBucket[]
  months: UsageBucket[]
}

export async function getUsage(
  signal?: AbortSignal,
): Promise<UsageReport> {
  const res = await launcherFetch("/api/usage", { signal })
  if (!res.ok) {
    throw new Error(`Failed to fetch usage: ${res.status}`)
  }
  return res.json()
}