package tools

import (
	"context"
	"fmt"

	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// DelegateTool delegates a task to a specific named agent and waits for
// the result. Unlike spawn (async, fire-and-forget) or subagent (sync but
// generic), delegate targets a named agent and runs the task using that
// agent's own workspace, model, and tools.
type DelegateTool struct {
	runner subagentRunner
}

func NewDelegateTool() *DelegateTool {
	return &DelegateTool{}
}

func (t *DelegateTool) SetSpawner(spawner SubTurnSpawner) {
	t.runner.spawner = spawner
}

func (t *DelegateTool) SetAllowlistChecker(check func(targetAgentID string) bool) {
	t.runner.allowlistCheck = check
}

func (t *DelegateTool) SetSelfAgentID(id string) {
	t.runner.selfAgentID = id
}

func (t *DelegateTool) Name() string {
	return "delegate"
}

func (t *DelegateTool) Description() string {
	return "Delegate a task to another agent and wait for the result. " +
		"Use this when another agent is better suited to handle a specific task " +
		"based on their capabilities. The target agent runs with its own workspace, " +
		"model, and tools."
}

func (t *DelegateTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"agent_id": map[string]any{
				"type":        "string",
				"description": "The ID of the target agent to delegate the task to",
			},
			"task": map[string]any{
				"type":        "string",
				"description": "Clear description of the goal to delegate",
			},
			"context": map[string]any{
				"type":        "string",
				"description": "Optional background the target agent needs to understand the goal",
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
		"required": []string{"agent_id", "task"},
	}
}

func (t *DelegateTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	req, errResult := t.runner.prepare(args, subagentDelegate)
	if errResult != nil {
		return errResult
	}

	if t.runner.spawner == nil {
		return toolshared.ErrorResult("delegate tool not configured")
	}

	result, err := t.runner.call(ctx, req, subagentDelegate, false)
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("delegation to agent %q failed: %v", req.TargetAgentID, err)).
			WithError(err)
	}
	if result == nil {
		return toolshared.ErrorResult(fmt.Sprintf("delegation to agent %q returned no result", req.TargetAgentID))
	}

	applyOutputSchema(&req, result)
	return t.runner.formatResult(req, subagentDelegate, result)
}
