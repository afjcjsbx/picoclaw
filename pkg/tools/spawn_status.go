package tools

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sipeed/picoclaw/pkg/textutil"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// SubagentStatus is a snapshot of one subagent that is still running.
type SubagentStatus struct {
	ID         string
	Label      string
	ParentID   string
	AgentID    string
	Task       string
	Phase      string
	SessionKey string
	Channel    string
	ChatID     string
	Depth      int
	StartedAt  time.Time
}

// SubagentStatusProvider lists the subagents currently running for a session.
// Implementations must scope the result to sessionKey: the tool never exposes
// subagents from another conversation.
type SubagentStatusProvider interface {
	ListSubagents(sessionKey string) []SubagentStatus
}

// SpawnStatusTool reports the live subagents of the current conversation. It
// reads the agent turn registry, which owns every sub-turn; there is no
// separate task ledger to drift out of sync.
type SpawnStatusTool struct {
	provider SubagentStatusProvider
}

// NewSpawnStatusTool creates a SpawnStatusTool without a status provider.
// SetStatusProvider must be called before Execute.
func NewSpawnStatusTool() *SpawnStatusTool {
	return &SpawnStatusTool{}
}

// SetStatusProvider wires the live subagent source.
func (t *SpawnStatusTool) SetStatusProvider(provider SubagentStatusProvider) {
	t.provider = provider
}

func (t *SpawnStatusTool) Name() string {
	return "spawn_status"
}

func (t *SpawnStatusTool) Description() string {
	return "Get the live status of subagents running in this conversation. " +
		"Lists every subagent spawned with spawn, subagent or delegate that is still running, " +
		"or returns details for one subagent when task_id is provided. " +
		"Pass the child_id returned by spawn as task_id. " +
		"Completed subagents disappear from the list when they finish."
}

func (t *SpawnStatusTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task_id": map[string]any{
				"type": "string",
				"description": "Optional child_id of a running subagent, as returned by spawn. " +
					"When omitted, every running subagent in this conversation is listed.",
			},
		},
		"required": []string{},
	}
}

func (t *SpawnStatusTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if t.provider == nil {
		return toolshared.ErrorResult("subagent status provider not configured")
	}

	var taskID string
	if rawTaskID, ok := args["task_id"]; ok && rawTaskID != nil {
		taskIDStr, ok := rawTaskID.(string)
		if !ok {
			return toolshared.ErrorResult("task_id must be a string")
		}
		taskID = strings.TrimSpace(taskIDStr)
	}

	sessionKey := toolshared.ToolSessionKey(ctx)
	tasks := t.provider.ListSubagents(sessionKey)

	if taskID != "" {
		for _, task := range tasks {
			if task.ID == taskID {
				return toolshared.NewToolResult(spawnStatusFormatTask(&task))
			}
		}
		return toolshared.ErrorResult(fmt.Sprintf("No running subagent found with ID: %s", taskID))
	}

	if len(tasks) == 0 {
		return toolshared.NewToolResult("No subagents are running in this conversation.")
	}

	sort.Slice(tasks, func(i, j int) bool {
		if !tasks[i].StartedAt.Equal(tasks[j].StartedAt) {
			return tasks[i].StartedAt.Before(tasks[j].StartedAt)
		}
		return tasks[i].ID < tasks[j].ID
	})

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Subagent status report (%d running):\n\n", len(tasks)))
	for i := range tasks {
		sb.WriteString(spawnStatusFormatTask(&tasks[i]))
		sb.WriteString("\n\n")
	}

	return toolshared.NewToolResult(strings.TrimRight(sb.String(), "\n"))
}

// spawnStatusFormatTask renders a single SubagentStatus as a human-readable block.
func spawnStatusFormatTask(task *SubagentStatus) string {
	var sb strings.Builder

	header := fmt.Sprintf("[%s] status=running", task.ID)
	if task.Label != "" {
		header += fmt.Sprintf(" label=%q", task.Label)
	}
	if task.Phase != "" {
		header += fmt.Sprintf(" phase=%s", task.Phase)
	}
	if task.AgentID != "" {
		header += fmt.Sprintf(" agent=%s", task.AgentID)
	}
	if task.Depth > 0 {
		header += fmt.Sprintf(" depth=%d", task.Depth)
	}
	if task.ParentID != "" {
		header += fmt.Sprintf(" parent=%s", task.ParentID)
	}
	if !task.StartedAt.IsZero() {
		started := task.StartedAt.UTC().Format("2006-01-02 15:04:05 UTC")
		header += fmt.Sprintf(" started=%s", started)
	}
	sb.WriteString(header)

	if task.Task != "" {
		const maxTaskLen = 300
		taskText := textutil.TruncateRunesWithSuffix(strings.TrimSpace(task.Task), maxTaskLen, "…")
		sb.WriteString(fmt.Sprintf("\n  task: %s", taskText))
	}

	return sb.String()
}
