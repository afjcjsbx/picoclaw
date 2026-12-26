//go:build !no_mcp

package agent

import (
	"context"
	"slices"

	"github.com/afjcjsbx/picoclaw/pkg/commands"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
)

// pluginHook enforces per-agent scope before sending any data to an external
// process. Stage scope is enforced by the embedded ProcessHook.
type pluginHook struct {
	*ProcessHook
	agents []string
}

func (h *pluginHook) allowed(agent string) bool {
	return h.agents == nil || slices.Contains(h.agents, agent)
}

func (h *pluginHook) OnRuntimeEvent(ctx context.Context, evt runtimeevents.Event) error {
	if !h.allowed(evt.Scope.AgentID) {
		return nil
	}
	return h.ProcessHook.OnRuntimeEvent(ctx, evt)
}

func (h *pluginHook) BeforeLLM(ctx context.Context, req *LLMHookRequest) (*LLMHookRequest, HookDecision, error) {
	if !h.allowed(req.Meta.AgentID) {
		return req, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.BeforeLLM(ctx, req)
}

func (h *pluginHook) AfterLLM(ctx context.Context, req *LLMHookResponse) (*LLMHookResponse, HookDecision, error) {
	if !h.allowed(req.Meta.AgentID) {
		return req, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.AfterLLM(ctx, req)
}

func (h *pluginHook) BeforeTool(
	ctx context.Context,
	req *ToolCallHookRequest,
) (*ToolCallHookRequest, HookDecision, error) {
	if !h.allowed(req.Meta.AgentID) {
		return req, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.BeforeTool(ctx, req)
}

func (h *pluginHook) AfterTool(
	ctx context.Context,
	req *ToolResultHookResponse,
) (*ToolResultHookResponse, HookDecision, error) {
	if !h.allowed(req.Meta.AgentID) {
		return req, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.AfterTool(ctx, req)
}

func (h *pluginHook) ApproveTool(ctx context.Context, req *ToolApprovalRequest) (ApprovalDecision, error) {
	if !h.allowed(req.Meta.AgentID) {
		return ApprovalDecision{Approved: true}, nil
	}
	return h.ProcessHook.ApproveTool(ctx, req)
}

func (h *pluginHook) SessionStart(
	ctx context.Context,
	req *SessionHookRequest,
) (HookDecision, error) {
	if req == nil || !h.allowed(req.Meta.AgentID) {
		return HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.SessionStart(ctx, req)
}

func (h *pluginHook) SessionEnd(
	ctx context.Context,
	req *SessionHookRequest,
) error {
	if req == nil || !h.allowed(req.Meta.AgentID) {
		return nil
	}
	return h.ProcessHook.SessionEnd(ctx, req)
}

func (h *pluginHook) BeforeCompact(
	ctx context.Context,
	req *CompactHookRequest,
) (*CompactHookRequest, HookDecision, error) {
	if req == nil || !h.allowed(req.Meta.AgentID) {
		return req, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.BeforeCompact(ctx, req)
}

func (h *pluginHook) AfterCompact(
	ctx context.Context,
	resp *CompactHookResponse,
) (*commands.CompactOutcome, error) {
	if resp == nil || !h.allowed(resp.Meta.AgentID) {
		return nil, nil
	}
	return h.ProcessHook.AfterCompact(ctx, resp)
}
