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

// SubagentController stops or steers one live subagent. Implementations must
// verify that childID belongs to sessionKey before acting.
type SubagentController interface {
	StopSubagent(sessionKey, childID string) error
	SteerSubagent(sessionKey, childID, message string) error
}

// SpawnStatusTool lists the live subagents of the current conversation and,
// when a controller is wired, stops or steers one of them. It reads the agent
// turn registry, which owns every sub-turn.
type SpawnStatusTool struct {
	provider   SubagentStatusProvider
	controller SubagentController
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

// SetController wires stop/steer actions. List remains available without it.
func (t *SpawnStatusTool) SetController(controller SubagentController) {
	t.controller = controller
}

func (t *SpawnStatusTool) Name() string {
	return "spawn_status"
}

func (t *SpawnStatusTool) Description() string {
	return "Inspect or control subagents running in this conversation. " +
		"action=list (default) lists every live subagent or, with task_id, one of them; " +
		"action=stop aborts a live child; action=steer queues a message for a live child. " +
		"Pass the child_id returned by spawn as task_id. Completed subagents disappear from the list."
}

func (t *SpawnStatusTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"list", "stop", "steer"},
				"description": "list (default), stop or steer",
			},
			"task_id": map[string]any{
				"type": "string",
				"description": "Optional child_id of a running subagent, as returned by spawn. " +
					"Required for stop and steer.",
			},
			"message": map[string]any{
				"type":        "string",
				"description": "Steering message for action=steer",
			},
		},
	}
}

func (t *SpawnStatusTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if t.provider == nil {
		return toolshared.ErrorResult("subagent status provider not configured")
	}

	taskID, errResult := optionalStringArg(args, "task_id")
	if errResult != nil {
		return errResult
	}

	action := strings.ToLower(strings.TrimSpace(stringArg(args, "action")))
	if action == "" {
		action = "list"
	}

	switch action {
	case "list":
		return t.list(ctx, taskID)
	case "stop":
		if taskID == "" {
			return toolshared.ErrorResult("task_id is required for action=stop")
		}
		if t.controller == nil {
			return toolshared.ErrorResult("subagent controller not configured")
		}
		if err := t.controller.StopSubagent(toolshared.ToolSessionKey(ctx), taskID); err != nil {
			return toolshared.ErrorResult(fmt.Sprintf("Stop failed for child_id=%s: %v", taskID, err)).WithError(err)
		}
		return toolshared.NewToolResult(fmt.Sprintf("Stopped subagent child_id=%s", taskID))
	case "steer":
		if taskID == "" {
			return toolshared.ErrorResult("task_id is required for action=steer")
		}
		message := strings.TrimSpace(stringArg(args, "message"))
		if message == "" {
			return toolshared.ErrorResult("message is required for action=steer")
		}
		if t.controller == nil {
			return toolshared.ErrorResult("subagent controller not configured")
		}
		if err := t.controller.SteerSubagent(toolshared.ToolSessionKey(ctx), taskID, message); err != nil {
			return toolshared.ErrorResult(fmt.Sprintf("Steer failed for child_id=%s: %v", taskID, err)).WithError(err)
		}
		return toolshared.NewToolResult(fmt.Sprintf("Steering message queued for child_id=%s", taskID))
	default:
		return toolshared.ErrorResult(fmt.Sprintf("unknown action %q: use list, stop or steer", action))
	}
}

func (t *SpawnStatusTool) list(ctx context.Context, taskID string) *toolshared.ToolResult {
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

func optionalStringArg(args map[string]any, name string) (string, *toolshared.ToolResult) {
	raw, ok := args[name]
	if !ok || raw == nil {
		return "", nil
	}
	value, ok := raw.(string)
	if !ok {
		return "", toolshared.ErrorResult(name + " must be a string")
	}
	return strings.TrimSpace(value), nil
}
