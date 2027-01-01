package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/agent"
)

const subagentsStatusPath = "/internal/subagents/status"

type subagentStatusTask struct {
	TurnID        string `json:"turn_id"`
	ChildID       string `json:"child_id,omitempty"`
	Label         string `json:"label,omitempty"`
	Goal          string `json:"goal,omitempty"`
	Model         string `json:"model,omitempty"`
	ThinkingLevel string `json:"thinking_level,omitempty"`
	TotalTokens   int    `json:"total_tokens,omitempty"`
	AgentID       string `json:"agent_id"`
	AgentName     string `json:"agent_name,omitempty"`
	ParentTurnID  string `json:"parent_turn_id,omitempty"`
	SessionKey    string `json:"session_key,omitempty"`
	Channel       string `json:"channel,omitempty"`
	ChatID        string `json:"chat_id,omitempty"`
	Task          string `json:"task,omitempty"`
	Phase         string `json:"phase"`
	Iteration     int    `json:"iteration"`
	Depth         int    `json:"depth"`
	StartedAt     string `json:"started_at,omitempty"`
	Status        string `json:"status,omitempty"`
	FinishedAt    string `json:"finished_at,omitempty"`
	DurationMS    int64  `json:"duration_ms,omitempty"`
	Reason        string `json:"reason,omitempty"`
	ResultSummary string `json:"result_summary,omitempty"`
}

type subagentStatusResponse struct {
	RuntimeAvailable bool                 `json:"runtime_available"`
	Active           []subagentStatusTask `json:"active"`
	Recent           []subagentStatusTask `json:"recent"`
}

func subagentsStatusHandler(agentLoop *agent.AgentLoop) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if agentLoop == nil {
			http.Error(w, "agent runtime unavailable", http.StatusServiceUnavailable)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		chatID := strings.TrimSpace(r.URL.Query().Get("chat_id"))
		_ = json.NewEncoder(w).Encode(buildSubagentStatusResponse(agentLoop, chatID))
	})
}

func buildSubagentStatusResponse(agentLoop *agent.AgentLoop, chatID string) subagentStatusResponse {
	if agentLoop == nil {
		return subagentStatusResponse{
			RuntimeAvailable: false,
			Active:           make([]subagentStatusTask, 0),
			Recent:           make([]subagentStatusTask, 0),
		}
	}
	return buildSubagentStatusResponseFrom(
		agentLoop.GetRegistry(),
		agentLoop.ListActiveTurns(),
		agentLoop.ListRecentSubTurns(),
		chatID,
	)
}

func buildSubagentStatusResponseFrom(
	registry *agent.AgentRegistry,
	turns []agent.ActiveTurnInfo,
	recent []agent.RecentSubTurnInfo,
	chatID string,
) subagentStatusResponse {
	response := subagentStatusResponse{
		RuntimeAvailable: true,
		Active:           make([]subagentStatusTask, 0),
		Recent:           make([]subagentStatusTask, 0),
	}

	activeIDs := make(map[string]struct{})
	for _, turn := range turns {
		if turn.Depth <= 0 {
			continue
		}
		if chatID != "" && turn.ChatID != chatID {
			continue
		}
		childID := turn.ChildID
		if childID == "" {
			childID = turn.TurnID
		}
		activeIDs[childID] = struct{}{}
		response.Active = append(response.Active, subagentStatusTask{
			TurnID:        turn.TurnID,
			ChildID:       childID,
			Label:         turn.Label,
			Goal:          trimSubagentTask(turn.Goal),
			Model:         turn.Model,
			ThinkingLevel: turn.ThinkingLevel,
			TotalTokens:   turn.TotalTokens,
			AgentID:       turn.AgentID,
			AgentName:     subagentAgentName(registry, turn.AgentID, turn.AgentID),
			ParentTurnID:  turn.ParentTurnID,
			SessionKey:    turn.SessionKey,
			Channel:       turn.Channel,
			ChatID:        turn.ChatID,
			Task:          trimSubagentTask(subagentTaskText(turn)),
			Phase:         string(turn.Phase),
			Iteration:     turn.Iteration,
			Depth:         turn.Depth,
			StartedAt:     formatSubagentStart(turn.StartedAt),
			Status:        "running",
		})
	}

	for _, turn := range recent {
		if chatID != "" && turn.ChatID != chatID {
			continue
		}
		if _, live := activeIDs[turn.ChildID]; live {
			continue
		}
		status := strings.TrimSpace(turn.Status)
		if status == "" {
			status = "completed"
		}
		response.Recent = append(response.Recent, subagentStatusTask{
			TurnID:        turn.ChildID,
			ChildID:       turn.ChildID,
			Label:         turn.Label,
			Goal:          trimSubagentTask(turn.Goal),
			Model:         turn.Model,
			ThinkingLevel: turn.ThinkingLevel,
			TotalTokens:   turn.TotalTokens,
			AgentID:       turn.AgentID,
			AgentName:     subagentAgentName(registry, turn.AgentID, turn.AgentID),
			Channel:       turn.Channel,
			ChatID:        turn.ChatID,
			Task:          trimSubagentTask(turn.Goal),
			Depth:         turn.Depth,
			StartedAt:     formatSubagentStart(turn.StartedAt),
			Status:        status,
			FinishedAt:    formatSubagentStart(turn.FinishedAt),
			DurationMS:    turn.Duration.Milliseconds(),
			Reason:        turn.Reason,
			ResultSummary: turn.ResultSummary,
		})
	}
	return response
}

func subagentAgentName(registry *agent.AgentRegistry, id, fallback string) string {
	if registry == nil {
		return fallback
	}
	if descriptor, ok := registry.GetAgentDescriptor(id); ok {
		if name := strings.TrimSpace(descriptor.Name); name != "" {
			return name
		}
	}
	if trimmed := strings.TrimSpace(id); trimmed != "" {
		return trimmed
	}
	return fallback
}

func trimSubagentTask(task string) string {
	task = strings.TrimSpace(task)
	if task == "" {
		return ""
	}
	// Large enough to show the full delegated request in the dashboard while
	// still bounding the status payload.
	const maxRunes = 4000
	runes := []rune(task)
	if len(runes) <= maxRunes {
		return task
	}
	return string(runes[:maxRunes]) + "…"
}

func subagentTaskText(turn agent.ActiveTurnInfo) string {
	if goal := strings.TrimSpace(turn.Goal); goal != "" {
		return goal
	}
	return turn.UserMessage
}

func formatSubagentStart(startedAt time.Time) string {
	if startedAt.IsZero() {
		return ""
	}
	return startedAt.Format(time.RFC3339Nano)
}
