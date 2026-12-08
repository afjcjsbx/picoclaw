package agent

import (
	"fmt"

	"github.com/sipeed/picoclaw/pkg/tools"
)

const subagentOutstandingMax = 5

// collectOutstandingWork reports the child's still-running shell sessions and
// descendant subagents. The child normally joins its async SubTurns, so this
// mostly catches explicit background exec sessions.
func (al *AgentLoop) collectOutstandingWork(childID string) []tools.SubTurnOutstanding {
	if al == nil || childID == "" {
		return nil
	}

	out := make([]tools.SubTurnOutstanding, 0, subagentOutstandingMax)
	for _, session := range tools.OutstandingExecSessions(childID) {
		if len(out) >= subagentOutstandingMax {
			return out
		}
		out = append(out, tools.SubTurnOutstanding{
			Kind:   "shell",
			ID:     session.ID,
			Detail: previewSubTurnText(session.Command, 120),
		})
	}

	for _, info := range al.GetActiveTurnTree(childID) {
		if info.Depth == 0 {
			continue
		}
		if len(out) >= subagentOutstandingMax {
			return out
		}
		id := info.ChildID
		if id == "" {
			id = info.TurnID
		}
		agentID := info.AgentID
		if agentID == "" {
			agentID = "subagent"
		}
		out = append(out, tools.SubTurnOutstanding{
			Kind:   "subagent",
			ID:     id,
			Detail: fmt.Sprintf("%s, running: %s", agentID, previewSubTurnText(info.Goal, 120)),
		})
	}
	return out
}
