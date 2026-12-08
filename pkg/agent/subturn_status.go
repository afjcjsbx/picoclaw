package agent

import (
	"strings"

	"github.com/sipeed/picoclaw/pkg/tools"
)

// subagentStatusProvider adapts the live turn registry and the bounded recent
// roster to the spawn_status tool. Results are scoped to the caller's session.
type subagentStatusProvider struct {
	al *AgentLoop
}

func newSubagentStatusProvider(al *AgentLoop) tools.SubagentStatusProvider {
	return &subagentStatusProvider{al: al}
}

// ListSubagents implements tools.SubagentStatusProvider.
func (p *subagentStatusProvider) ListSubagents(sessionKey string) []tools.SubagentStatus {
	if p == nil || p.al == nil || sessionKey == "" {
		return nil
	}

	turns := p.al.GetActiveTurnTree(sessionKey)
	statuses := make([]tools.SubagentStatus, 0, len(turns)+maxRecentSubTurnsPerSession)
	seen := make(map[string]struct{}, len(turns))
	for _, turn := range turns {
		if turn.Depth == 0 {
			continue // the root turn is the caller itself
		}
		id := turn.ChildID
		if id == "" {
			id = turn.TurnID
		}
		task := turn.Goal
		if task == "" {
			task = subagentTaskFromPrompt(turn.UserMessage)
		}
		seen[id] = struct{}{}
		statuses = append(statuses, tools.SubagentStatus{
			ID:         id,
			Label:      turn.Label,
			ParentID:   turn.ParentTurnID,
			AgentID:    turn.AgentID,
			Task:       task,
			Phase:      string(turn.Phase),
			Status:     "running",
			SessionKey: turn.SessionKey,
			Channel:    turn.Channel,
			ChatID:     turn.ChatID,
			Depth:      turn.Depth,
			StartedAt:  turn.StartedAt,
		})
	}

	for _, recent := range p.al.recentSubTurns.list(sessionKey) {
		if _, live := seen[recent.childID]; live {
			continue
		}
		statuses = append(statuses, tools.SubagentStatus{
			ID:            recent.childID,
			Label:         recent.label,
			AgentID:       recent.agentID,
			Task:          recent.goal,
			Status:        recent.status,
			Reason:        recent.reason,
			SessionKey:    sessionKey,
			Depth:         recent.depth,
			StartedAt:     recent.startedAt,
			FinishedAt:    recent.finishedAt,
			Duration:      recent.duration,
			ResultSummary: recent.resultSummary,
		})
	}
	return statuses
}

// subagentTaskFromPrompt returns the task line from the prompt that spawning
// tools build. Delegated tasks are already raw text and pass through unchanged.
func subagentTaskFromPrompt(prompt string) string {
	const taskMarker = "\n\nTask: "
	if idx := strings.LastIndex(prompt, taskMarker); idx >= 0 {
		return strings.TrimSpace(prompt[idx+len(taskMarker):])
	}
	const goalMarker = "Goal:\n"
	if idx := strings.LastIndex(prompt, goalMarker); idx >= 0 {
		return strings.TrimSpace(prompt[idx+len(goalMarker):])
	}
	return strings.TrimSpace(prompt)
}
