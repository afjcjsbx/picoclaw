package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

type fakeSubagentStatusProvider struct {
	sessionKey string
	items      []SubagentStatus
}

func (f *fakeSubagentStatusProvider) ListSubagents(sessionKey string) []SubagentStatus {
	f.sessionKey = sessionKey
	return f.items
}

func TestSpawnStatusTool_Name(t *testing.T) {
	tool := NewSpawnStatusTool()
	if tool.Name() != "spawn_status" {
		t.Errorf("Expected name 'spawn_status', got '%s'", tool.Name())
	}
}

func TestSpawnStatusTool_Description(t *testing.T) {
	tool := NewSpawnStatusTool()

	desc := tool.Description()
	if desc == "" {
		t.Error("Description should not be empty")
	}
	if !strings.Contains(strings.ToLower(desc), "subagent") {
		t.Errorf("Description should mention 'subagent', got: %s", desc)
	}
	if !strings.Contains(strings.ToLower(desc), "running") {
		t.Errorf("Description should mention live/running subagents, got: %s", desc)
	}
}

func TestSpawnStatusTool_Parameters(t *testing.T) {
	tool := NewSpawnStatusTool()

	params := tool.Parameters()
	if params["type"] != "object" {
		t.Errorf("Expected type 'object', got: %v", params["type"])
	}
	props, ok := params["properties"].(map[string]any)
	if !ok {
		t.Fatal("Expected 'properties' to be a map")
	}
	if _, hasTaskID := props["task_id"]; !hasTaskID {
		t.Error("Expected 'task_id' parameter in properties")
	}
}

func TestSpawnStatusTool_NilProvider(t *testing.T) {
	tool := NewSpawnStatusTool()
	result := tool.Execute(context.Background(), map[string]any{})
	if !result.IsError {
		t.Error("Expected error result when provider is nil")
	}
}

func TestSpawnStatusTool_Empty(t *testing.T) {
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(&fakeSubagentStatusProvider{})

	result := tool.Execute(context.Background(), map[string]any{})
	if result.IsError {
		t.Fatalf("Expected success, got error: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "No subagents are running") {
		t.Errorf("Expected empty message, got: %s", result.ForLLM)
	}
}

func TestSpawnStatusTool_ScopesToCallerSession(t *testing.T) {
	provider := &fakeSubagentStatusProvider{}
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(provider)

	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-A")
	ctx = toolshared.WithToolSessionContext(ctx, "main", "agent:main:telegram:chat-A", nil)
	_ = tool.Execute(ctx, map[string]any{})

	if provider.sessionKey == "" {
		t.Fatal("provider did not receive the caller session key")
	}
	if !strings.Contains(provider.sessionKey, "chat-A") {
		t.Errorf("session key %q should identify the caller chat", provider.sessionKey)
	}
}

func TestSpawnStatusTool_ListRunning(t *testing.T) {
	now := time.Now()
	provider := &fakeSubagentStatusProvider{items: []SubagentStatus{
		{
			ID:        "subturn-7",
			Label:     "report",
			ParentID:  "subturn-root",
			AgentID:   "researcher",
			Task:      "Do task B",
			Phase:     "tools",
			Depth:     1,
			StartedAt: now.Add(time.Second),
		},
		{
			ID:        "subturn-5",
			ParentID:  "subturn-root",
			AgentID:   "main",
			Task:      "Do task A",
			Phase:     "running",
			Depth:     1,
			StartedAt: now,
		},
	}}
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(provider)

	result := tool.Execute(context.Background(), map[string]any{})
	if result.IsError {
		t.Fatalf("Expected success, got error: %s", result.ForLLM)
	}

	if !strings.Contains(result.ForLLM, "2 running") {
		t.Errorf("Expected running count in header, got: %s", result.ForLLM)
	}
	for _, want := range []string{"subturn-5", "subturn-7", "Do task A", "Do task B", "researcher", "phase=tools", `label="report"`} {
		if !strings.Contains(result.ForLLM, want) {
			t.Errorf("Expected %q in output, got:\n%s", want, result.ForLLM)
		}
	}
	if strings.Index(result.ForLLM, "subturn-5") > strings.Index(result.ForLLM, "subturn-7") {
		t.Errorf("tasks should be ordered by start time, got:\n%s", result.ForLLM)
	}
}

func TestSpawnStatusTool_GetByID(t *testing.T) {
	provider := &fakeSubagentStatusProvider{items: []SubagentStatus{
		{ID: "subturn-42", AgentID: "main", Task: "Specific task", Phase: "finalizing"},
	}}
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(provider)

	result := tool.Execute(context.Background(), map[string]any{"task_id": "subturn-42"})
	if result.IsError {
		t.Fatalf("Expected success, got error: %s", result.ForLLM)
	}
	for _, want := range []string{"subturn-42", "phase=finalizing", "Specific task"} {
		if !strings.Contains(result.ForLLM, want) {
			t.Errorf("Expected %q in output, got: %s", want, result.ForLLM)
		}
	}
}

func TestSpawnStatusTool_GetByID_NotFound(t *testing.T) {
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(&fakeSubagentStatusProvider{})

	result := tool.Execute(context.Background(), map[string]any{"task_id": "nonexistent-999"})
	if !result.IsError {
		t.Errorf("Expected error for nonexistent task, got: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "nonexistent-999") {
		t.Errorf("Expected task ID in error message, got: %s", result.ForLLM)
	}
}

func TestSpawnStatusTool_TaskID_NonString(t *testing.T) {
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(&fakeSubagentStatusProvider{})

	for _, badVal := range []any{42, 3.14, true, map[string]any{"x": 1}, []string{"a"}} {
		result := tool.Execute(context.Background(), map[string]any{"task_id": badVal})
		if !result.IsError {
			t.Errorf("Expected error for task_id=%T(%v), got success: %s", badVal, badVal, result.ForLLM)
		}
		if !strings.Contains(result.ForLLM, "task_id must be a string") {
			t.Errorf("Expected type-error message, got: %s", result.ForLLM)
		}
	}
}

func TestSpawnStatusFormatTask_TruncatesLongTask(t *testing.T) {
	short := "short task"
	rendered := spawnStatusFormatTask(&SubagentStatus{ID: "subturn-1", Task: short})
	if !strings.Contains(rendered, "task: "+short) {
		t.Errorf("short task should be kept verbatim, got %q", rendered)
	}

	got := spawnStatusFormatTask(&SubagentStatus{
		ID:   "subturn-2",
		Task: strings.Repeat("\u6f22", 400),
	})

	idx := strings.Index(got, "task: ")
	if idx < 0 {
		t.Fatalf("rendered task has no task line: %q", got)
	}
	task := got[idx+len("task: "):]

	if !strings.HasSuffix(task, "\u2026") {
		t.Errorf("expected ellipsis on truncated task, got %q", task)
	}
	// 300 kept runes plus the ellipsis; a byte-oriented cut would keep ~100.
	if n := utf8.RuneCountInString(task); n != 301 {
		t.Errorf("truncated task has %d runes, want 301", n)
	}
	if !utf8.ValidString(task) {
		t.Errorf("truncated task is not valid UTF-8: %q", task)
	}
}

type fakeSubagentController struct {
	stopped  string
	steered  string
	message  string
	stopErr  error
	steerErr error
}

func (f *fakeSubagentController) StopSubagent(sessionKey, childID string) error {
	f.stopped = childID
	return f.stopErr
}

func (f *fakeSubagentController) SteerSubagent(sessionKey, childID, message string) error {
	f.steered = childID
	f.message = message
	return f.steerErr
}

func TestSpawnStatusTool_StopAction(t *testing.T) {
	controller := &fakeSubagentController{}
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(&fakeSubagentStatusProvider{})
	tool.SetController(controller)

	result := tool.Execute(context.Background(), map[string]any{
		"action":  "stop",
		"task_id": "subturn-3",
	})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if controller.stopped != "subturn-3" {
		t.Errorf("Stopped = %q, want subturn-3", controller.stopped)
	}
	if !strings.Contains(result.ForLLM, "Stopped subagent child_id=subturn-3") {
		t.Errorf("unexpected output: %s", result.ForLLM)
	}
}

func TestSpawnStatusTool_SteerAction(t *testing.T) {
	controller := &fakeSubagentController{}
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(&fakeSubagentStatusProvider{})
	tool.SetController(controller)

	result := tool.Execute(context.Background(), map[string]any{
		"action":  "steer",
		"task_id": "subturn-4",
		"message": "focus on the pricing section",
	})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if controller.steered != "subturn-4" {
		t.Errorf("Steered = %q, want subturn-4", controller.steered)
	}
	if controller.message != "focus on the pricing section" {
		t.Errorf("message = %q", controller.message)
	}
}

func TestSpawnStatusTool_ControlValidation(t *testing.T) {
	tests := []struct {
		name       string
		controller SubagentController
		args       map[string]any
		wantErr    string
	}{
		{
			name:    "stop requires task id",
			args:    map[string]any{"action": "stop"},
			wantErr: "task_id is required",
		},
		{
			name:    "steer requires task id",
			args:    map[string]any{"action": "steer", "message": "go"},
			wantErr: "task_id is required",
		},
		{
			name:    "steer requires message",
			args:    map[string]any{"action": "steer", "task_id": "subturn-1"},
			wantErr: "message is required",
		},
		{
			name:    "unknown action",
			args:    map[string]any{"action": "pause"},
			wantErr: "unknown action",
		},
		{
			name:       "stop requires controller",
			controller: nil,
			args:       map[string]any{"action": "stop", "task_id": "subturn-1"},
			wantErr:    "controller not configured",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := NewSpawnStatusTool()
			tool.SetStatusProvider(&fakeSubagentStatusProvider{})
			tool.SetController(tt.controller)
			result := tool.Execute(context.Background(), tt.args)
			if !result.IsError {
				t.Fatalf("expected error %q, got: %s", tt.wantErr, result.ForLLM)
			}
			if !strings.Contains(result.ForLLM, tt.wantErr) {
				t.Errorf("error = %q, want %q", result.ForLLM, tt.wantErr)
			}
		})
	}
}

func TestSpawnStatusTool_StopControllerError(t *testing.T) {
	controller := &fakeSubagentController{stopErr: errors.New("no such child")}
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(&fakeSubagentStatusProvider{})
	tool.SetController(controller)

	result := tool.Execute(context.Background(), map[string]any{
		"action":  "stop",
		"task_id": "subturn-404",
	})
	if !result.IsError {
		t.Fatal("expected stop error")
	}
	if result.Err == nil || !strings.Contains(result.ForLLM, "no such child") {
		t.Errorf("error not propagated: %v / %s", result.Err, result.ForLLM)
	}
}

func TestSpawnStatusTool_ListsRecentCompleted(t *testing.T) {
	now := time.Now()
	provider := &fakeSubagentStatusProvider{items: []SubagentStatus{
		{
			ID: "subturn-1", Label: "running", Task: "live task",
			Status: "running", Phase: "tools", StartedAt: now.Add(-5 * time.Second),
		},
		{
			ID: "subturn-2", Label: "finished", Task: "finished task",
			Status: "completed", Duration: 2 * time.Second,
			FinishedAt: now.Add(-time.Minute), ResultSummary: "the full result",
		},
	}}
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(provider)

	result := tool.Execute(context.Background(), map[string]any{})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	for _, want := range []string{
		"2 total, 1 running",
		"[subturn-1] status=running",
		"[subturn-2] status=completed",
		"duration=2s",
		"result: the full result",
	} {
		if !strings.Contains(result.ForLLM, want) {
			t.Errorf("output missing %q:\n%s", want, result.ForLLM)
		}
	}
	if strings.Index(result.ForLLM, "subturn-1") > strings.Index(result.ForLLM, "subturn-2") {
		t.Errorf("running child should sort first:\n%s", result.ForLLM)
	}
}
