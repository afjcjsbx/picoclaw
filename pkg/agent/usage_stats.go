package agent

import (
	"context"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/session"
	"github.com/afjcjsbx/picoclaw/pkg/usage"
)

// sessionUsageCounter is implemented by session stores that keep cumulative
// usage per session.
type sessionUsageCounter interface {
	SessionUsage(ctx context.Context, sessionKey string) (usage.Summary, error)
}

// sessionUsageSummary returns the usage recorded for sessionKey. Stores that
// keep cumulative counters answer directly; other stores are summed from their
// persisted messages.
func sessionUsageSummary(
	ctx context.Context,
	agent *AgentInstance,
	sessionKey string,
) (*usage.Summary, error) {
	if agent == nil || agent.Sessions == nil || sessionKey == "" {
		return nil, nil
	}

	var summary usage.Summary
	if counters, ok := agent.Sessions.(sessionUsageCounter); ok {
		counted, err := counters.SessionUsage(ctx, sessionKey)
		if err != nil {
			return nil, err
		}
		summary = counted
	} else {
		history, err := agent.Sessions.GetHistory(ctx, sessionKey)
		if err != nil {
			return nil, err
		}
		summary = usage.FromMessages(history)
	}
	summary.SortModels()
	return &summary, nil
}

// sessionUsageRecorder is implemented by session stores that can record usage
// from calls not attached to a stored message, such as transcription requests.
type sessionUsageRecorder interface {
	RecordUsage(ctx context.Context, sessionKey, model string, usage providers.UsageInfo) error
}

// recordSessionUsage persists a standalone call's usage when the session store
// supports it. Failures are logged and never fail the transcription itself.
func recordSessionUsage(
	ctx context.Context,
	sessions session.SessionStore,
	sessionKey, model string,
	u providers.UsageInfo,
) {
	if sessions == nil || !u.HasUsage() || strings.TrimSpace(sessionKey) == "" {
		return
	}
	recorder, ok := sessions.(sessionUsageRecorder)
	if !ok {
		return
	}
	if err := recorder.RecordUsage(ctx, sessionKey, model, u); err != nil {
		logger.WarnCF("voice", "Failed to record transcription usage", map[string]any{
			"error":       err.Error(),
			"model":       model,
			"session_key": sessionKey,
		})
	}
}
