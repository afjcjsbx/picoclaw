package agent

import (
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/redact"
)

func (al *AgentLoop) publishRuntimeEvent(evt runtimeevents.Event) {
	if al == nil || al.runtimeEvents == nil {
		return
	}

	// Error payloads can carry provider response bodies, which sometimes echo
	// request credentials. Redact at the event source so every subscriber
	// (loggers, hooks, plugins, UIs) receives a safe payload.
	switch payload := evt.Payload.(type) {
	case ErrorPayload:
		payload.Message = redact.Text(payload.Message)
		evt.Payload = payload
	case LLMRetryPayload:
		payload.Reason = redact.Text(payload.Reason)
		payload.Error = redact.Text(payload.Error)
		evt.Payload = payload
	case ToolExecSkippedPayload:
		payload.Reason = redact.Text(payload.Reason)
		evt.Payload = payload
	}

	al.runtimeEvents.PublishNonBlocking(evt)
}

func runtimeScopeFromHookMeta(meta HookMeta, eventCtx *TurnContext) runtimeevents.Scope {
	scope := runtimeevents.Scope{
		AgentID:    meta.AgentID,
		SessionKey: meta.SessionKey,
		TurnID:     meta.TurnID,
	}

	if eventCtx == nil || eventCtx.Inbound == nil {
		return scope
	}

	inbound := eventCtx.Inbound
	scope.Channel = inbound.Channel
	scope.Account = inbound.Account
	scope.ChatID = inbound.ChatID
	scope.TopicID = inbound.TopicID
	scope.SpaceID = inbound.SpaceID
	scope.SpaceType = inbound.SpaceType
	scope.ChatType = inbound.ChatType
	scope.SenderID = inbound.SenderID
	scope.MessageID = inbound.MessageID
	return scope
}

func runtimeCorrelationFromHookMeta(meta HookMeta) runtimeevents.Correlation {
	return runtimeevents.Correlation{
		TraceID:      meta.TracePath,
		ParentTurnID: meta.ParentTurnID,
	}
}

func runtimeSeverityForAgentEvent(kind runtimeevents.Kind, payload any) runtimeevents.Severity {
	switch kind {
	case runtimeevents.KindAgentError, runtimeevents.KindAgentSubTurnOrphan:
		return runtimeevents.SeverityError
	case runtimeevents.KindAgentLLMRetry,
		runtimeevents.KindAgentContextCompress,
		runtimeevents.KindAgentCompactBefore,
		runtimeevents.KindAgentTokenBudgetExceeded,
		runtimeevents.KindAgentToolExecSkipped:
		return runtimeevents.SeverityWarn
	case runtimeevents.KindAgentTurnEnd:
		payload, ok := payload.(TurnEndPayload)
		if !ok {
			return runtimeevents.SeverityInfo
		}
		switch payload.Status {
		case TurnEndStatusError:
			return runtimeevents.SeverityError
		case TurnEndStatusAborted:
			return runtimeevents.SeverityWarn
		default:
			return runtimeevents.SeverityInfo
		}
	case runtimeevents.KindAgentToolExecEnd:
		payload, ok := payload.(ToolExecEndPayload)
		if ok && payload.IsError {
			return runtimeevents.SeverityWarn
		}
		return runtimeevents.SeverityInfo
	default:
		return runtimeevents.SeverityInfo
	}
}

func runtimeAttrsFromHookMeta(meta HookMeta) map[string]any {
	attrs := make(map[string]any, 3)
	if meta.Source != "" {
		attrs["agent_source"] = meta.Source
	}
	if meta.Iteration != 0 {
		attrs["iteration"] = meta.Iteration
	}
	if meta.suppressToolFeedback {
		attrs["suppress_tool_feedback"] = true
	}
	if len(attrs) == 0 {
		return nil
	}
	return attrs
}
