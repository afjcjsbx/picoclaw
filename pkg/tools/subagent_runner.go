package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/sipeed/picoclaw/pkg/routing"
	"github.com/sipeed/picoclaw/pkg/textutil"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// subagentMode selects the prompt and result contract of one subagent call.
type subagentMode int

const (
	// subagentBackground is the async spawn tool: the parent is acknowledged
	// immediately and the result arrives later.
	subagentBackground subagentMode = iota
	// subagentForeground is the sync subagent tool: the caller waits.
	subagentForeground
	// subagentDelegate is the sync delegate tool: the caller waits and the
	// child runs as a specific peer agent.
	subagentDelegate
)

// subagentRequest is the validated, shared shape of a spawn/subagent/delegate
// call.
type subagentRequest struct {
	Task          string
	Label         string
	TargetAgentID string
	ChildID       string
}

// subagentRunner is the single execution path behind spawn, subagent and
// delegate. The tools differ only in validation policy, prompt, sync/async
// delivery and result formatting.
type subagentRunner struct {
	spawner        SubTurnSpawner
	allowlistCheck func(targetAgentID string) bool
	selfAgentID    string
}

// prepare validates the common tool arguments and resolves the target agent.
// Delegate requires agent_id and rejects self-delegation; spawn and subagent
// treat it as an optional peer target.
func (r *subagentRunner) prepare(args map[string]any, mode subagentMode) (subagentRequest, *toolshared.ToolResult) {
	req := subagentRequest{Label: stringArg(args, "label")}

	task, _ := args["task"].(string)
	if strings.TrimSpace(task) == "" {
		return req, toolshared.ErrorResult("task is required and must be a non-empty string")
	}
	req.Task = task

	if mode == subagentForeground {
		// The sync subagent tool has no agent_id argument; ignore one passed
		// programmatically instead of silently changing its meaning.
		req.ChildID = r.nextSubTurnID()
		return req, nil
	}

	target := strings.TrimSpace(stringArg(args, "agent_id"))
	if mode == subagentDelegate {
		if target == "" {
			return req, toolshared.ErrorResult("agent_id is required and must be a non-empty string")
		}
		target = routing.NormalizeAgentID(target)
		if r.selfAgentID != "" && target == r.selfAgentID {
			return req, toolshared.ErrorResult("cannot delegate to self")
		}
	}

	if target != "" && r.allowlistCheck != nil && !r.allowlistCheck(target) {
		if mode == subagentDelegate {
			return req, toolshared.ErrorResult(fmt.Sprintf("not allowed to delegate to agent %q", target))
		}
		return req, toolshared.ErrorResult(fmt.Sprintf("not allowed to spawn agent '%s'", target))
	}

	req.TargetAgentID = target
	req.ChildID = r.nextSubTurnID()
	return req, nil
}

// nextSubTurnID asks the spawner for the handle synchronously. Without an
// allocator the engine generates the ID inside SpawnSubTurn.
func (r *subagentRunner) nextSubTurnID() string {
	allocator, ok := r.spawner.(SubTurnIDAllocator)
	if !ok {
		return ""
	}
	return allocator.NextSubTurnID()
}

// config builds the SubTurnConfig for one call. Async controls delivery only;
// the prompt and target come from the mode and the request.
func (r *subagentRunner) config(req subagentRequest, mode subagentMode, async bool) SubTurnConfig {
	return SubTurnConfig{
		SystemPrompt:  mode.systemPrompt(req),
		Async:         async,
		TargetAgentID: req.TargetAgentID,
		ChildID:       req.ChildID,
		Label:         req.Label,
	}
}

// systemPrompt keeps the wording of each tool stable: background and
// foreground children get a role sentence plus the task, while delegate passes
// the task straight to the target agent.
func (m subagentMode) systemPrompt(req subagentRequest) string {
	switch m {
	case subagentBackground:
		role := "You are a spawned subagent running in the background"
		if req.Label != "" {
			role = fmt.Sprintf("You are a spawned subagent labeled %q running in the background", req.Label)
		}
		return subagentSystemPrompt(
			role,
			"Complete the given task independently and report back when done.",
			req.Task,
		)
	case subagentForeground:
		role := "You are a subagent"
		if req.Label != "" {
			role = fmt.Sprintf("You are a subagent labeled %q", req.Label)
		}
		return subagentSystemPrompt(
			role,
			"Complete the given task independently and provide a clear, concise result.",
			req.Task,
		)
	default:
		return req.Task
	}
}

// syncResult formats the direct result of a foreground or delegated call.
func (r *subagentRunner) syncResult(
	req subagentRequest,
	mode subagentMode,
	result *toolshared.ToolResult,
) *toolshared.ToolResult {
	if mode == subagentDelegate {
		tagged := *result
		tagged.ForLLM = fmt.Sprintf("[Response from agent %q]\n%s", req.TargetAgentID, result.ForLLM)
		return &tagged
	}

	userContent := result.ForLLM
	if result.ForUser != "" {
		userContent = result.ForUser
	}
	const maxUserLen = 500
	if len(userContent) > maxUserLen {
		userContent = textutil.TruncateBytes(userContent, maxUserLen) + "..."
	}

	label := req.Label
	if label == "" {
		label = "(unnamed)"
	}

	return &toolshared.ToolResult{
		ForLLM: fmt.Sprintf("Subagent task completed:\nLabel: %s\nResult: %s",
			label, result.ForLLM),
		ForUser: userContent,
		Silent:  false,
		IsError: result.IsError,
		Async:   false,
	}
}

// call invokes the configured spawner. It leaves the nil-spawner message to
// each tool so the error matches that tool's public contract.
func (r *subagentRunner) call(
	ctx context.Context,
	req subagentRequest,
	mode subagentMode,
	async bool,
) (*toolshared.ToolResult, error) {
	return r.spawner.SpawnSubTurn(ctx, r.config(req, mode, async))
}
