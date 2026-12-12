---
title: "SubTurn Mechanism"
description: "The SubTurn mechanism is a core feature in PicoClaw that allows tools to spawn isolated, nested agent loops to handle complex sub-tasks."
---
# 🔄 SubTurn Mechanism

> Back to [Architecture](./)

## Overview

The `SubTurn` mechanism is a core feature in PicoClaw that allows tools to spawn isolated, nested agent loops to handle complex sub-tasks.

By using a SubTurn, an agent can break down a problem and run a separate LLM invocation in an independent, ephemeral session. This ensures that intermediate reasoning, background tasks, or sub-agent outputs do not pollute the main conversation history.

## Core Capabilities

- **Context Isolation**: Each SubTurn uses an `ephemeralSessionStore`. Its message history does not leak into the parent task and is destroyed upon completion. The ephemeral session holds at most **50 messages**; older messages are automatically truncated when this limit is reached.
- **Depth & Concurrency Limits**: Prevents infinite loops and resource exhaustion.
  - **Maximum Depth**: Up to 3 nested levels.
  - **Maximum Concurrency**: Up to 3 concurrent sub-turns per parent turn by default (managed via a semaphore with a 30-second timeout). Each concurrent sub-turn holds its own context, so the default is kept low for low-RAM devices. Raise it with `agents.defaults.subturn.max_concurrent`; values above 32 are capped at 32.
- **Context Protection**: The turn profile and context manager bound history before the provider's hard context window limit. Sub-turns inherit the parent turn profile.
- **Error Recovery**: Automatically detects and recovers from provider context length exceeded errors and truncation errors by compressing history and retrying.

## Configuration (`SubTurnConfig`)

When spawning a SubTurn, you must provide a `SubTurnConfig`:

| Field | Type | Description |
| :--- | :--- | :--- |
| `Context` / `Goal` | `string` | The child's first user message is built from a shared context block plus the concrete goal. `Goal` takes precedence over the legacy `SystemPrompt` field. |
| `SystemPrompt` | `string` | Legacy fallback for the first user message when `Goal` is empty. |
| `ActualSystemPrompt` | `string` | Optional explicit system prompt to replace the agent's default. Leave empty to inherit the stable parent agent prompt; task and label are never injected here. |
| `TargetAgentID` | `string` | Run as this registry agent, using its workspace, model, tools and system prompt. Empty runs as the parent agent. |
| `ChildID` | `string` | Handle for the child turn. Empty asks the engine to generate one. The spawn tool allocates it synchronously so the acknowledgement can carry it. |
| `Label` | `string` | Optional display label shown by live subagent status. |
| `Async` | `bool` | Controls the result delivery mode (Synchronous vs. Asynchronous). |
| `Critical` | `bool` | If `true`, the sub-turn continues running even if the parent finishes gracefully. |
| `Timeout` | `time.Duration` | Wall-clock limit (default: 5 minutes). |
| `InactivityTimeout` | `time.Duration` | Cancel a child that makes no progress for this long; `0` disables it. |
| `Outcome` | `*tools.SubTurnOutcome` | Optional structured output filled by the engine: status, reason, duration, result length, truncation, spill path, timeout metadata and outstanding background work. |
| `SlotHeld` / `SlotRelease` | `bool` / `func()` | The caller already reserved a concurrency slot and hands its idempotent release function to the engine. |

> **Note:** The `Async` flag does **not** make the call non-blocking. It only controls whether the result is also delivered to the parent's `pendingResults` channel. Both modes block the caller until the sub-turn completes. For true non-blocking execution, the caller must spawn the sub-turn in a separate goroutine.

## Execution Modes

### Synchronous (`Async: false`)

This is the standard mode where the caller needs the result immediately to proceed.

- The caller blocks until the sub-turn completes.
- The result is **only** returned directly via the function return value.
- It is **not** delivered to the parent's pending results channel.

**Example:**
```go
cfg := agent.SubTurnConfig{
    SystemPrompt: "Analyze the provided codebase...",
    Async:        false,
}
result, err := agent.SpawnSubTurn(ctx, cfg)
// Process result immediately
```

### Asynchronous (`Async: true`)

Used for "fire-and-forget" operations or parallel processing where the parent turn collects results later.

- The result is delivered to the parent turn's `pendingResults` channel.
- The result is **also** returned via the function return value (for consistency).
- The parent's Agent Loop will poll this channel in subsequent iterations and automatically inject the results into the ongoing conversation context as `[SubTurn Result]`.

**Example:**
```go
cfg := agent.SubTurnConfig{
    SystemPrompt: "Run a background security scan...",
    Async:        true,
}
result, err := agent.SpawnSubTurn(ctx, cfg)
// The result will also be injected into the parent loop later via channel
```

## Error Recovery and Retries

SubTurns implement automatic retry mechanisms for transient errors:

| Error Type | Max Retries | Recovery Action |
|:-----------|:------------|:----------------|
| Context Length Exceeded | 2 | Force compress history and retry |
| Response Truncated (`finish_reason="truncated"`) | 2 | Inject recovery prompt and retry |

### Truncation Recovery
When the LLM response is truncated (`finish_reason="truncated"`), SubTurn automatically:
1. Detects the truncation from `turnState.lastFinishReason`
2. Injects a recovery prompt: "Your previous response was truncated due to length. Please provide a shorter, complete response..."
3. Retries up to 2 times

### Context Error Recovery
When the provider returns a context length error (e.g., `context_length_exceeded`):
1. Force compresses the message history (drops oldest 50% of conversation)
2. Retries with the compressed context
3. Up to 2 retries before failing

## Lifecycle and Cancellation

SubTurns operate within an independent context but maintain a structural link to their parent `turnState`.

### Graceful Parent Finish
When the parent task finishes naturally, the turn coordinator calls `Finish(false)` during turn teardown:
- **Non-critical** sub-turns receive a signal to exit gracefully without throwing an error.
- **Critical** (`Critical: true`) sub-turns continue running in the background. Their results are delivered through the child tracker (joined parents) or the follow-up callback (fire-and-forget root turns).

### Joining Async Children
A SubTurn never finishes before the async children it spawned (via `spawn`), so a nested result is never orphaned by a parent that ended too early. CLI one-shot root turns join their children before answering; gateway and chat channels keep the fire-and-forget behavior, and their children report back through a follow-up message.

- `spawn` reserves a concurrency slot before acknowledging. If every slot stays busy for `concurrency_timeout_sec`, the tool call returns an error instead of acknowledging a task that would be dropped.
- `spawn` registers each child on the calling turn synchronously (`tools.ChildTracker`, installed for SubTurns and CLI root turns), before the child goroutine starts. The child runs with `Async=false` and its final result, including failures that happen before the child exists (depth limit, concurrency timeout), is delivered exactly once through the tracker or the follow-up callback.
- When a joining turn answers without tool calls while children are outstanding, the turn waits for them, injects their results as `[SubTurn Result]` messages and lets the model answer again. While waiting it drains `pendingResults`, so more than 16 children cannot block on a full channel.
- Any other exit path (iteration cap, loop guard, hook abort) also waits for the children before the turn ends. Results nobody can read any more are dropped with a warning.
- A hard abort or context cancellation ends the wait immediately.
- Each result is prefixed with `[Result from subagent "<label>" (agent <id>)]`, so a parent with several children can tell them apart.

### Hard Abort
When the parent task is forcefully aborted (e.g., user interrupts with `/stop`):
- A cascading cancellation is triggered, instantly terminating all child and grandchild sub-turns. This applies to root turns as well: every turn keeps a back-reference to the `AgentLoop` so `Finish(true)` can reach its children.
- The root turn's session history rolls back to the snapshot taken at turn start (`initialHistoryLength`), preventing dirty context. SubTurns are not affected by this rollback as they use ephemeral sessions that are discarded anyway.

## Agent Loop Integration

### Message Routing and Steering

When a message enters the `Run()` loop, the agent determines whether to start a new worker or enqueue to steering:

- If **no active turn** exists for the message's session key, the session is atomically reserved and a **worker goroutine** is spawned. The worker processes the full turn lifecycle: `processMessage` → tool execution → steering drain → `Continue` for queued messages.
- If an **active turn already exists** for the same session, the message is enqueued directly into that session's steering queue. It will be picked up by the existing worker's steering drain loop.

This ensures that:
- Messages from **different sessions** are processed **in parallel** (up to `max_parallel_turns` concurrent workers)
- Messages from the **same session** are strictly **serialized** — they go to the steering queue and are processed sequentially within the active turn
- No background drain goroutine is needed; steering is handled by the worker itself after processing

### Pending Result Polling

The agent loop polls for async SubTurn results at two points per iteration:
1. **Before the LLM call**: injects any arrived results as `[SubTurn Result]` messages into the conversation context.
2. **After all tool executions**: polls again during the tool loop to catch results that arrived during tool execution.
3. **After the final iteration**: one last poll before the turn ends to avoid losing late-arriving results.

Every turn owns its own 16-slot `pendingResults` channel and concurrency semaphore, including root turns created by the inbound message loop, so async delivery and the concurrency limit apply at every nesting level.

### Turn State Tracking

All active turns are registered in `AgentLoop.activeTurnStates` (`sync.Map`, keyed by session key). A reservation sentinel is stored atomically via `LoadOrStore` before the worker starts, then replaced with the real `*turnState` when `runTurn` registers. This prevents a TOCTOU race where multiple messages for the same session could spawn concurrent workers. The sentinel is cleaned up by the worker's deferred cleanup. This allows `HardAbort` and `/subagents` observability commands to find and operate on active turns.

## Compaction Roster

When a compacted summary is assembled, the agent appends a bounded `<subagents>` block with the current session's direct children: running children first, then up to 10 recently finished ones. The block is generated from the live turn tree plus the recent-child roster and is not persisted; it only refreshes the summary handed to the model after compaction.

## Runtime Event Integration

SubTurns emit runtime events through `pkg/events` for observability and debugging:

| Event Kind | When Emitted | Payload |
|:------|:-------------|:--------|
| `agent.subturn.spawn` | Sub-turn successfully initialized | `SubTurnSpawnPayload{AgentID, ChildID, Label, ParentTurnID, Goal, ContextLen, Model, Depth}` |
| `agent.subturn.end` | Sub-turn finishes (success or error) | `SubTurnEndPayload{AgentID, ChildID, Label, Status, Reason, DurationMS, ResultLen, Truncated, TimeoutPhase, LastEventAgeMS}` |
| `agent.subturn.result_delivered` | Async result successfully delivered to parent | `SubTurnResultDeliveredPayload{TargetChannel, TargetChatID, ContentLen}` |
| `agent.subturn.orphan` | Result cannot be delivered (parent finished or channel full) | `SubTurnOrphanPayload{ParentTurnID, ChildTurnID, Reason}` |

## API Reference

### SpawnSubTurn (Public Entry Point)

```go
func SpawnSubTurn(ctx context.Context, cfg SubTurnConfig) (*toolshared.ToolResult, error)
```

This is the exported package-level entry point for agent-internal code (e.g., tests, direct invocations). It retrieves `AgentLoop` and `turnState` from context and delegates to the internal `spawnSubTurn`.

**Requirements:**
- `AgentLoop` must be injected into context via `WithAgentLoop()`
- Parent `turnState` must exist in context (automatically set when called from tools)

**Returns:**
- `*toolshared.ToolResult`: Contains `ForLLM` field with the sub-turn's output
- `error`: One of the defined error types or context errors

### AgentLoopSpawner (Interface Implementation)

```go
type AgentLoopSpawner struct { al *AgentLoop }

func (s *AgentLoopSpawner) SpawnSubTurn(ctx context.Context, cfg tools.SubTurnConfig) (*toolshared.ToolResult, error)
```

This implements the `tools.SubTurnSpawner` interface for use by tools that need to spawn sub-turns without a direct import of the `agent` package (avoiding circular dependencies). `agent.SubTurnConfig` is an alias of `tools.SubTurnConfig`, so the value is passed through unchanged.

### NewSubTurnSpawner

```go
func NewSubTurnSpawner(al *AgentLoop) *AgentLoopSpawner
```

Creates a new spawner instance for the given AgentLoop. Pass the returned value to `SpawnTool.SetSpawner()` during tool registration.

### NextSubTurnID

```go
func (s *AgentLoopSpawner) NextSubTurnID() string
```

Implements the optional `tools.SubTurnIDAllocator` interface. The async spawn tool calls it before acknowledging so the tool result can carry the `child_id` returned by `spawn`. Tools that spawn synchronously can ignore it; the engine generates an ID when `SubTurnConfig.ChildID` is empty.

### Continue

```go
func (al *AgentLoop) Continue(ctx context.Context, sessionKey, channel, chatID string) (string, error)
```

Resumes an idle agent turn by dequeuing steering messages for the given session and running them through the agent loop. Returns the response string if processing occurred, or empty string if no steering messages were pending. Uses session-aware active turn checking — it only blocks if a turn is active for the *same* session, not for unrelated sessions.

## Context Propagation

SubTurn relies on context values for proper operation:

| Context Key | Purpose |
|:------------|:--------|
| `agentLoopKey` | Stores `*AgentLoop` for tool access and SubTurn spawning |
| `turnStateKey` | Stores `*turnState` for hierarchy tracking and result delivery |

### Injecting Dependencies

```go
// Before calling tools that may spawn SubTurns
ctx = WithAgentLoop(ctx, agentLoop)
ctx = withTurnState(ctx, turnState)
```

### Independent Child Context

**Important**: The child SubTurn uses an **independent context** derived from `context.Background()`, not from the parent context. This design choice:

- Allows critical SubTurns to continue after parent cancellation
- Prevents parent timeout from affecting child execution
- Child has its own wall-clock timeout (`Timeout` or 5 minutes default) and optional inactivity watchdog (`InactivityTimeout`)

## Error Types

| Error | Condition |
|:------|:----------|
| `ErrDepthLimitExceeded` | SubTurn depth exceeds the configured maximum (default 1 level) |
| `ErrConcurrencyTimeout` | All concurrency slots (3 by default) occupied for 30+ seconds |
| Context errors | Parent context cancelled during semaphore acquisition |

## Thread Safety

SubTurns are designed for concurrent execution:

- **Parent-child relationships**: Managed under mutex (`parentTS.mu.Lock()`)
- **Active turn tracking**: Uses `sync.Map` for concurrent access to `activeTurnStates`
- **ID generation**: Uses `atomic.Int64` for unique SubTurn IDs (format: `subturn-N`, globally monotonic per `AgentLoop` instance)
- **Result delivery**: Reads parent state under lock, releases before the channel send, then re-checks `isFinished`. A result that lands after the parent finished is reported as an orphan (`parent_finished`) instead of being silently dropped. `Finish` does not close `pendingResults` — it only closes `finishedChan` — so concurrent deliveries cannot panic with `send on closed channel`.

## Orphan Results

An orphan result occurs when:
1. The parent turn has finished before the SubTurn result could be delivered (`parent_finished`), including the case where the parent finishes while the sender is blocked waiting for room in a full channel (`parent_finished_waiting`).
2. An unexpected channel state triggers a recovered panic during delivery (`panic`; safety net only).

A full `pendingResults` channel (buffer size: 16) does **not** orphan a result by itself: the sender blocks until space is available or the parent finishes. When a result becomes orphan:
- `agent.subturn.orphan` is emitted to the runtime event bus
- The result is **NOT** delivered to the LLM context
- External systems can listen to this event for custom handling

### Preventing Orphan Results
- SubTurns already join their async children (see [Joining Async Children](#joining-async-children)); orphans for them only happen on abort or cancellation
- Use `Critical: true` for important SubTurns that must complete
- Monitor `agent.subturn.orphan` for observability
- Consider the 16-buffer limit when spawning many async SubTurns

## Tool Inheritance

A SubTurn clones the parent agent's tool registry. The clone isolates child registrations from the parent, and because the spawn tools themselves are registered after the clone, a child cannot recursively spawn by default. Use `TargetAgentID` when the child must run with a different agent's toolset.

## Reference

| Constant | Value |
|:---------|:------|
| `defaultMaxSubTurnDepth` | 1 |
| `defaultMaxConcurrentSubTurns` | 3 |
| `maxSubTurnConcurrency` (hard cap per parent turn) | 32 |
| `concurrencyTimeout` | 30s |
| `defaultSubTurnTimeout` | 5m |
| `maxEphemeralHistorySize` | 50 messages |
| `pendingResults` buffer | 16 |
