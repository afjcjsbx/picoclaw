package tools

import (
	"context"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/session"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// SubTurnSpawner is an interface for spawning sub-turns.
// This avoids circular dependency between tools and agent packages.
type SubTurnSpawner interface {
	SpawnSubTurn(ctx context.Context, cfg SubTurnConfig) (*toolshared.ToolResult, error)
}

// SubTurnSlotWaiter lets the spawn tool reserve a concurrency slot before it
// acknowledges a background spawn. The returned release function is idempotent.
type SubTurnSlotWaiter interface {
	WaitForSubTurnSlot(ctx context.Context) (release func(), err error)
}

// SubTurnIDAllocator lets a caller allocate the child turn ID synchronously,
// before an async spawn returns the handle to the model. Spawners that do not
// implement it still work: the engine generates the ID itself.
type SubTurnIDAllocator interface {
	NextSubTurnID() string
}

// SubTurnConcurrencyLimiter reports how many sub-turns one tool call may start
// in parallel. The spawn batch surface uses it to cap tasks[] at the configured
// per-parent max_concurrent.
type SubTurnConcurrencyLimiter interface {
	MaxSubTurnsPerCall() int
}

// SubTurnOutstanding is one piece of background work still running in a child.
type SubTurnOutstanding struct {
	Kind   string // shell or subagent
	ID     string
	Detail string
}

// SubTurnOutcome is the structured result of one sub-turn. The engine fills it
// before SpawnSubTurn returns, so callers can report status, timing and
// truncation without parsing model-visible text.
type SubTurnOutcome struct {
	ChildID      string
	Status       string // completed, failed, canceled, timeout
	Reason       string
	Duration     time.Duration
	ResultLen    int
	Truncated    bool
	SpillPath    string
	TimeoutPhase string
	LastEventAge time.Duration
	Outstanding  []SubTurnOutstanding

	// SchemaValid and SchemaErrors are filled by the tool layer after it
	// validates the final content against an optional output schema.
	SchemaValid  bool
	SchemaErrors []string
}

const (
	SubTurnStatusCompleted = "completed"
	SubTurnStatusFailed    = "failed"
	SubTurnStatusCanceled  = "canceled"
	SubTurnStatusTimeout   = "timeout"
)

// SubTurnConfig holds configuration for spawning a sub-turn.
type SubTurnConfig struct {
	SystemPrompt       string
	Context            string
	Goal               string
	Async              bool          // true for async (spawn), false for sync (subagent)
	Critical           bool          // continue running after parent finishes gracefully
	Timeout            time.Duration // wall-clock limit; 0 = use default (5 minutes)
	InactivityTimeout  time.Duration // 0 = disabled; cancels a child that stops making progress
	ActualSystemPrompt string
	TargetAgentID      string // If set, run as this agent (its workspace, model, tools)
	Outcome            *SubTurnOutcome
	// Session optionally reuses a completed child's ephemeral history for a
	// continuation. Nil creates a fresh session.
	Session session.SessionStore

	// ChildID is the handle returned to the caller. When empty the engine
	// generates one. Label is the display label shown in live subagent status.
	ChildID string
	Label   string

	// SlotHeld means the caller already reserved a concurrency slot through
	// SubTurnSlotWaiter. SlotRelease releases it exactly once.
	SlotHeld    bool
	SlotRelease func()
}

// SubagentGoalMessage builds the child's first user message from a shared
// context block and the concrete goal. The child system prompt stays stable:
// task and label never leak into it.
func SubagentGoalMessage(context, goal string) string {
	context = strings.TrimSpace(context)
	goal = strings.TrimSpace(goal)
	if context == "" {
		return "Goal:\n" + goal
	}
	return "Context:\n" + context + "\n\nGoal:\n" + goal
}

// stringArg reads a string tool argument, returning "" when it is absent.
func stringArg(args map[string]any, name string) string {
	value, _ := args[name].(string)
	return value
}
