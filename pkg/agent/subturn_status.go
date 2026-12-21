package agent

import (
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/tools"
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
		statuses = append(statuses, recentSubTurnStatus(sessionKey, recent))
	}
	return statuses
}

// TakeSubagent implements tools.SubagentContinuationSource.
func (p *subagentStatusProvider) TakeSubagent(sessionKey, childID string) (tools.SubagentStatus, bool) {
	if p == nil || p.al == nil {
		return tools.SubagentStatus{}, false
	}
	recent, ok := p.al.recentSubTurns.take(sessionKey, childID)
	if !ok {
		return tools.SubagentStatus{}, false
	}
	return recentSubTurnStatus(sessionKey, recent), true
}

// RestoreSubagent implements tools.SubagentContinuationSource. It puts a recent
// child back when a continuation fails before the new run starts.
func (p *subagentStatusProvider) RestoreSubagent(sessionKey string, status tools.SubagentStatus) {
	if p == nil || p.al == nil || status.ID == "" {
		return
	}
	session, _ := status.Session.(*ephemeralSessionStore)
	p.al.recentSubTurns.remember(sessionKey, &recentSubTurn{
		childID:       status.ID,
		agentID:       status.AgentID,
		label:         status.Label,
		goal:          status.Task,
		status:        status.Status,
		reason:        status.Reason,
		duration:      status.Duration,
		depth:         status.Depth,
		startedAt:     status.StartedAt,
		finishedAt:    status.FinishedAt,
		resultSummary: status.ResultSummary,
		session:       session,
	})
}

func recentSubTurnStatus(sessionKey string, recent *recentSubTurn) tools.SubagentStatus {
	return tools.SubagentStatus{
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
		Session:       recent.session,
	}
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
