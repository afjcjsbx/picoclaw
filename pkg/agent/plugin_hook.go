//go:build !no_mcp

package agent

import (
	"context"
	"slices"

	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
)

// pluginHook enforces per-agent and per-stage scope before sending any data to
// an external process. Global events are hidden from agent-restricted plugins.
type pluginHook struct {
	*ProcessHook
	agents []string
	stages []string
}

func (h *pluginHook) allowed(agent, stage string) bool {
	return (h.agents == nil || slices.Contains(h.agents, agent)) && slices.Contains(h.stages, stage)
}

func (h *pluginHook) OnRuntimeEvent(ctx context.Context, evt runtimeevents.Event) error {
	if h.agents != nil && !slices.Contains(h.agents, evt.Scope.AgentID) {
		return nil
	}
	return h.ProcessHook.OnRuntimeEvent(ctx, evt)
}

func (h *pluginHook) BeforeLLM(ctx context.Context, req *LLMHookRequest) (*LLMHookRequest, HookDecision, error) {
	if !h.allowed(req.Meta.AgentID, "before_llm") {
		return req, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.BeforeLLM(ctx, req)
}

func (h *pluginHook) AfterLLM(ctx context.Context, req *LLMHookResponse) (*LLMHookResponse, HookDecision, error) {
	if !h.allowed(req.Meta.AgentID, "after_llm") {
		return req, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.AfterLLM(ctx, req)
}

func (h *pluginHook) BeforeTool(
	ctx context.Context,
	req *ToolCallHookRequest,
) (*ToolCallHookRequest, HookDecision, error) {
	if !h.allowed(req.Meta.AgentID, "before_tool") {
		return req, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.BeforeTool(ctx, req)
}

func (h *pluginHook) AfterTool(
	ctx context.Context,
	req *ToolResultHookResponse,
) (*ToolResultHookResponse, HookDecision, error) {
	if !h.allowed(req.Meta.AgentID, "after_tool") {
		return req, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.AfterTool(ctx, req)
}

func (h *pluginHook) ApproveTool(ctx context.Context, req *ToolApprovalRequest) (ApprovalDecision, error) {
	if !h.allowed(req.Meta.AgentID, "approve_tool") {
		return ApprovalDecision{Approved: true}, nil
	}
	return h.ProcessHook.ApproveTool(ctx, req)
}

func (h *pluginHook) SessionStart(
	ctx context.Context,
	req *SessionHookRequest,
) (*SessionHookRequest, HookDecision, error) {
	if req == nil || !h.allowed(req.Meta.AgentID, "session_start") {
		return req, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.SessionStart(ctx, req)
}

func (h *pluginHook) SessionEnd(
	ctx context.Context,
	req *SessionHookRequest,
) (*SessionHookRequest, HookDecision, error) {
	if req == nil || !h.allowed(req.Meta.AgentID, "session_end") {
		return req, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.SessionEnd(ctx, req)
}

func (h *pluginHook) BeforeCompact(
	ctx context.Context,
	req *CompactHookRequest,
) (*CompactHookRequest, HookDecision, error) {
	if req == nil || !h.allowed(req.Meta.AgentID, "before_compact") {
		return req, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.BeforeCompact(ctx, req)
}

func (h *pluginHook) AfterCompact(
	ctx context.Context,
	resp *CompactHookResponse,
) (*CompactHookResponse, HookDecision, error) {
	if resp == nil || !h.allowed(resp.Meta.AgentID, "after_compact") {
		return resp, HookDecision{Action: HookActionContinue}, nil
	}
	return h.ProcessHook.AfterCompact(ctx, resp)
}
