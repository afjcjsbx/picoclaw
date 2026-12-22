package agent

import (
	"context"
	"fmt"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/session"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// RealtimeToolDefinitions returns the model-visible tool definitions for the
// requested agent (or the default agent when agentID is empty). It is used by
// realtime voice transports that let a speech-to-speech model call PicoClaw
// tools directly.
func (al *AgentLoop) RealtimeToolDefinitions(agentID string) []providers.ToolDefinition {
	agent := al.realtimeAgent(agentID)
	if agent == nil || agent.Tools == nil {
		return nil
	}
	return agent.Tools.ToProviderDefs()
}

// ExecuteRealtimeTool runs one tool call on behalf of a realtime voice session.
// It applies the same BeforeTool/ApproveTool/AfterTool hook pipeline as a normal
// agent turn, so policy hooks and approvals still gate realtime tool calls.
func (al *AgentLoop) ExecuteRealtimeTool(
	ctx context.Context,
	agentID string,
	channel string,
	chatID string,
	sessionKey string,
	toolName string,
	args map[string]any,
) *toolshared.ToolResult {
	if al == nil {
		return toolshared.ErrorResult("agent loop is unavailable").WithError(fmt.Errorf("agent loop is nil"))
	}
	agent := al.realtimeAgent(agentID)
	if agent == nil {
		return toolshared.ErrorResult("no agent available for realtime tool call").
			WithError(fmt.Errorf("no agent available"))
	}
	if agent.Tools == nil {
		return toolshared.ErrorResult("tool registry is unavailable").
			WithError(fmt.Errorf("tool registry is nil"))
	}

	if args == nil {
		args = map[string]any{}
	}
	if sessionKey == "" {
		sessionKey = session.BuildLegacyPeerAlias(agent.ID, channel, "direct", chatID)
	}
	inbound := &bus.InboundContext{
		Channel:  channel,
		ChatID:   chatID,
		ChatType: "direct",
		SenderID: "voice-user",
	}
	turnCtx := newTurnContext(inbound, nil, nil)
	meta := HookMeta{
		AgentID:     agent.ID,
		TurnID:      fmt.Sprintf("realtime-%d", al.turnSeq.Add(1)),
		SessionKey:  sessionKey,
		Source:      "realtime",
		turnContext: cloneTurnContext(turnCtx),
	}

	name := toolName
	callArgs := args
	if al.hooks != nil {
		req, decision := al.hooks.BeforeTool(ctx, &ToolCallHookRequest{
			Meta:      meta,
			Context:   cloneTurnContext(turnCtx),
			Tool:      name,
			Arguments: callArgs,
		})
		switch decision.normalizedAction() {
		case HookActionContinue, HookActionModify:
			if req != nil {
				if req.Tool != "" {
					name = req.Tool
				}
				if req.Arguments != nil {
					callArgs = req.Arguments
				}
			}
		case HookActionRespond:
			if req != nil && req.HookResult != nil {
				return req.HookResult
			}
			return toolshared.ErrorResult("tool hook returned respond without a result")
		case HookActionDenyTool:
			reason := decision.Reason
			if reason == "" {
				reason = "denied by hook"
			}
			return toolshared.ErrorResult(fmt.Sprintf("Tool execution denied by hook: %s", reason))
		case HookActionAbortTurn, HookActionHardAbort:
			reason := decision.Reason
			if reason == "" {
				reason = "turn aborted by hook"
			}
			return toolshared.ErrorResult(fmt.Sprintf("Tool execution aborted by hook: %s", reason))
		}
	}

	if al.hooks != nil {
		approval := al.hooks.ApproveTool(ctx, &ToolApprovalRequest{
			Meta:      meta,
			Context:   cloneTurnContext(turnCtx),
			Tool:      name,
			Arguments: callArgs,
		})
		if !approval.Approved {
			reason := approval.Reason
			if reason == "" {
				reason = "denied by approval hook"
			}
			return toolshared.ErrorResult(fmt.Sprintf("Tool execution denied by approval hook: %s", reason))
		}
	}

	execCtx := toolshared.WithToolInboundContext(ctx, channel, chatID, "", "")
	execCtx = toolshared.WithToolSessionContext(execCtx, agent.ID, sessionKey, nil)

	logger.InfoCF("agent", "Realtime tool call", map[string]any{
		"agent_id": agent.ID,
		"tool":     name,
		"channel":  channel,
		"chat_id":  chatID,
	})

	result := agent.Tools.ExecuteAuthorizedWithContext(execCtx, name, callArgs, channel, chatID, nil)
	if result == nil {
		result = toolshared.ErrorResult(fmt.Sprintf("tool %q returned no result", name)).
			WithError(fmt.Errorf("nil tool result"))
	}

	if al.hooks != nil {
		hookResult, decision := al.hooks.AfterTool(ctx, &ToolResultHookResponse{
			Meta:      meta,
			Context:   cloneTurnContext(turnCtx),
			Tool:      name,
			Arguments: callArgs,
			Result:    result,
		})
		if hookResult != nil && hookResult.Result != nil {
			result = hookResult.Result
		}
		if decision.normalizedAction() == HookActionDenyTool {
			reason := decision.Reason
			if reason == "" {
				reason = "denied by hook"
			}
			result = toolshared.ErrorResult(fmt.Sprintf("Tool result denied by hook: %s", reason))
		}
	}

	return result
}

func (al *AgentLoop) realtimeAgent(agentID string) *AgentInstance {
	registry := al.GetRegistry()
	if registry == nil {
		return nil
	}
	if agentID != "" {
		if agent, ok := registry.GetAgent(agentID); ok {
			return agent
		}
	}
	return registry.GetDefaultAgent()
}
