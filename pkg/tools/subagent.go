package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sipeed/picoclaw/pkg/textutil"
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

// SubTurnConfig holds configuration for spawning a sub-turn.
type SubTurnConfig struct {
	SystemPrompt       string
	Async              bool          // true for async (spawn), false for sync (subagent)
	Critical           bool          // continue running after parent finishes gracefully
	Timeout            time.Duration // 0 = use default (5 minutes)
	ActualSystemPrompt string
	TargetAgentID      string // If set, run as this agent (its workspace, model, tools)

	// SlotHeld means the caller already reserved a concurrency slot through
	// SubTurnSlotWaiter. SlotRelease releases it exactly once.
	SlotHeld    bool
	SlotRelease func()
}

// stringArg reads a string tool argument, returning "" when it is absent.
func stringArg(args map[string]any, name string) string {
	value, _ := args[name].(string)
	return value
}

// subagentSystemPrompt renders the system prompt shared by the spawning tools:
// the subagent's role, the one-sentence instruction and the task itself. The
// label, when present, is part of the role.
func subagentSystemPrompt(role, instruction, task string) string {
	return fmt.Sprintf("%s. %s\n\nTask: %s", role, instruction, task)
}

// SubagentTool executes a subagent task synchronously and returns the result.
// It directly calls SubTurnSpawner with Async=false for synchronous execution.
type SubagentTool struct {
	spawner SubTurnSpawner
}

func NewSubagentTool() *SubagentTool {
	return &SubagentTool{}
}

// SetSpawner sets the SubTurnSpawner for direct sub-turn execution.
func (t *SubagentTool) SetSpawner(spawner SubTurnSpawner) {
	t.spawner = spawner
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
				"description": "The task for subagent to complete",
			},
			"label": map[string]any{
				"type":        "string",
				"description": "Optional short label for the task (for display)",
			},
		},
		"required": []string{"task"},
	}
}

func (t *SubagentTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	task, ok := args["task"].(string)
	if !ok || strings.TrimSpace(task) == "" {
		return toolshared.ErrorResult("task is required and must be a non-empty string").
			WithError(fmt.Errorf("task parameter is required"))
	}

	label := stringArg(args, "label")

	// Build system prompt for subagent
	role := "You are a subagent"
	if label != "" {
		role = fmt.Sprintf("You are a subagent labeled %q", label)
	}
	systemPrompt := subagentSystemPrompt(
		role,
		"Complete the given task independently and provide a clear, concise result.",
		task,
	)

	// Use spawner if available (direct SpawnSubTurn call)
	if t.spawner == nil {
		return toolshared.ErrorResult("subagent spawner not configured").
			WithError(fmt.Errorf("spawner not set"))
	}

	result, err := t.spawner.SpawnSubTurn(ctx, SubTurnConfig{
		SystemPrompt: systemPrompt,
		Async:        false, // Synchronous execution
	})
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("Subagent execution failed: %v", err)).WithError(err)
	}
	if result == nil {
		return toolshared.ErrorResult("Subagent execution returned no result")
	}

	// Format result for display
	userContent := result.ForLLM
	if result.ForUser != "" {
		userContent = result.ForUser
	}
	const maxUserLen = 500
	if len(userContent) > maxUserLen {
		userContent = textutil.TruncateBytes(userContent, maxUserLen) + "..."
	}

	labelStr := label
	if labelStr == "" {
		labelStr = "(unnamed)"
	}
	llmContent := fmt.Sprintf("Subagent task completed:\nLabel: %s\nResult: %s",
		labelStr, result.ForLLM)

	return &toolshared.ToolResult{
		ForLLM:  llmContent,
		ForUser: userContent,
		Silent:  false,
		IsError: result.IsError,
		Async:   false,
	}
}
