package agent

import (
	"context"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

// SubagentConversationInfo is a snapshot of one subagent's ephemeral
// conversation: metadata plus the retained message history.
type SubagentConversationInfo struct {
	ChildID       string
	AgentID       string
	Label         string
	Goal          string
	Model         string
	ThinkingLevel string
	TotalTokens   int
	Channel       string
	ChatID        string
	Status        string
	Reason        string
	ResultSummary string
	Depth         int
	StartedAt     time.Time
	FinishedAt    time.Time
	Duration      time.Duration
	Messages      []providers.Message
}

// GetSubagentConversation returns the in-memory transcript of a running or
// recently finished subagent, optionally scoped to a chat. The boolean is false
// when no live or retained subagent matches.
func (al *AgentLoop) GetSubagentConversation(childID, chatID string) (SubagentConversationInfo, bool) {
	childID = strings.TrimSpace(childID)
	if al == nil || childID == "" {
		return SubagentConversationInfo{}, false
	}
	chatID = strings.TrimSpace(chatID)

	if ts := al.findActiveSubagentTurn(childID); ts != nil {
		info := subagentConversationFromActiveTurn(ts)
		if info.ChildID == "" {
			info.ChildID = childID
		}
		if chatID == "" || info.ChatID == chatID {
			return info, true
		}
	}

	if al.recentSubTurns == nil {
		return SubagentConversationInfo{}, false
	}
	for _, entry := range al.recentSubTurns.snapshot() {
		if entry.childID != childID {
			continue
		}
		if chatID != "" && entry.chatID != chatID {
			continue
		}
		return subagentConversationFromRecent(entry), true
	}
	return SubagentConversationInfo{}, false
}

func (al *AgentLoop) findActiveSubagentTurn(childID string) *turnState {
	if value, ok := al.activeTurnStates.Load(childID); ok {
		if ts, ok := value.(*turnState); ok && isMatchingSubagentTurn(ts, childID) {
			return ts
		}
	}

	var found *turnState
	al.activeTurnStates.Range(func(_, value any) bool {
		ts, ok := value.(*turnState)
		if !ok || !isMatchingSubagentTurn(ts, childID) {
			return true
		}
		found = ts
		return false
	})
	return found
}

func isMatchingSubagentTurn(ts *turnState, childID string) bool {
	if ts == nil {
		return false
	}
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	if ts.depth <= 0 {
		return false
	}
	return ts.childID == childID || ts.turnID == childID || ts.sessionKey == childID
}

func subagentConversationFromActiveTurn(ts *turnState) SubagentConversationInfo {
	if ts == nil {
		return SubagentConversationInfo{}
	}
	info := ts.snapshot()
	goal := strings.TrimSpace(info.Goal)
	if goal == "" {
		goal = subagentTaskFromPrompt(info.UserMessage)
	}
	childID := info.ChildID
	if childID == "" {
		childID = info.TurnID
	}

	messages := ts.liveTranscriptSnapshot()
	if len(messages) == 0 {
		ts.mu.RLock()
		store := ts.session
		sessionKey := ts.sessionKey
		ts.mu.RUnlock()
		if ephemeral, ok := store.(*ephemeralSessionStore); ok && ephemeral != nil {
			if history, err := ephemeral.GetHistory(context.Background(), sessionKey); err == nil {
				messages = history
			}
		}
	}

	return SubagentConversationInfo{
		ChildID:       childID,
		AgentID:       info.AgentID,
		Label:         info.Label,
		Goal:          goal,
		Model:         info.Model,
		ThinkingLevel: info.ThinkingLevel,
		TotalTokens:   info.TotalTokens,
		Channel:       info.Channel,
		ChatID:        info.ChatID,
		Status:        "running",
		Depth:         info.Depth,
		StartedAt:     info.StartedAt,
		Messages:      messages,
	}
}

func subagentConversationFromRecent(entry recentSubTurn) SubagentConversationInfo {
	status := strings.TrimSpace(entry.status)
	if status == "" {
		status = "completed"
	}
	var messages []providers.Message
	if entry.session != nil {
		if history, err := entry.session.GetHistory(context.Background(), entry.childID); err == nil {
			messages = history
		}
	}
	return SubagentConversationInfo{
		ChildID:       entry.childID,
		AgentID:       entry.agentID,
		Label:         entry.label,
		Goal:          entry.goal,
		Model:         entry.model,
		ThinkingLevel: entry.thinkingLevel,
		TotalTokens:   entry.totalTokens,
		Channel:       entry.channel,
		ChatID:        entry.chatID,
		Status:        status,
		Reason:        entry.reason,
		ResultSummary: entry.resultSummary,
		Depth:         entry.depth,
		StartedAt:     entry.startedAt,
		FinishedAt:    entry.finishedAt,
		Duration:      entry.duration,
		Messages:      messages,
	}
}
