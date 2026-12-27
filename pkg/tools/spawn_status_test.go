package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type fakeSubagentStatusProvider struct {
	sessionKey string
	items      []SubagentStatus
	takenID    string
	restored   *SubagentStatus
}

func (f *fakeSubagentStatusProvider) ListSubagents(sessionKey string) []SubagentStatus {
	f.sessionKey = sessionKey
	return f.items
}

func (f *fakeSubagentStatusProvider) TakeSubagent(_ string, childID string) (SubagentStatus, bool) {
	for i, item := range f.items {
		if item.ID != childID {
			continue
		}
		f.takenID = childID
		f.items = append(f.items[:i], f.items[i+1:]...)
		return item, true
	}
	return SubagentStatus{}, false
}

func (f *fakeSubagentStatusProvider) RestoreSubagent(_ string, status SubagentStatus) {
	f.restored = &status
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
	if !strings.Contains(result.ForLLM, "No subagent found with ID: nonexistent-999") {
		t.Errorf("Expected actionable not-found error, got: %s", result.ForLLM)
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

func TestSpawnStatusTool_UnknownActionMentionsContinue(t *testing.T) {
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(&fakeSubagentStatusProvider{})

	result := tool.Execute(context.Background(), map[string]any{"action": "pause"})
	if !result.IsError {
		t.Fatal("expected error for unknown action")
	}
	for _, want := range []string{"list", "continue", "stop", "steer"} {
		if !strings.Contains(result.ForLLM, want) {
			t.Errorf("unknown-action error should mention %q: %s", want, result.ForLLM)
		}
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

type fakeSessionStore struct{ history []providers.Message }

func (f *fakeSessionStore) GetHistory(context.Context, string) ([]providers.Message, error) {
	return append([]providers.Message(nil), f.history...), nil
}
func (f *fakeSessionStore) GetSummary(context.Context, string) (string, error) { return "", nil }
func (f *fakeSessionStore) AddMessage(_ context.Context, _, role, content string) error {
	f.history = append(f.history, providers.Message{Role: role, Content: content})
	return nil
}

func (f *fakeSessionStore) AddFullMessage(_ context.Context, _ string, msg providers.Message) error {
	f.history = append(f.history, msg)
	return nil
}
func (f *fakeSessionStore) SetSummary(context.Context, string, string) error { return nil }
func (f *fakeSessionStore) SetHistory(_ context.Context, _ string, history []providers.Message) error {
	f.history = append([]providers.Message(nil), history...)
	return nil
}

func (f *fakeSessionStore) TruncateHistory(_ context.Context, _ string, keepLast int) error {
	if keepLast <= 0 {
		f.history = nil
		return nil
	}
	if keepLast < len(f.history) {
		f.history = f.history[len(f.history)-keepLast:]
	}
	return nil
}
func (f *fakeSessionStore) Save(context.Context, string) error { return nil }
func (f *fakeSessionStore) ListSessions() []string             { return nil }
func (f *fakeSessionStore) Close() error                       { return nil }

type fakeContinueSpawner struct {
	cfg      SubTurnConfig
	calls    int
	err      error
	suppress bool
}

func (f *fakeContinueSpawner) SpawnSubTurn(_ context.Context, cfg SubTurnConfig) (*toolshared.ToolResult, error) {
	f.cfg = cfg
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return &toolshared.ToolResult{
		ForLLM:           "follow-up done",
		ForUser:          "follow-up done",
		SuppressDelivery: f.suppress,
	}, nil
}

func TestSpawnStatusTool_ContinueWait(t *testing.T) {
	session := &fakeSessionStore{history: []providers.Message{{Role: "assistant", Content: "first round"}}}
	provider := &fakeSubagentStatusProvider{items: []SubagentStatus{{
		ID: "subturn-1", Label: "worker", AgentID: "helper", Task: "first task",
		Status: "completed", Session: session,
	}}}
	spawner := &fakeContinueSpawner{}
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(provider)
	tool.SetSpawner(spawner)

	result := tool.Execute(context.Background(), map[string]any{
		"action":  "continue",
		"task_id": "subturn-1",
		"message": "follow up please",
		"wait":    true,
	})
	if result == nil || result.IsError {
		t.Fatalf("continue failed: %+v", result)
	}
	if spawner.calls != 1 {
		t.Fatalf("spawner calls = %d, want 1", spawner.calls)
	}
	if spawner.cfg.Session != session {
		t.Fatal("continuation did not reuse the child session")
	}
	if spawner.cfg.Goal != "follow up please" || spawner.cfg.ChildID != "subturn-1" {
		t.Fatalf("config = %+v", spawner.cfg)
	}
	if spawner.cfg.TargetAgentID != "helper" || spawner.cfg.Label != "worker" {
		t.Fatalf("config target/label = %+v", spawner.cfg)
	}
	if provider.takenID != "subturn-1" {
		t.Fatalf("provider TakeSubagent = %q", provider.takenID)
	}
	for _, want := range []string{"[Subagent result]", "child_id=subturn-1", "Goal:\nfollow up please", "follow-up done"} {
		if !strings.Contains(result.ForLLM, want) {
			t.Errorf("result missing %q:\n%s", want, result.ForLLM)
		}
	}
}

func TestSpawnStatusTool_ContinueAsync(t *testing.T) {
	session := &fakeSessionStore{}
	provider := &fakeSubagentStatusProvider{items: []SubagentStatus{{
		ID: "subturn-1", Status: "completed", Session: session,
	}}}
	spawner := &fakeContinueSpawner{}
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(provider)
	tool.SetSpawner(spawner)

	results := make(chan *toolshared.ToolResult, 1)
	ack := tool.ExecuteAsync(context.Background(), map[string]any{
		"action":  "continue",
		"task_id": "subturn-1",
		"message": "continue async",
	}, func(_ context.Context, result *toolshared.ToolResult) { results <- result })
	if ack == nil || ack.IsError || !ack.Async {
		t.Fatalf("ack = %+v, want async success", ack)
	}
	select {
	case result := <-results:
		if !strings.Contains(result.ForLLM, "follow-up done") {
			t.Fatalf("callback result = %s", result.ForLLM)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("callback never ran")
	}
}

func TestSpawnStatusTool_ContinueSuppressedResultIsNotDelivered(t *testing.T) {
	session := &fakeSessionStore{}
	provider := &fakeSubagentStatusProvider{items: []SubagentStatus{{
		ID: "subturn-1", Status: "completed", Session: session,
	}}}
	spawner := &fakeContinueSpawner{suppress: true}
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(provider)
	tool.SetSpawner(spawner)

	results := make(chan *toolshared.ToolResult, 1)
	ack := tool.ExecuteAsync(context.Background(), map[string]any{
		"action":  "continue",
		"task_id": "subturn-1",
		"message": "stop this continuation",
	}, func(_ context.Context, result *toolshared.ToolResult) { results <- result })
	if ack == nil || ack.IsError || !ack.Async {
		t.Fatalf("ack = %+v, want async success", ack)
	}

	select {
	case result := <-results:
		t.Fatalf("suppressed continuation was delivered: %+v", result)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestSpawnStatusTool_ContinueValidation(t *testing.T) {
	tests := []struct {
		name    string
		status  SubagentStatus
		args    map[string]any
		wantErr string
	}{
		{
			name:    "missing message",
			status:  SubagentStatus{ID: "subturn-1", Status: "completed", Session: &fakeSessionStore{}},
			args:    map[string]any{"action": "continue", "task_id": "subturn-1"},
			wantErr: "message is required",
		},
		{
			name:    "running child",
			status:  SubagentStatus{ID: "subturn-1", Status: "running"},
			args:    map[string]any{"action": "continue", "task_id": "subturn-1", "message": "go"},
			wantErr: "still running",
		},
		{
			name:    "missing session",
			status:  SubagentStatus{ID: "subturn-1", Status: "completed"},
			args:    map[string]any{"action": "continue", "task_id": "subturn-1", "message": "go"},
			wantErr: "no retained session",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &fakeSubagentStatusProvider{items: []SubagentStatus{tt.status}}
			tool := NewSpawnStatusTool()
			tool.SetStatusProvider(provider)
			tool.SetSpawner(&fakeContinueSpawner{})
			result := tool.Execute(context.Background(), tt.args)
			if !result.IsError || !strings.Contains(result.ForLLM, tt.wantErr) {
				t.Fatalf("result = %+v, want error %q", result, tt.wantErr)
			}
		})
	}
}

func TestSpawnStatusTool_ContinueFailureRestoresRoster(t *testing.T) {
	session := &fakeSessionStore{}
	provider := &fakeSubagentStatusProvider{items: []SubagentStatus{{
		ID: "subturn-1", Status: "completed", Session: session,
	}}}
	tool := NewSpawnStatusTool()
	tool.SetStatusProvider(provider)
	tool.SetSpawner(&fakeContinueSpawner{err: errors.New("engine failed")})

	result := tool.Execute(context.Background(), map[string]any{
		"action":  "continue",
		"task_id": "subturn-1",
		"message": "retry",
		"wait":    true,
	})
	if !result.IsError || !strings.Contains(result.ForLLM, "engine failed") {
		t.Fatalf("result = %+v", result)
	}
	if provider.restored == nil || provider.restored.ID != "subturn-1" {
		t.Fatalf("restored = %+v, want subturn-1", provider.restored)
	}
}
