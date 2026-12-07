package tools

import (
	"context"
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
