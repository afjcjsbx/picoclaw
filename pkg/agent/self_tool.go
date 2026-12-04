package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sipeed/picoclaw/pkg/logger"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// selfTool exposes a read-only, credential-free snapshot of the running
// configuration. When write mode is enabled it can also switch the model used
// by the current session; the switch takes effect on the next turn and is
// removed by /clear, /model or a config reload.
type selfTool struct {
	loop  *AgentLoop
	write bool
}

func newSelfTool(loop *AgentLoop, write bool) *selfTool {
	return &selfTool{loop: loop, write: write}
}

func (t *selfTool) Name() string { return "self" }

func (t *selfTool) Description() string {
	description := "Read PicoClaw's effective configuration as JSON (credentials and secret values are redacted) " +
		"with action=config. The response includes the session's current model and whether session writes are enabled. " +
		"Use set_model with a model name from config.model_list to switch this session to that model starting next turn; " +
		"use reset_model to return to the configured model. Session model changes are in-memory and per-session."
	if !t.write {
		description += " READ-ONLY MODE: set_model and reset_model are disabled."
	}
	return description
}

func (t *selfTool) Parameters() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"config", "set_model", "reset_model"},
				"description": "config returns the redacted configuration; set_model switches this session's model; reset_model restores it.",
			},
			"model": map[string]any{
				"type":        "string",
				"description": "Required for set_model: a model_name from config.model_list.",
			},
		},
		"required": []string{"action"},
	}
}

func (t *selfTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	action, _ := args["action"].(string)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "config":
		return t.executeConfig(ctx, args)
	case "set_model":
		return t.executeSetModel(ctx, args)
	case "reset_model":
		return t.executeResetModel(ctx, args)
	default:
		return toolshared.ErrorResult("action must be config, set_model or reset_model")
	}
}

func (t *selfTool) executeConfig(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if result := rejectSelfArgs(args, "action"); result != nil {
		return result
	}
	if t.loop == nil {
		return toolshared.ErrorResult("runtime control is unavailable")
	}

	payload := map[string]any{
		"config": t.loop.GetConfig().SanitizedSnapshot(),
		"write":  t.write,
	}

	agentID := toolshared.ToolAgentID(ctx)
	sessionKey := toolshared.ToolSessionKey(ctx)
	if agentID != "" {
		session := map[string]any{"agent_id": agentID}
		if agent, ok := t.loop.GetRegistry().GetAgent(agentID); ok && agent != nil {
			session["model"] = agentModelName(agent)
		}
		if override := t.loop.sessionModel(sessionModelKey{
			agentID: agentID, sessionKey: sessionKey,
		}); override != nil {
			session["model"] = override.modelName
			session["model_overridden"] = true
		} else {
			session["model_overridden"] = false
		}
		payload["session"] = session
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return toolshared.ErrorResult("configuration is not JSON-compatible")
	}
	return toolshared.NewToolResult(string(encoded))
}

func (t *selfTool) executeSetModel(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if result := rejectSelfArgs(args, "action", "model"); result != nil {
		return result
	}
	if !t.write {
		return toolshared.ErrorResult("self tool is read-only: enable tools.self.write to change the session model")
	}
	model, ok := args["model"].(string)
	if !ok || strings.TrimSpace(model) == "" {
		return toolshared.ErrorResult("set_model requires a non-empty model name")
	}
	model = strings.TrimSpace(model)

	agentID, sessionKey, agent, err := t.sessionTarget(ctx)
	if err != nil {
		return toolshared.ErrorResult(err.Error())
	}
	if err := t.loop.setSessionModel(agentID, sessionKey, model, agent); err != nil {
		return toolshared.ErrorResult(err.Error())
	}
	logger.InfoCF("agent", "self model changed for session", map[string]any{
		"agent":   agentID,
		"session": sessionKey,
		"model":   model,
	})
	if t.loop.sessionModel(sessionModelKey{
		agentID: agentID, sessionKey: sessionKey,
	}) == nil {
		return toolshared.NewToolResult(fmt.Sprintf(
			"session model reset to the configured model %q", model,
		))
	}
	return toolshared.NewToolResult(fmt.Sprintf(
		"model %q will be used for this session starting next turn", model,
	))
}

func (t *selfTool) executeResetModel(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if result := rejectSelfArgs(args, "action"); result != nil {
		return result
	}
	if !t.write {
		return toolshared.ErrorResult("self tool is read-only: enable tools.self.write to change the session model")
	}
	agentID, sessionKey, _, err := t.sessionTarget(ctx)
	if err != nil {
		return toolshared.ErrorResult(err.Error())
	}
	t.loop.clearSessionModelOverride(sessionModelKey{
		agentID: agentID, sessionKey: sessionKey,
	})
	logger.InfoCF("agent", "self model reset for session", map[string]any{
		"agent":   agentID,
		"session": sessionKey,
	})
	return toolshared.NewToolResult("session model reset to the configured model starting next turn")
}

func (t *selfTool) sessionTarget(ctx context.Context) (string, string, *AgentInstance, error) {
	if t.loop == nil {
		return "", "", nil, fmt.Errorf("runtime control is unavailable")
	}
	agentID := strings.TrimSpace(toolshared.ToolAgentID(ctx))
	sessionKey := strings.TrimSpace(toolshared.ToolSessionKey(ctx))
	if agentID == "" || sessionKey == "" {
		return "", "", nil, fmt.Errorf("session model changes require an active session turn")
	}
	agent, ok := t.loop.GetRegistry().GetAgent(agentID)
	if !ok || agent == nil {
		return "", "", nil, fmt.Errorf("agent %q is unavailable", agentID)
	}
	return agentID, sessionKey, agent, nil
}

func rejectSelfArgs(args map[string]any, allowed ...string) *toolshared.ToolResult {
	for name := range args {
		found := false
		for _, candidate := range allowed {
			if name == candidate {
				found = true
				break
			}
		}
		if !found {
			return toolshared.ErrorResult("unknown argument: " + name)
		}
	}
	return nil
}
