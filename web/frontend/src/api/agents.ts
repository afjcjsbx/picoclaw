import { launcherFetch } from "@/api/http"

export interface AgentDefinition {
  id: string
  name?: string
  default: boolean
  implicit?: boolean
  workspace: string
  model?: string
  model_fallbacks?: string[]
  allow_agents: string[]
}

export interface AgentRoster {
  agents: AgentDefinition[]
  configured: boolean
}

export async function getAgents(): Promise<AgentRoster> {
  const res = await launcherFetch("/api/agents")
  if (!res.ok) {
    throw new Error(`Failed to fetch agents: ${res.status}`)
  }
  return res.json()
}
