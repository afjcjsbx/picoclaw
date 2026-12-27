package agent

import (
	"fmt"
	"sort"

	"github.com/afjcjsbx/picoclaw/pkg/tools"
)

const subagentOutstandingMax = 5

// collectOutstandingWork reports the child's still-running shell sessions and
// descendant subagents. runTurn deregisters the child before this runs, so the
// descendant scan walks the live registry and matches by ancestor chain instead
// of starting from the (already removed) child entry.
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

	descendants := al.descendantTurns(childID)
	sort.Slice(descendants, func(i, j int) bool {
		if !descendants[i].StartedAt.Equal(descendants[j].StartedAt) {
			return descendants[i].StartedAt.Before(descendants[j].StartedAt)
		}
		return descendants[i].TurnID < descendants[j].TurnID
	})
	for _, info := range descendants {
		if len(out) >= subagentOutstandingMax {
			break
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

// descendantTurns returns snapshots of live turns below childID. It walks every
// registered turn because the child's own entry is already gone when the
// outstanding report is collected; a running descendant still keeps a parent
// pointer to the finished child.
func (al *AgentLoop) descendantTurns(childID string) []ActiveTurnInfo {
	var descendants []ActiveTurnInfo
	al.activeTurnStates.Range(func(_, value any) bool {
		ts, ok := value.(*turnState)
		if !ok || ts.isFinished.Load() || !descendsFrom(ts, childID) {
			return true
		}
		descendants = append(descendants, ts.snapshot())
		return true
	})
	return descendants
}

// descendsFrom reports whether ancestorID is anywhere on ts's parent chain.
// The comparison starts at the parent, so a turn never reports itself.
func descendsFrom(ts *turnState, ancestorID string) bool {
	for parent := ts.parentTurnState; parent != nil; parent = parent.parentTurnState {
		if parent.childID == ancestorID {
			return true
		}
	}
	return false
}
