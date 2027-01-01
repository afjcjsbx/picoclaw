import { useQuery } from "@tanstack/react-query"
import { useEffect, useRef } from "react"

import { getActiveSubagents } from "@/api/subagents"

const ACTIVE_SUBAGENTS_POLL_MS = 1200

/**
 * Polls live subagent status for the active chat. Polling stays on while the
 * session is running or while background subagents are still alive, so spawns
 * show up without keeping a request loop alive when the chat is idle.
 */
export function useActiveSubagents(sessionId: string, isRunning: boolean) {
  const chatId = sessionId ? `pico:${sessionId}` : ""
  const query = useQuery({
    queryKey: ["agents", "subagents", "active", chatId],
    queryFn: () => getActiveSubagents(chatId),
    enabled: chatId !== "",
    refetchInterval: (queryState) => {
      const activeCount = queryState.state.data?.active.length ?? 0
      return isRunning || activeCount > 0 ? ACTIVE_SUBAGENTS_POLL_MS : false
    },
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: true,
  })

  const refetchRef = useRef(query.refetch)
  useEffect(() => {
    refetchRef.current = query.refetch
  }, [query.refetch])
  useEffect(() => {
    if (isRunning && chatId) {
      void refetchRef.current()
    }
  }, [chatId, isRunning])

  return {
    active: query.data?.active ?? [],
    recent: query.data?.recent ?? [],
    runtimeAvailable: query.data?.runtime_available ?? false,
    isLoading: query.isLoading,
    hasError: query.error != null,
  }
}
