package gateway

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/agent"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

const subagentsConversationPath = "/internal/subagents/conversation"

type subagentConversation struct {
	Task     subagentStatusTask  `json:"task"`
	Messages []providers.Message `json:"messages"`
}

type subagentConversationResponse struct {
	RuntimeAvailable bool                  `json:"runtime_available"`
	Found            bool                  `json:"found"`
	Conversation     *subagentConversation `json:"conversation,omitempty"`
}

func subagentsConversationHandler(agentLoop *agent.AgentLoop) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		childID := strings.TrimSpace(r.URL.Query().Get("child_id"))
		if childID == "" {
			http.Error(w, "child_id is required", http.StatusBadRequest)
			return
		}
		if agentLoop == nil {
			http.Error(w, "agent runtime unavailable", http.StatusServiceUnavailable)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		chatID := strings.TrimSpace(r.URL.Query().Get("chat_id"))
		_ = json.NewEncoder(w).Encode(buildSubagentConversationResponse(agentLoop, childID, chatID))
	})
}

func buildSubagentConversationResponse(
	agentLoop *agent.AgentLoop,
	childID, chatID string,
) subagentConversationResponse {
	response := subagentConversationResponse{RuntimeAvailable: agentLoop != nil}
	if agentLoop == nil {
		return response
	}
	conversation, ok := agentLoop.GetSubagentConversation(childID, chatID)
	if !ok {
		return response
	}

	status := strings.TrimSpace(conversation.Status)
	if status == "" {
		status = "running"
	}
	messages := conversation.Messages
	if messages == nil {
		messages = make([]providers.Message, 0)
	}
	response.Found = true
	response.Conversation = &subagentConversation{
		Task: subagentStatusTask{
			TurnID:        conversation.ChildID,
			ChildID:       conversation.ChildID,
			Label:         conversation.Label,
			Goal:          trimSubagentTask(conversation.Goal),
			Model:         conversation.Model,
			ThinkingLevel: conversation.ThinkingLevel,
			TotalTokens:   conversation.TotalTokens,
			AgentID:       conversation.AgentID,
			AgentName:     subagentAgentName(agentLoop.GetRegistry(), conversation.AgentID, conversation.AgentID),
			Channel:       conversation.Channel,
			ChatID:        conversation.ChatID,
			Task:          trimSubagentTask(conversation.Goal),
			Depth:         conversation.Depth,
			StartedAt:     formatSubagentStart(conversation.StartedAt),
			Status:        status,
			FinishedAt:    formatSubagentStart(conversation.FinishedAt),
			DurationMS:    conversation.Duration.Milliseconds(),
			Reason:        conversation.Reason,
			ResultSummary: conversation.ResultSummary,
		},
		Messages: messages,
	}
	return response
}
