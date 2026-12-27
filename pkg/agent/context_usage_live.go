// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
)

// notifyContextUsage forwards the usage of the prompt about to be sent to the
// turn's channel. Channels that implement channels.ContextUsageCapable render
// it as UI state, so the composer context ring keeps up with a growing turn
// instead of waiting for the final response.
func (al *AgentLoop) notifyContextUsage(ts *turnState, exec *turnExecution) {
	if al == nil || ts == nil || exec == nil {
		return
	}
	usage := contextUsageFromPrompt(
		ts.agent,
		exec.contextWindow,
		exec.maxTokens,
		exec.callMessages,
		exec.providerToolDefs,
	)
	if usage == nil {
		return
	}
	if exec.lastContextUsageNotified != nil && *exec.lastContextUsageNotified == *usage {
		return
	}
	exec.lastContextUsageNotified = usage
	al.notifyContextUsageForTarget(ts.channel, ts.chatID, usage)
}

// notifyContextUsageForTarget delivers a context-window snapshot directly to a
// capable channel. It is intentionally independent of the tool-feedback
// setting: the ring is UI state, not a progress card.
func (al *AgentLoop) notifyContextUsageForTarget(
	channel, chatID string,
	usage *bus.ContextUsage,
) {
	if al == nil || al.channelManager == nil || usage == nil {
		return
	}
	channel = strings.TrimSpace(channel)
	chatID = strings.TrimSpace(chatID)
	if channel == "" || chatID == "" {
		return
	}
	ch, ok := al.channelManager.GetChannel(channel)
	if !ok || ch == nil {
		return
	}
	capable, ok := ch.(channels.ContextUsageCapable)
	if !ok {
		return
	}
	notifyCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = capable.SetContextUsage(notifyCtx, chatID, usage)
}
