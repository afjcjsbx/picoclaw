package agent

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	// subagentRosterMaxEntries bounds the block injected into a compacted
	// context. The roster is a pointer for the model, not a task archive.
	subagentRosterMaxEntries = 10
	// subagentRosterTitleRunes keeps each line short enough for a summary.
	subagentRosterTitleRunes = 80
)

type subagentRosterEntry struct {
	id         string
	agent      string
	status     string
	title      string
	running    bool
	startedAt  time.Time
	finishedAt time.Time
}

// subagentRosterBlock renders the bounded roster that accompanies a compacted
// summary: running children first, then recently finished ones. It returns ""
// when there is nothing to list, so uncompacted prompts pay nothing.
func (al *AgentLoop) subagentRosterBlock(sessionKey string) string {
	if al == nil || strings.TrimSpace(sessionKey) == "" {
		return ""
	}

	entries := make([]subagentRosterEntry, 0, subagentRosterMaxEntries)
	seen := make(map[string]struct{}, subagentRosterMaxEntries)
	for _, turn := range al.GetActiveTurnTree(sessionKey) {
		if len(entries) >= subagentRosterMaxEntries {
			break
		}
		if turn.Depth == 0 {
			continue
		}
		id := turn.ChildID
		if id == "" {
			id = turn.TurnID
		}
		goal := turn.Goal
		if goal == "" {
			goal = subagentTaskFromPrompt(turn.UserMessage)
		}
		entries = append(entries, subagentRosterEntry{
			id:        id,
			agent:     turn.AgentID,
			status:    "running",
			title:     goal,
			running:   true,
			startedAt: turn.StartedAt,
		})
		seen[id] = struct{}{}
	}

	recent := al.recentSubTurns.list(sessionKey)
	sort.SliceStable(recent, func(i, j int) bool {
		return recent[i].finishedAt.After(recent[j].finishedAt)
	})
	for _, entry := range recent {
		if len(entries) >= subagentRosterMaxEntries {
			break
		}
		if _, live := seen[entry.childID]; live {
			continue
		}
		title := entry.resultSummary
		if title == "" {
			title = entry.goal
		}
		entries = append(entries, subagentRosterEntry{
			id:         entry.childID,
			agent:      entry.agentID,
			status:     "idle",
			title:      title,
			finishedAt: entry.finishedAt,
		})
	}

	if len(entries) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("<subagents>\n")
	for _, entry := range entries {
		agent := entry.agent
		if agent == "" {
			agent = "subagent"
		}
		line := fmt.Sprintf("- %s (%s, %s)", entry.id, agent, entry.status)
		if title := boundedRosterTitle(entry.title); title != "" {
			line += ": " + title
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	b.WriteString("</subagents>")
	return b.String()
}

// augmentSummaryWithSubagents adds the roster to a compacted summary. Callers
// invoke this only after Assemble/Compact produced a non-empty summary.
func (al *AgentLoop) augmentSummaryWithSubagents(sessionKey, summary string) string {
	summary = stripSubagentRoster(summary)
	if summary == "" {
		return ""
	}
	block := al.subagentRosterBlock(sessionKey)
	if block == "" {
		return summary
	}
	return summary + "\n\n" + block
}

func stripSubagentRoster(summary string) string {
	const marker = "\n\n<subagents>"
	idx := strings.LastIndex(summary, marker)
	if idx < 0 {
		return strings.TrimSpace(summary)
	}
	tail := strings.TrimSpace(summary[idx+len(marker):])
	if !strings.HasSuffix(tail, "</subagents>") {
		return strings.TrimSpace(summary)
	}
	return strings.TrimSpace(summary[:idx])
}

func boundedRosterTitle(title string) string {
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		return ""
	}
	runes := []rune(title)
	if len(runes) <= subagentRosterTitleRunes {
		return title
	}
	return string(runes[:subagentRosterTitleRunes-1]) + "…"
}
