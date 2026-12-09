package tools

import (
	"context"
	"fmt"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/session"
	"github.com/sipeed/picoclaw/pkg/textutil"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// SubagentStatus is a snapshot of one subagent, running or recently finished.
type SubagentStatus struct {
	ID            string
	Label         string
	ParentID      string
	AgentID       string
	Task          string
	Phase         string
	Status        string
	Reason        string
	SessionKey    string
	Channel       string
	ChatID        string
	Depth         int
	StartedAt     time.Time
	FinishedAt    time.Time
	Duration      time.Duration
	ResultSummary string
	Session       session.SessionStore
}

// SubagentStatusProvider lists the subagents currently running for a session.
// Implementations must scope the result to sessionKey: the tool never exposes
// subagents from another conversation.
type SubagentStatusProvider interface {
	ListSubagents(sessionKey string) []SubagentStatus
}

// SubagentContinuationSource optionally removes a recent child from the roster
// when a continuation takes ownership of its session. Implementations must be
// atomic: two concurrent continuations cannot both take the same child.
type SubagentContinuationSource interface {
	TakeSubagent(sessionKey, childID string) (SubagentStatus, bool)
	RestoreSubagent(sessionKey string, status SubagentStatus)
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
	spawner    SubTurnSpawner
}

// Compile-time check: SpawnStatusTool can deliver async continuations.
var _ toolshared.AsyncExecutor = (*SpawnStatusTool)(nil)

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

// SetSpawner wires the engine used by action=continue.
func (t *SpawnStatusTool) SetSpawner(spawner SubTurnSpawner) {
	t.spawner = spawner
}

func (t *SpawnStatusTool) Name() string {
	return "spawn_status"
}

func (t *SpawnStatusTool) Description() string {
	return "Inspect or control subagents in this conversation. " +
		"action=list (default) lists running subagents plus recently completed ones, or one with task_id; " +
		"action=continue resumes a completed child with a new message; " +
		"action=stop aborts a live child; action=steer queues a message for a live child. " +
		"Pass the child_id returned by spawn as task_id. Recent results and child sessions are retained for a short, bounded window."
}

func (t *SpawnStatusTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"list", "continue", "stop", "steer"},
				"description": "list (default), continue, stop or steer",
			},
			"task_id": map[string]any{
				"type": "string",
				"description": "Optional child_id of a subagent, as returned by spawn. " +
					"Required for continue, stop and steer.",
			},
			"message": map[string]any{
				"type":        "string",
				"description": "Follow-up message for action=continue or steering message for action=steer",
			},
			"wait": map[string]any{
				"type":        "boolean",
				"description": "For action=continue, wait for the new result instead of returning immediately",
			},
		},
	}
}

func (t *SpawnStatusTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	return t.execute(ctx, args, nil)
}

// ExecuteAsync implements AsyncExecutor so async continuations can deliver
// their result through the normal follow-up callback.
func (t *SpawnStatusTool) ExecuteAsync(
	ctx context.Context,
	args map[string]any,
	cb toolshared.AsyncCallback,
) *toolshared.ToolResult {
	return t.execute(ctx, args, cb)
}

func (t *SpawnStatusTool) execute(
	ctx context.Context,
	args map[string]any,
	cb toolshared.AsyncCallback,
) *toolshared.ToolResult {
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
	case "continue":
		return t.continueSubagent(ctx, taskID, cb, args)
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

func (t *SpawnStatusTool) continueSubagent(
	ctx context.Context,
	taskID string,
	cb toolshared.AsyncCallback,
	args map[string]any,
) *toolshared.ToolResult {
	if taskID == "" {
		return toolshared.ErrorResult("task_id is required for action=continue")
	}
	message := strings.TrimSpace(stringArg(args, "message"))
	if message == "" {
		return toolshared.ErrorResult("message is required for action=continue")
	}
	if t.spawner == nil {
		return toolshared.ErrorResult("subagent spawner not configured")
	}

	sessionKey := toolshared.ToolSessionKey(ctx)
	status, ok := t.findStatus(sessionKey, taskID)
	if !ok {
		return toolshared.ErrorResult(fmt.Sprintf("No subagent found with ID: %s", taskID))
	}
	if status.Status == "" || status.Status == "running" {
		return toolshared.ErrorResult(fmt.Sprintf(
			"Subagent child_id=%s is still running; use action=steer or wait for its result",
			taskID,
		))
	}
	if status.Session == nil {
		return toolshared.ErrorResult(fmt.Sprintf(
			"Subagent child_id=%s has no retained session to continue",
			taskID,
		))
	}

	// Reserve admission before taking the roster entry, so a full pool does not
	// consume the continuation handle.
	slotHeld := false
	var slotRelease func()
	if waiter, ok := t.spawner.(SubTurnSlotWaiter); ok {
		release, err := waiter.WaitForSubTurnSlot(ctx)
		if err != nil {
			return toolshared.ErrorResult(fmt.Sprintf("Continue failed: %v", err)).WithError(err)
		}
		slotHeld = true
		slotRelease = release
	}

	if source, ok := t.provider.(SubagentContinuationSource); ok {
		taken, takenOK := source.TakeSubagent(sessionKey, taskID)
		if !takenOK {
			if slotRelease != nil {
				slotRelease()
			}
			return toolshared.ErrorResult(fmt.Sprintf(
				"Subagent child_id=%s is no longer available to continue", taskID,
			))
		}
		status = taken
	}

	cfg := SubTurnConfig{
		Goal:          message,
		TargetAgentID: status.AgentID,
		ChildID:       status.ID,
		Label:         status.Label,
		Session:       status.Session,
		Outcome:       &SubTurnOutcome{ChildID: status.ID},
		Critical:      true,
		SlotHeld:      slotHeld,
		SlotRelease:   slotRelease,
	}

	wait, _ := args["wait"].(bool)
	if wait {
		if slotRelease != nil {
			defer slotRelease()
		}
		cfg.Async = false
		result, err := t.spawner.SpawnSubTurn(ctx, cfg)
		if err != nil || result == nil {
			t.restoreContinuation(ctx, status)
			if err == nil {
				err = fmt.Errorf("continuation returned no result")
			}
			return toolshared.ErrorResult(fmt.Sprintf("Continue failed: %v", err)).WithError(err)
		}
		formatted := formatContinuationResult(status, message, result, cfg.Outcome)
		formatted.SuppressDelivery = result.SuppressDelivery
		return formatted
	}

	track := beginChild(ctx)
	deliverInternally := cb == nil && track == nil
	cfg.Async = deliverInternally

	go func() {
		if slotRelease != nil {
			defer slotRelease()
		}
		result := func() (continuationResult *toolshared.ToolResult) {
			defer func() {
				if r := recover(); r != nil {
					logger.ErrorCF("spawn_status", "continuation goroutine panic recovered",
						map[string]any{
							"child_id": status.ID,
							"panic":    fmt.Sprintf("%v", r),
							"stack":    string(debug.Stack()),
						})
					continuationResult = toolshared.ErrorResult("continuation failed unexpectedly").
						WithError(fmt.Errorf("continuation panic: %v", r))
				}
			}()

			res, err := t.spawner.SpawnSubTurn(ctx, cfg)
			if err != nil {
				t.restoreContinuation(ctx, status)
				return toolshared.ErrorResult(fmt.Sprintf("Continue failed: %v", err)).WithError(err)
			}
			if res == nil {
				t.restoreContinuation(ctx, status)
				return toolshared.ErrorResult("continuation returned no result")
			}
			formatted := formatContinuationResult(status, message, res, cfg.Outcome)
			formatted.SuppressDelivery = res.SuppressDelivery
			return formatted
		}()

		if result != nil && result.SuppressDelivery {
			// The continued child was stopped explicitly; release the parent's
			// join (if any) without queuing a duplicate canceled follow-up.
			if track != nil {
				track(nil)
			}
			return
		}
		if track != nil {
			track(result)
		} else if cb != nil {
			cb(ctx, result)
		}
	}()

	next := "You will receive its result as a follow-up message; do not poll, sleep or use exec to wait."
	if track != nil {
		next = "Its result is delivered to you automatically before you finish; " +
			"do not poll, sleep or use exec to wait."
	}
	return toolshared.AsyncResult(fmt.Sprintf(
		"Continued subagent child_id=%s\n%s", status.ID, next,
	))
}

func (t *SpawnStatusTool) findStatus(sessionKey, taskID string) (SubagentStatus, bool) {
	for _, status := range t.provider.ListSubagents(sessionKey) {
		if status.ID == taskID {
			return status, true
		}
	}
	return SubagentStatus{}, false
}

func (t *SpawnStatusTool) restoreContinuation(ctx context.Context, status SubagentStatus) {
	if source, ok := t.provider.(SubagentContinuationSource); ok {
		source.RestoreSubagent(toolshared.ToolSessionKey(ctx), status)
	}
}

func formatContinuationResult(
	status SubagentStatus,
	message string,
	result *toolshared.ToolResult,
	outcome *SubTurnOutcome,
) *toolshared.ToolResult {
	req := subagentRequest{
		ChildID:       status.ID,
		Label:         status.Label,
		Goal:          message,
		TargetAgentID: status.AgentID,
		Outcome:       outcome,
	}
	block := formatSubagentBlock(req, result)
	forUser := result.ForUser
	if forUser == "" {
		forUser = result.ContentForLLM()
	}
	if forUser != "" {
		forUser = textutil.TruncateBytes(forUser, 500)
	}
	return &toolshared.ToolResult{
		ForLLM:  block,
		ForUser: forUser,
		IsError: result.IsError || result.Err != nil,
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
		runningI := tasks[i].Status == "" || tasks[i].Status == "running"
		runningJ := tasks[j].Status == "" || tasks[j].Status == "running"
		if runningI != runningJ {
			return runningI
		}
		if runningI {
			if !tasks[i].StartedAt.Equal(tasks[j].StartedAt) {
				return tasks[i].StartedAt.Before(tasks[j].StartedAt)
			}
			return tasks[i].ID < tasks[j].ID
		}
		if !tasks[i].FinishedAt.Equal(tasks[j].FinishedAt) {
			return tasks[i].FinishedAt.After(tasks[j].FinishedAt)
		}
		return tasks[i].ID < tasks[j].ID
	})

	running := 0
	for _, task := range tasks {
		if task.Status == "" || task.Status == "running" {
			running++
		}
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Subagent status report (%d total, %d running):\n\n", len(tasks), running))
	for i := range tasks {
		sb.WriteString(spawnStatusFormatTask(&tasks[i]))
		sb.WriteString("\n\n")
	}

	return toolshared.NewToolResult(strings.TrimRight(sb.String(), "\n"))
}

// spawnStatusFormatTask renders a single SubagentStatus as a human-readable block.
func spawnStatusFormatTask(task *SubagentStatus) string {
	var sb strings.Builder

	status := task.Status
	if status == "" {
		status = "running"
	}
	header := fmt.Sprintf("[%s] status=%s", task.ID, status)
	if task.Label != "" {
		header += fmt.Sprintf(" label=%q", task.Label)
	}
	if status == "running" {
		if task.Phase != "" {
			header += fmt.Sprintf(" phase=%s", task.Phase)
		}
		if !task.StartedAt.IsZero() {
			header += " elapsed=" + formatSubagentDuration(time.Since(task.StartedAt))
		}
	} else {
		if task.Duration > 0 {
			header += " duration=" + formatSubagentDuration(task.Duration)
		}
		if task.Reason != "" {
			header += fmt.Sprintf(" reason=%q", task.Reason)
		}
		if !task.FinishedAt.IsZero() {
			header += " finished=" + task.FinishedAt.UTC().Format("2006-01-02 15:04:05 UTC")
		}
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
	if task.ResultSummary != "" {
		const maxResultLen = 300
		resultText := textutil.TruncateRunesWithSuffix(strings.TrimSpace(task.ResultSummary), maxResultLen, "…")
		sb.WriteString(fmt.Sprintf("\n  result: %s", resultText))
	}

	return sb.String()
}

func formatSubagentDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return d.Round(time.Second).String()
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
