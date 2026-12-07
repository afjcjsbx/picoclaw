package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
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

// SubagentTool executes a subagent task synchronously and returns the result.
// It directly calls SubTurnSpawner with Async=false for synchronous execution.
type SubagentTool struct {
	runner subagentRunner
}

func NewSubagentTool() *SubagentTool {
	return &SubagentTool{}
}

// SetSpawner sets the SubTurnSpawner for direct sub-turn execution.
func (t *SubagentTool) SetSpawner(spawner SubTurnSpawner) {
	t.runner.spawner = spawner
}

func (t *SubagentTool) Name() string {
	return "subagent"
}

func (t *SubagentTool) Description() string {
	return "Execute a subagent task synchronously and return the result. Use this for delegating specific tasks to an independent agent instance. Returns execution summary to user and full details to LLM."
}

func (t *SubagentTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task": map[string]any{
				"type":        "string",
				"description": "The goal for the subagent to complete",
			},
			"context": map[string]any{
				"type":        "string",
				"description": "Optional background the subagent needs to understand the goal",
			},
			"label": map[string]any{
				"type":        "string",
				"description": "Optional short label for the task (for display)",
			},
			"timeout_seconds": map[string]any{
				"type":        "number",
				"description": "Optional wall-clock limit in seconds; 0 uses the configured default",
			},
			"inactivity_timeout_seconds": map[string]any{
				"type":        "number",
				"description": "Optional inactivity limit in seconds; 0 disables it",
			},
			"output_schema": map[string]any{
				"type":        "object",
				"description": "Optional lightweight JSON schema for the final result",
			},
		},
		"required": []string{"task"},
	}
}

func (t *SubagentTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	req, errResult := t.runner.prepare(args, subagentForeground)
	if errResult != nil {
		return errResult.WithError(fmt.Errorf("task parameter is required"))
	}

	if t.runner.spawner == nil {
		return toolshared.ErrorResult("subagent spawner not configured").
			WithError(fmt.Errorf("spawner not set"))
	}

	result, err := t.runner.call(ctx, req, subagentForeground, false)
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("Subagent execution failed: %v", err)).WithError(err)
	}
	if result == nil {
		return toolshared.ErrorResult("Subagent execution returned no result")
	}

	applyOutputSchema(&req, result)
	return t.runner.formatResult(req, subagentForeground, result)
}
