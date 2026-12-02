import { getDefaultStore } from "jotai"
import { toast } from "sonner"

import {
  type SessionHistoryPage,
  loadSessionMessages,
  mergeHistoryMessages,
} from "@/features/chat/history"
import {
  type PicoMessage,
  handlePicoActivityMessage,
  handlePicoMessage,
} from "@/features/chat/protocol"
import { clearsConversationHistory } from "@/features/chat/slash-commands"
import {
  agentIdFromSessionId,
  clearStoredSessionId,
  generateSessionId,
  readStoredSessionId,
} from "@/features/chat/state"
import {
  buildPicoSocketUrl,
  invalidateSocket,
  isCurrentSocket,
} from "@/features/chat/websocket"
import i18n from "@/i18n"
import {
  type ChatAttachment,
  type ChatMessage,
  type ChatStoreState,
  chatAtom,
  clearSessionRunning,
  composerFocusSignalAtom,
  getChatState,
  getSessionAgentId,
  initializeSplitSessionState,
  markSessionRead,
  setSessionAgentId,
  setSessionRunning,
  splitConversationsAtom,
  splitSessionStatesAtom,
  updateChatStore,
  updateSplitSessionState,
} from "@/store/chat"
import { type GatewayState, gatewayAtom } from "@/store/gateway"

const store = getDefaultStore()

let wsRef: WebSocket | null = null
let isConnecting = false
let msgIdCounter = 0
let sessionSwitchGeneration = 0
let activeSessionIdRef = getChatState().activeSessionId
let initialized = false
let unsubscribeGateway: (() => void) | null = null
let hydratePromise: Promise<void> | null = null
let connectionGeneration = 0
let reconnectTimer: number | null = null
let reconnectAttempts = 0
let shouldMaintainConnection = false
let isLoadingOlderHistory = false
const splitConnections = new Map<
  string,
  {
    socket: WebSocket | null
    timer: number | null
    attempts: number
    generation: number
    connecting: boolean
  }
>()
let unsubscribeChat: (() => void) | null = null
let unsubscribeSplitConversations: (() => void) | null = null
let lastSplitSyncKey = ""

let activityWsRef: WebSocket | null = null
let activityConnecting = false
let activityGeneration = 0
let activityReconnectTimer: number | null = null
let activityReconnectAttempts = 0
let onlineListener: (() => void) | null = null

const RECONNECT_BASE_DELAY_MS = 1000
const RECONNECT_MAX_DELAY_MS = 5000
const RECONNECT_JITTER_RATIO = 0.25

function reconnectDelay(attempts: number): number {
  const capped = Math.min(
    RECONNECT_BASE_DELAY_MS * 2 ** attempts,
    RECONNECT_MAX_DELAY_MS,
  )
  const jitter = capped * RECONNECT_JITTER_RATIO
  return Math.round(capped - jitter + Math.random() * jitter * 2)
}

function clearReconnectTimer() {
  if (reconnectTimer !== null) {
    window.clearTimeout(reconnectTimer)
    reconnectTimer = null
  }
}

function clearActivityReconnectTimer() {
  if (activityReconnectTimer !== null) {
    window.clearTimeout(activityReconnectTimer)
    activityReconnectTimer = null
  }
}

function isCurrentActivitySocket(socket: WebSocket, generation: number) {
  return (
    initialized &&
    activityWsRef === socket &&
    activityGeneration === generation &&
    store.get(gatewayAtom).status === "running"
  )
}

function closeActivitySocket() {
  activityGeneration += 1
  clearActivityReconnectTimer()
  const socket = activityWsRef
  activityWsRef = null
  activityConnecting = false
  invalidateSocket(socket)
  clearSessionRunning()
}

function scheduleActivityReconnect() {
  if (
    !initialized ||
    store.get(gatewayAtom).status !== "running" ||
    activityReconnectTimer !== null
  ) {
    return
  }

  const delay = reconnectDelay(activityReconnectAttempts)
  activityReconnectAttempts += 1
  activityReconnectTimer = window.setTimeout(() => {
    activityReconnectTimer = null
    connectActivitySocket()
  }, delay)
}

function connectActivitySocket() {
  if (
    !initialized ||
    store.get(gatewayAtom).status !== "running" ||
    activityConnecting
  ) {
    return
  }

  if (activityWsRef) {
    if (activityWsRef.readyState < WebSocket.CLOSING) {
      return
    }
    activityWsRef = null
  }

  activityConnecting = true
  const generation = ++activityGeneration

  try {
    const wsScheme = window.location.protocol === "https:" ? "wss:" : "ws:"
    const socket = new WebSocket(
      `${wsScheme}//${window.location.host}/pico/ws?all_sessions=1`,
    )
    activityWsRef = socket

    socket.onopen = () => {
      if (!isCurrentActivitySocket(socket, generation)) return
      activityConnecting = false
      activityReconnectAttempts = 0
    }

    socket.onmessage = (event) => {
      if (!isCurrentActivitySocket(socket, generation)) return
      try {
        handlePicoActivityMessage(JSON.parse(event.data) as PicoMessage)
      } catch {
        console.warn("Non-JSON message from pico activity:", event.data)
      }
    }

    socket.onclose = () => {
      if (!isCurrentActivitySocket(socket, generation)) return
      activityWsRef = null
      activityConnecting = false
      clearSessionRunning(
        wsRef?.readyState === WebSocket.OPEN ? activeSessionIdRef : undefined,
      )
      scheduleActivityReconnect()
    }

    socket.onerror = () => {
      if (!isCurrentActivitySocket(socket, generation)) return
      activityWsRef = null
      activityConnecting = false
      clearSessionRunning(
        wsRef?.readyState === WebSocket.OPEN ? activeSessionIdRef : undefined,
      )
      invalidateSocket(socket)
      scheduleActivityReconnect()
    }
  } catch (error) {
    activityConnecting = false
    console.error("Failed to connect to pico activity stream:", error)
    scheduleActivityReconnect()
  }
}

function syncActivityConnection() {
  if (!initialized || store.get(gatewayAtom).status !== "running") {
    closeActivitySocket()
    return
  }
  connectActivitySocket()
}

function clearRunningForClosedSocket(sessionId: string) {
  if (activityWsRef?.readyState === WebSocket.OPEN) {
    return
  }
  setSessionRunning(sessionId, false)
}

function shouldReconnectFor(generation: number, sessionId: string): boolean {
  return (
    shouldMaintainConnection &&
    generation === connectionGeneration &&
    sessionId === activeSessionIdRef &&
    store.get(gatewayAtom).status === "running"
  )
}

function scheduleReconnect(generation: number, sessionId: string) {
  if (!shouldReconnectFor(generation, sessionId) || reconnectTimer !== null) {
    return
  }

  const delay = reconnectDelay(reconnectAttempts)
  reconnectAttempts += 1
  reconnectTimer = window.setTimeout(() => {
    reconnectTimer = null
    if (!shouldReconnectFor(generation, sessionId)) {
      return
    }
    void connectChat()
  }, delay)
}

function reconnectNow() {
  if (!initialized || store.get(gatewayAtom).status !== "running") {
    return
  }

  reconnectAttempts = 0
  activityReconnectAttempts = 0
  clearReconnectTimer()
  clearActivityReconnectTimer()

  for (const connection of splitConnections.values()) {
    connection.attempts = 0
    if (connection.timer !== null) {
      window.clearTimeout(connection.timer)
      connection.timer = null
    }
    if (
      connection.socket &&
      connection.socket.readyState >= WebSocket.CLOSING
    ) {
      connection.socket = null
    }
  }

  // The socket may still look open after a sleep/network switch, so refetch
  // history even when no reconnect is needed.
  void resyncSessionHistory(activeSessionIdRef, () => {
    return getChatState().activeSessionId === activeSessionIdRef
  })
  for (const [sessionId, connection] of splitConnections) {
    void resyncSessionHistory(sessionId, () => {
      return splitConnections.get(sessionId) === connection
    })
  }

  void connectChat()
  for (const [sessionId, connection] of splitConnections) {
    void connectSplitSession(sessionId, connection)
  }
  connectActivitySocket()
}

function needsActiveSessionHydration(): boolean {
  const state = getChatState()
  const storedSessionId = readStoredSessionId()

  return Boolean(
    storedSessionId &&
    storedSessionId === state.activeSessionId &&
    !state.hasHydratedActiveSession,
  )
}

function setActiveSessionId(sessionId: string, patch: Partial<ChatStoreState>) {
  const activeAgentId = patch.activeAgentId ?? agentIdFromSessionId(sessionId)
  activeSessionIdRef = sessionId
  markSessionRead(sessionId)
  setSessionAgentId(sessionId, activeAgentId)
  updateChatStore({ ...patch, activeSessionId: sessionId, activeAgentId })
}

function splitSessionIds(): Set<string> {
  const activeSessionId = getChatState().activeSessionId
  return new Set(
    store
      .get(splitConversationsAtom)
      .find((group) => group.includes(activeSessionId))
      ?.filter((sessionId) => sessionId !== activeSessionId) ?? [],
  )
}

function isManagedSplitSession(sessionId: string): boolean {
  return splitSessionIds().has(sessionId) || sessionId === activeSessionIdRef
}

function mergeHistoryPage(
  page: SessionHistoryPage,
  previous: { messages: ChatMessage[]; historyStart: number },
) {
  const historyStart =
    previous.messages.length > 0
      ? Math.min(previous.historyStart, page.start)
      : page.start

  return {
    messages: mergeHistoryMessages(page.messages, previous.messages),
    historyStart,
    hasMoreHistory: historyStart > 0,
    ...(page.contextUsage ? { contextUsage: page.contextUsage } : {}),
  }
}

function cachedSessionMessages(sessionId: string): ChatMessage[] | undefined {
  if (getChatState().activeSessionId === sessionId) {
    return getChatState().messages
  }
  return store.get(splitSessionStatesAtom)[sessionId]?.messages
}

// Reconnects can miss messages sent while the socket was down. Refetch the
// newest history page and merge it into the cached messages so a final answer
// produced during the drop is not lost.
async function resyncSessionHistory(
  sessionId: string,
  isStillCurrent: () => boolean,
) {
  // A fresh session has nothing to resync and no server-side history yet.
  if ((cachedSessionMessages(sessionId)?.length ?? 0) === 0) {
    return
  }

  try {
    const page = await loadSessionMessages(sessionId)
    if (!isStillCurrent()) {
      return
    }

    if (getChatState().activeSessionId === sessionId) {
      updateChatStore((prev) =>
        prev.activeSessionId === sessionId
          ? mergeHistoryPage(page, prev)
          : prev,
      )
      return
    }

    updateSplitSessionState(sessionId, (prev) => mergeHistoryPage(page, prev))
  } catch (error) {
    console.error("Failed to resync session history:", error)
  }
}

function isCurrentSplitConnection(
  sessionId: string,
  connection: { socket: WebSocket | null; generation: number },
  socket: WebSocket,
  generation: number,
): boolean {
  return (
    splitConnections.get(sessionId) === connection &&
    connection.socket === socket &&
    connection.generation === generation &&
    isManagedSplitSession(sessionId) &&
    store.get(gatewayAtom).status === "running"
  )
}

function closeSplitConnection(sessionId: string) {
  const connection = splitConnections.get(sessionId)
  if (!connection) return
  splitConnections.delete(sessionId)
  connection.generation += 1
  if (connection.timer !== null) {
    window.clearTimeout(connection.timer)
  }
  connection.connecting = false
  invalidateSocket(connection.socket)
}

function scheduleSplitReconnect(
  sessionId: string,
  connection: NonNullable<ReturnType<typeof splitConnections.get>>,
) {
  if (
    splitConnections.get(sessionId) !== connection ||
    !isManagedSplitSession(sessionId) ||
    store.get(gatewayAtom).status !== "running" ||
    connection.timer !== null
  ) {
    return
  }

  const delay = reconnectDelay(connection.attempts)
  connection.attempts += 1
  connection.timer = window.setTimeout(() => {
    connection.timer = null
    void connectSplitSession(sessionId, connection)
  }, delay)
}

function attachSplitSocket(
  sessionId: string,
  connection: NonNullable<ReturnType<typeof splitConnections.get>>,
  socket: WebSocket,
  generation: number,
  setCurrentSocket = true,
) {
  connection.socket = socket
  connection.connecting = false
  if (setCurrentSocket && sessionId === activeSessionIdRef) {
    wsRef = socket
    isConnecting = socket.readyState === WebSocket.CONNECTING
    updateChatStore({
      connectionState:
        socket.readyState === WebSocket.OPEN ? "connected" : "connecting",
    })
  }

  socket.onmessage = (event) => {
    if (!isCurrentSplitConnection(sessionId, connection, socket, generation)) {
      return
    }
    try {
      handlePicoMessage(JSON.parse(event.data) as PicoMessage, sessionId)
    } catch {
      console.warn("Non-JSON message from pico:", event.data)
    }
  }

  socket.onopen = () => {
    if (!isCurrentSplitConnection(sessionId, connection, socket, generation)) {
      return
    }
    connection.attempts = 0
    if (sessionId === activeSessionIdRef) {
      wsRef = socket
      isConnecting = false
      reconnectAttempts = 0
      updateChatStore({ connectionState: "connected" })
    }
    void resyncSessionHistory(sessionId, () =>
      isCurrentSplitConnection(sessionId, connection, socket, generation),
    )
  }

  socket.onclose = () => {
    if (!isCurrentSplitConnection(sessionId, connection, socket, generation)) {
      return
    }
    connection.socket = null
    if (sessionId === activeSessionIdRef) {
      wsRef = null
      isConnecting = false
      updateChatStore({
        connectionState: "disconnected",
        isTyping: false,
        isCompacting: false,
      })
    }
    clearRunningForClosedSocket(sessionId)
    scheduleSplitReconnect(sessionId, connection)
  }

  socket.onerror = () => {
    if (!isCurrentSplitConnection(sessionId, connection, socket, generation)) {
      return
    }
    connection.socket = null
    if (sessionId === activeSessionIdRef) {
      wsRef = null
      isConnecting = false
      updateChatStore({ connectionState: "error" })
    }
    clearRunningForClosedSocket(sessionId)
    invalidateSocket(socket)
    scheduleSplitReconnect(sessionId, connection)
  }
}

async function connectSplitSession(
  sessionId: string,
  connection: NonNullable<ReturnType<typeof splitConnections.get>>,
) {
  if (
    splitConnections.get(sessionId) !== connection ||
    !isManagedSplitSession(sessionId) ||
    store.get(gatewayAtom).status !== "running" ||
    connection.socket ||
    connection.connecting
  ) {
    return
  }

  connection.connecting = true
  if (
    connection.generation === 0 &&
    !store.get(splitSessionStatesAtom)[sessionId]
  ) {
    try {
      const history = await loadSessionMessages(sessionId)
      if (splitConnections.get(sessionId) !== connection) return
      initializeSplitSessionState(sessionId, history)
    } catch (error) {
      console.error("Failed to load split conversation history:", error)
      if (splitConnections.get(sessionId) !== connection) return
      initializeSplitSessionState(sessionId, {
        messages: [],
        start: 0,
        hasMore: false,
      })
    }
  }

  if (
    splitConnections.get(sessionId) !== connection ||
    !isManagedSplitSession(sessionId) ||
    store.get(gatewayAtom).status !== "running"
  ) {
    connection.connecting = false
    return
  }

  const agentId =
    store.get(splitSessionStatesAtom)[sessionId]?.agentId ||
    getSessionAgentId(sessionId) ||
    agentIdFromSessionId(sessionId)
  setSessionAgentId(sessionId, agentId)

  const generation = ++connection.generation
  try {
    const socket = new WebSocket(buildPicoSocketUrl(sessionId, agentId))
    attachSplitSocket(sessionId, connection, socket, generation)
  } catch (error) {
    connection.connecting = false
    console.error("Failed to connect split conversation:", error)
    scheduleSplitReconnect(sessionId, connection)
  }
}

function syncSplitConnections() {
  const targets =
    store.get(gatewayAtom).status === "running"
      ? splitSessionIds()
      : new Set<string>()
  const key = `${store.get(gatewayAtom).status}:${getChatState().activeSessionId}:${[...targets].sort().join(",")}`
  if (key === lastSplitSyncKey) return
  lastSplitSyncKey = key

  for (const sessionId of splitConnections.keys()) {
    if (
      !targets.has(sessionId) &&
      !(
        store.get(gatewayAtom).status === "running" &&
        sessionId === getChatState().activeSessionId
      )
    ) {
      closeSplitConnection(sessionId)
    }
  }
  for (const sessionId of targets) {
    if (splitConnections.has(sessionId)) continue
    const connection = {
      socket: null,
      timer: null,
      attempts: 0,
      generation: 0,
      connecting: false,
    }
    splitConnections.set(sessionId, connection)
    void connectSplitSession(sessionId, connection)
  }
}

function disconnectChatInternal({
  clearDesiredConnection,
}: {
  clearDesiredConnection: boolean
}) {
  connectionGeneration += 1
  clearReconnectTimer()

  if (clearDesiredConnection) {
    shouldMaintainConnection = false
  }

  const socket = wsRef
  wsRef = null
  isConnecting = false

  const activeSplitConnection = splitConnections.get(activeSessionIdRef)
  if (
    activeSplitConnection &&
    (!socket || activeSplitConnection.socket === socket)
  ) {
    closeSplitConnection(activeSessionIdRef)
  } else {
    invalidateSocket(socket)
  }

  updateChatStore({
    connectionState: "disconnected",
    isTyping: false,
    isCompacting: false,
  })
}

function demoteActiveSocket(sessionId: string): boolean {
  const socket = wsRef
  if (!socket || socket.readyState >= WebSocket.CLOSING) return false

  const existing = splitConnections.get(sessionId)
  if (existing && existing.socket !== socket) return false

  clearReconnectTimer()
  connectionGeneration += 1
  isConnecting = false
  wsRef = null

  if (existing) return true

  const connection = {
    socket,
    timer: null,
    attempts: 0,
    generation: 1,
    connecting: false,
  }
  splitConnections.set(sessionId, connection)
  attachSplitSocket(sessionId, connection, socket, connection.generation, false)
  return true
}

export async function connectChat() {
  if (
    store.get(gatewayAtom).status !== "running" ||
    needsActiveSessionHydration()
  ) {
    return
  }

  if (
    isConnecting ||
    (wsRef &&
      (wsRef.readyState === WebSocket.OPEN ||
        wsRef.readyState === WebSocket.CONNECTING))
  ) {
    return
  }

  const activeSplitConnection = splitConnections.get(activeSessionIdRef)
  if (activeSplitConnection) {
    if (
      activeSplitConnection.socket &&
      activeSplitConnection.socket.readyState < WebSocket.CLOSING
    ) {
      wsRef = activeSplitConnection.socket
      isConnecting = wsRef.readyState === WebSocket.CONNECTING
      updateChatStore({
        connectionState:
          wsRef.readyState === WebSocket.OPEN ? "connected" : "connecting",
      })
      return
    }
    activeSplitConnection.socket = null
    if (activeSplitConnection.timer === null) {
      void connectSplitSession(activeSessionIdRef, activeSplitConnection)
    }
    return
  }

  const generation = connectionGeneration + 1
  connectionGeneration = generation
  isConnecting = true
  clearReconnectTimer()
  updateChatStore({ connectionState: "connecting" })

  try {
    const sessionId = activeSessionIdRef

    if (generation !== connectionGeneration) {
      isConnecting = false
      return
    }

    const socket = new WebSocket(
      buildPicoSocketUrl(sessionId, getChatState().activeAgentId),
    )

    if (generation !== connectionGeneration) {
      isConnecting = false
      invalidateSocket(socket)
      return
    }

    socket.onopen = () => {
      if (
        !isCurrentSocket({
          socket,
          currentSocket: wsRef,
          generation,
          currentGeneration: connectionGeneration,
          sessionId,
          currentSessionId: activeSessionIdRef,
        })
      ) {
        return
      }
      updateChatStore({ connectionState: "connected" })
      isConnecting = false
      reconnectAttempts = 0
      void resyncSessionHistory(sessionId, () =>
        isCurrentSocket({
          socket,
          currentSocket: wsRef,
          generation,
          currentGeneration: connectionGeneration,
          sessionId,
          currentSessionId: activeSessionIdRef,
        }),
      )
    }

    socket.onmessage = (event) => {
      if (
        !isCurrentSocket({
          socket,
          currentSocket: wsRef,
          generation,
          currentGeneration: connectionGeneration,
          sessionId,
          currentSessionId: activeSessionIdRef,
        })
      ) {
        return
      }

      try {
        const message = JSON.parse(event.data) as PicoMessage
        handlePicoMessage(message, sessionId)
      } catch {
        console.warn("Non-JSON message from pico:", event.data)
      }
    }

    socket.onclose = () => {
      if (
        !isCurrentSocket({
          socket,
          currentSocket: wsRef,
          generation,
          currentGeneration: connectionGeneration,
          sessionId,
          currentSessionId: activeSessionIdRef,
        })
      ) {
        return
      }
      wsRef = null
      isConnecting = false
      updateChatStore({
        connectionState: "disconnected",
        isTyping: false,
        isCompacting: false,
      })
      clearRunningForClosedSocket(sessionId)
      scheduleReconnect(generation, sessionId)
    }

    socket.onerror = () => {
      if (
        !isCurrentSocket({
          socket,
          currentSocket: wsRef,
          generation,
          currentGeneration: connectionGeneration,
          sessionId,
          currentSessionId: activeSessionIdRef,
        })
      ) {
        return
      }
      isConnecting = false
      updateChatStore({ connectionState: "error" })
      clearRunningForClosedSocket(sessionId)
      scheduleReconnect(generation, sessionId)
    }

    wsRef = socket
  } catch (error) {
    if (generation !== connectionGeneration) {
      isConnecting = false
      return
    }
    console.error("Failed to connect to pico:", error)
    updateChatStore({ connectionState: "error" })
    isConnecting = false
    scheduleReconnect(generation, activeSessionIdRef)
  }
}

export function disconnectChat() {
  disconnectChatInternal({ clearDesiredConnection: true })
}

export async function hydrateActiveSession() {
  if (hydratePromise) {
    return hydratePromise
  }

  const state = getChatState()
  const storedSessionId = readStoredSessionId()

  if (
    !storedSessionId ||
    state.hasHydratedActiveSession ||
    storedSessionId !== state.activeSessionId
  ) {
    if (!state.hasHydratedActiveSession) {
      updateChatStore({ hasHydratedActiveSession: true })
    }
    return
  }

  hydratePromise = loadSessionMessages(storedSessionId)
    .then((historyPage) => {
      const currentState = getChatState()
      if (currentState.activeSessionId !== storedSessionId) {
        return
      }
      const agentId =
        historyPage.agentId ?? agentIdFromSessionId(storedSessionId)
      setSessionAgentId(storedSessionId, agentId)

      if (currentState.messages.length > 0) {
        updateChatStore({
          activeAgentId: agentId,
          messages: mergeHistoryMessages(
            historyPage.messages,
            currentState.messages,
          ),
          hasHydratedActiveSession: true,
          historyStart: historyPage.start,
          hasMoreHistory: historyPage.hasMore,
          ...(currentState.contextUsage || !historyPage.contextUsage
            ? {}
            : { contextUsage: historyPage.contextUsage }),
        })
        return
      }

      updateChatStore({
        activeAgentId: agentId,
        messages: historyPage.messages,
        isTyping: false,
        isCompacting: false,
        compactionMarkers: [],
        hasHydratedActiveSession: true,
        historyStart: historyPage.start,
        hasMoreHistory: historyPage.hasMore,
        ...(historyPage.contextUsage
          ? { contextUsage: historyPage.contextUsage }
          : {}),
      })
    })
    .catch((error) => {
      console.error("Failed to restore last session history:", error)

      const currentState = getChatState()
      if (currentState.activeSessionId !== storedSessionId) {
        return
      }

      if (currentState.messages.length > 0) {
        updateChatStore({ hasHydratedActiveSession: true })
        return
      }

      clearStoredSessionId()
      updateChatStore({
        messages: [],
        isTyping: false,
        isCompacting: false,
        compactionMarkers: [],
        hasHydratedActiveSession: true,
        historyStart: 0,
        hasMoreHistory: false,
      })
    })
    .finally(() => {
      hydratePromise = null
    })

  return hydratePromise
}

export async function loadOlderChatHistory(
  sessionId: string,
): Promise<boolean> {
  const state = getChatState()
  if (
    isLoadingOlderHistory ||
    sessionId !== state.activeSessionId ||
    !state.hasMoreHistory
  ) {
    return false
  }

  isLoadingOlderHistory = true
  try {
    const page = await loadSessionMessages(sessionId, state.historyStart)
    const currentState = getChatState()
    if (
      currentState.activeSessionId !== sessionId ||
      page.start >= currentState.historyStart
    ) {
      return false
    }

    updateChatStore((prev) => ({
      messages: [...page.messages, ...prev.messages],
      historyStart: page.start,
      hasMoreHistory: page.hasMore,
    }))
    return true
  } catch (error) {
    console.error("Failed to load older session messages:", error)
    return false
  } finally {
    isLoadingOlderHistory = false
  }
}

interface SendChatMessageInput {
  content: string
  attachments?: ChatAttachment[]
}

export function sendChatMessage({
  content,
  attachments = [],
}: SendChatMessageInput) {
  if (!wsRef || wsRef.readyState !== WebSocket.OPEN) {
    console.warn("WebSocket not connected")
    return false
  }

  const normalizedContent = content.trim()
  const normalizedAttachments = attachments
    .filter((attachment) => attachment.url)
    .map((attachment) => ({ ...attachment }))

  if (!normalizedContent && normalizedAttachments.length === 0) {
    return false
  }

  const socket = wsRef
  const id = `msg-${++msgIdCounter}-${Date.now()}`
  const sessionId = getChatState().activeSessionId
  const clearsHistory = clearsConversationHistory(normalizedContent)

  updateChatStore((prev) => ({
    messages: [
      ...(clearsHistory ? [] : prev.messages),
      {
        id,
        role: "user",
        content: normalizedContent,
        attachments:
          normalizedAttachments.length > 0 ? normalizedAttachments : undefined,
        timestamp: Date.now(),
      },
    ],
    isTyping: true,
    isCompacting: false,
    ...(clearsHistory
      ? {
          compactionMarkers: [],
          contextUsage: undefined,
          historyStart: 0,
          hasMoreHistory: false,
        }
      : {}),
  }))
  setSessionRunning(sessionId, true, Date.now())

  if (clearsHistory) {
    // Keep the cached split-pane snapshot in sync with the transcript that
    // /clear just wiped; otherwise switching panes would restore stale
    // messages that no longer exist on the server.
    updateSplitSessionState(sessionId, {
      messages: [],
      isTyping: true,
      isCompacting: false,
      compactionMarkers: [],
      contextUsage: undefined,
      historyStart: 0,
      hasMoreHistory: false,
    })
  }

  try {
    const payload: Record<string, unknown> = {
      content: normalizedContent,
      attachments: normalizedAttachments.map((attachment) => ({
        type: attachment.type,
        filename: attachment.filename,
        content_type: attachment.contentType,
        url: attachment.url,
      })),
    }

    socket.send(
      JSON.stringify({
        type: "message.send",
        id,
        payload,
      }),
    )
    return true
  } catch (error) {
    console.error("Failed to send pico message:", error)
    setSessionRunning(sessionId, false)
    updateChatStore((prev) => ({
      messages: prev.messages.filter((message) => message.id !== id),
      isTyping: false,
      isCompacting: false,
    }))
    return false
  }
}

export async function switchChatSession(sessionId: string, agentId?: string) {
  const generation = ++sessionSwitchGeneration
  if (sessionId === activeSessionIdRef) {
    const currentAgentId = getChatState().activeAgentId
    const resolvedAgentId = agentId ?? currentAgentId
    if (!resolvedAgentId || resolvedAgentId === currentAgentId) {
      return
    }
    setSessionAgentId(sessionId, resolvedAgentId)
    updateChatStore({ activeAgentId: resolvedAgentId })
    disconnectChatInternal({ clearDesiredConnection: false })
    if (store.get(gatewayAtom).status === "running") {
      shouldMaintainConnection = true
      await connectChat()
    }
    return
  }

  try {
    const isSplitTarget = splitSessionIds().has(sessionId)
    const cachedSplitState = isSplitTarget
      ? store.get(splitSessionStatesAtom)[sessionId]
      : undefined
    const historyPage: SessionHistoryPage = cachedSplitState
      ? {
          messages: cachedSplitState.messages,
          start: cachedSplitState.historyStart,
          hasMore: cachedSplitState.hasMoreHistory,
          agentId:
            cachedSplitState.agentId ||
            getSessionAgentId(sessionId) ||
            agentIdFromSessionId(sessionId) ||
            agentId ||
            "",
          contextUsage: cachedSplitState.contextUsage,
        }
      : await loadSessionMessages(sessionId)
    if (generation !== sessionSwitchGeneration) {
      return
    }
    const resolvedAgentId =
      historyPage.agentId || agentId || agentIdFromSessionId(sessionId) || ""
    const agentBindingChanged = setSessionAgentId(sessionId, resolvedAgentId)
    const currentState = getChatState()
    const sharesSplitGroup = store
      .get(splitConversationsAtom)
      .some(
        (group) =>
          group.includes(currentState.activeSessionId) &&
          group.includes(sessionId),
      )
    if (sharesSplitGroup && currentState.hasHydratedActiveSession) {
      updateSplitSessionState(currentState.activeSessionId, {
        agentId: currentState.activeAgentId,
        messages: currentState.messages,
        isTyping: currentState.isTyping,
        isCompacting: currentState.isCompacting,
        compactionMarkers: currentState.compactionMarkers,
        contextUsage: currentState.contextUsage,
        historyStart: currentState.historyStart,
        hasMoreHistory: currentState.hasMoreHistory,
      })
    }

    const existingTargetConnection = splitConnections.get(sessionId)
    if (agentBindingChanged && existingTargetConnection) {
      closeSplitConnection(sessionId)
    }
    const targetSplitConnection = agentBindingChanged
      ? undefined
      : existingTargetConnection
    const keptCurrentSocket =
      sharesSplitGroup && demoteActiveSocket(currentState.activeSessionId)
    if (!keptCurrentSocket) {
      disconnectChatInternal({ clearDesiredConnection: false })
    }
    setActiveSessionId(sessionId, {
      activeAgentId: resolvedAgentId,
      messages: historyPage.messages,
      isTyping: cachedSplitState?.isTyping ?? false,
      isCompacting: cachedSplitState?.isCompacting ?? false,
      compactionMarkers: cachedSplitState?.compactionMarkers ?? [],
      hasHydratedActiveSession: true,
      historyStart: historyPage.start,
      hasMoreHistory: historyPage.hasMore,
      contextUsage: cachedSplitState?.contextUsage ?? historyPage.contextUsage,
    })

    if (store.get(gatewayAtom).status === "running") {
      shouldMaintainConnection = true
      if (targetSplitConnection) {
        if (
          targetSplitConnection.socket &&
          targetSplitConnection.socket.readyState < WebSocket.CLOSING
        ) {
          wsRef = targetSplitConnection.socket
          isConnecting = wsRef.readyState === WebSocket.CONNECTING
          updateChatStore({
            connectionState:
              wsRef.readyState === WebSocket.OPEN ? "connected" : "connecting",
          })
        } else {
          targetSplitConnection.socket = null
          if (targetSplitConnection.timer !== null) {
            window.clearTimeout(targetSplitConnection.timer)
            targetSplitConnection.timer = null
          }
          updateChatStore({ connectionState: "connecting" })
          if (!targetSplitConnection.connecting) {
            void connectSplitSession(sessionId, targetSplitConnection)
          }
        }
      } else {
        await connectChat()
      }
    }
  } catch (error) {
    if (generation !== sessionSwitchGeneration) return
    console.error("Failed to load session history:", error)
    toast.error(i18n.t("chat.historyOpenFailed"))
  }
}

export async function newChatSession(force = false, agentId = "") {
  sessionSwitchGeneration += 1
  store.set(composerFocusSignalAtom, (signal) => signal + 1)
  if (
    !force &&
    getChatState().messages.length === 0 &&
    getChatState().activeAgentId === agentId
  ) {
    return undefined
  }

  disconnectChatInternal({ clearDesiredConnection: false })
  const sessionId = generateSessionId(agentId)
  setActiveSessionId(sessionId, {
    activeAgentId: agentId,
    messages: [],
    isTyping: false,
    isCompacting: false,
    compactionMarkers: [],
    hasHydratedActiveSession: true,
    historyStart: 0,
    hasMoreHistory: false,
    contextUsage: undefined,
  })

  if (store.get(gatewayAtom).status === "running") {
    shouldMaintainConnection = true
    await connectChat()
  }
  return sessionId
}

export function initializeChatStore() {
  if (initialized) {
    return
  }

  initialized = true
  activeSessionIdRef = getChatState().activeSessionId
  setSessionAgentId(activeSessionIdRef, getChatState().activeAgentId)
  let lastGatewayStatus: GatewayState | null = null

  onlineListener = () => {
    reconnectNow()
  }
  window.addEventListener("online", onlineListener)

  const syncConnectionWithGateway = (force: boolean = false) => {
    const gatewayStatus = store.get(gatewayAtom).status
    syncSplitConnections()
    syncActivityConnection()
    if (!force && gatewayStatus === lastGatewayStatus) {
      return
    }
    lastGatewayStatus = gatewayStatus

    if (gatewayStatus === "running") {
      shouldMaintainConnection = true
      if (needsActiveSessionHydration()) {
        return
      }
      void connectChat()
      return
    }

    if (gatewayStatus === "stopped" || gatewayStatus === "error") {
      disconnectChatInternal({ clearDesiredConnection: true })
    }
  }

  unsubscribeChat = store.sub(chatAtom, syncSplitConnections)
  unsubscribeSplitConversations = store.sub(
    splitConversationsAtom,
    syncSplitConnections,
  )
  unsubscribeGateway = store.sub(gatewayAtom, syncConnectionWithGateway)
  syncSplitConnections()
  syncActivityConnection()

  if (!readStoredSessionId()) {
    updateChatStore({ hasHydratedActiveSession: true })
    syncConnectionWithGateway(true)
    return
  }

  void hydrateActiveSession().finally(() => {
    if (!initialized) {
      return
    }
    syncConnectionWithGateway(true)
  })
}

export function teardownChatStore() {
  if (onlineListener) {
    window.removeEventListener("online", onlineListener)
    onlineListener = null
  }
  unsubscribeGateway?.()
  unsubscribeGateway = null
  unsubscribeChat?.()
  unsubscribeChat = null
  unsubscribeSplitConversations?.()
  unsubscribeSplitConversations = null
  initialized = false
  lastSplitSyncKey = ""
  for (const sessionId of splitConnections.keys()) {
    closeSplitConnection(sessionId)
  }
  closeActivitySocket()
  disconnectChat()
}
