package tools

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type batchMockSpawner struct {
	mu      sync.Mutex
	configs []SubTurnConfig
	next    atomic.Int64
	max     int
	result  func(SubTurnConfig) *toolshared.ToolResult
}

func (m *batchMockSpawner) NextSubTurnID() string {
	return fmt.Sprintf("subturn-%d", m.next.Add(1))
}

func (m *batchMockSpawner) MaxSubTurnsPerCall() int {
	if m.max > 0 {
		return m.max
	}
	return 32
}

func (m *batchMockSpawner) SpawnSubTurn(_ context.Context, cfg SubTurnConfig) (*toolshared.ToolResult, error) {
	m.mu.Lock()
	m.configs = append(m.configs, cfg)
	m.mu.Unlock()
	if m.result != nil {
		return m.result(cfg), nil
	}
	return &toolshared.ToolResult{
		ForLLM:  "done: " + cfg.Goal,
		ForUser: "done",
	}, nil
}

func (m *batchMockSpawner) snapshot() []SubTurnConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]SubTurnConfig(nil), m.configs...)
}

func TestSpawnTool_BatchAckAndConsolidatedGroup(t *testing.T) {
	spawner := &batchMockSpawner{max: 3}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	results := make(chan *toolshared.ToolResult, 4)
	ack := tool.ExecuteAsync(context.Background(), map[string]any{
		"context": "shared background",
		"tasks": []any{
			map[string]any{"task": "first goal", "label": "first", "group": "research"},
			map[string]any{"task": "second goal", "label": "second", "group": "research"},
		},
	}, func(_ context.Context, result *toolshared.ToolResult) { results <- result })

	if ack == nil || ack.IsError {
		t.Fatalf("batch spawn should be acknowledged, got: %+v", ack)
	}
	for _, want := range []string{
		"Spawned 2 subagents",
		"batch=batch-subturn-1",
		"child_id=subturn-1",
		"child_id=subturn-2",
		`label="first"`,
		`group="research"`,
		"first goal",
		"second goal",
	} {
		if !strings.Contains(ack.ForLLM, want) {
			t.Errorf("ack missing %q:\n%s", want, ack.ForLLM)
		}
	}

	select {
	case result := <-results:
		for _, want := range []string{
			"[batch batch-subturn-1]",
			"[Subagent group result]",
			"tasks=2",
			"completed=2",
			"first goal",
			"second goal",
		} {
			if !strings.Contains(result.ForLLM, want) {
				t.Errorf("consolidated result missing %q:\n%s", want, result.ForLLM)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("batch callback never ran")
	}

	configs := spawner.snapshot()
	if len(configs) != 2 {
		t.Fatalf("spawner calls = %d, want 2", len(configs))
	}
	byGoal := map[string]SubTurnConfig{}
	for _, cfg := range configs {
		byGoal[cfg.Goal] = cfg
	}
	for _, wantGoal := range []string{"first goal", "second goal"} {
		cfg, ok := byGoal[wantGoal]
		if !ok {
			t.Errorf("no spawn config for goal %q", wantGoal)
			continue
		}
		if cfg.Context != "shared background" {
			t.Errorf("config[%q].Context = %q", wantGoal, cfg.Context)
		}
	}
}

func TestSpawnTool_SuppressedResultIsNotDelivered(t *testing.T) {
	spawner := &batchMockSpawner{
		max: 3,
		result: func(SubTurnConfig) *toolshared.ToolResult {
			return &toolshared.ToolResult{
				ForLLM:           "canceled child",
				SuppressDelivery: true,
			}
		},
	}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	results := make(chan *toolshared.ToolResult, 1)
	ack := tool.ExecuteAsync(context.Background(), map[string]any{
		"task": "stopped child",
	}, func(_ context.Context, result *toolshared.ToolResult) { results <- result })
	if ack == nil || ack.IsError {
		t.Fatalf("spawn should be acknowledged, got: %+v", ack)
	}

	select {
	case result := <-results:
		t.Fatalf("suppressed result was delivered: %+v", result)
	case <-time.After(300 * time.Millisecond):
	}
}

type recordingChildTracker struct {
	results chan *toolshared.ToolResult
}

func (t *recordingChildTracker) Begin() func(*toolshared.ToolResult) {
	return func(result *toolshared.ToolResult) { t.results <- result }
}

func TestSpawnTool_SuppressedResultReleasesTrackerWithoutMessage(t *testing.T) {
	spawner := &batchMockSpawner{
		max: 3,
		result: func(SubTurnConfig) *toolshared.ToolResult {
			return &toolshared.ToolResult{
				ForLLM:           "canceled child",
				SuppressDelivery: true,
			}
		},
	}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	tracker := &recordingChildTracker{results: make(chan *toolshared.ToolResult, 1)}
	ctx := WithChildTracker(context.Background(), tracker)
	ack := tool.ExecuteAsync(ctx, map[string]any{"task": "stopped child"}, nil)
	if ack == nil || ack.IsError {
		t.Fatalf("spawn should be acknowledged, got: %+v", ack)
	}

	select {
	case result := <-tracker.results:
		if result != nil {
			t.Fatalf("tracker received a message for a suppressed result: %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("suppressed result never released the child tracker")
	}
}

func TestSpawnTool_BatchHonorsMaxConcurrent(t *testing.T) {
	spawner := &batchMockSpawner{max: 2}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	ack := tool.ExecuteAsync(context.Background(), map[string]any{
		"tasks": []any{
			map[string]any{"task": "a"},
			map[string]any{"task": "b"},
			map[string]any{"task": "c"},
		},
	}, func(context.Context, *toolshared.ToolResult) {})

	if ack == nil || !ack.IsError {
		t.Fatalf("expected batch cap error, got: %+v", ack)
	}
	if !strings.Contains(ack.ForLLM, "max_concurrent allows 2") {
		t.Errorf("error should mention max_concurrent, got: %s", ack.ForLLM)
	}
}

func TestSpawnTool_RejectsTaskAndTasksTogether(t *testing.T) {
	tool := NewSpawnTool()
	tool.SetSpawner(&batchMockSpawner{max: 3})

	ack := tool.ExecuteAsync(context.Background(), map[string]any{
		"task":  "single",
		"tasks": []any{map[string]any{"task": "batch"}},
	}, func(context.Context, *toolshared.ToolResult) {})

	if ack == nil || !ack.IsError {
		t.Fatalf("expected task/tasks conflict error, got: %+v", ack)
	}
	if !strings.Contains(ack.ForLLM, "either task or tasks") {
		t.Errorf("unexpected error: %s", ack.ForLLM)
	}
}

func TestSpawnTool_OutputSchemaMarksInvalidResult(t *testing.T) {
	spawner := &batchMockSpawner{
		max: 3,
		result: func(SubTurnConfig) *toolshared.ToolResult {
			return &toolshared.ToolResult{ForLLM: `{"wrong":true}`}
		},
	}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	results := make(chan *toolshared.ToolResult, 1)
	ack := tool.ExecuteAsync(context.Background(), map[string]any{
		"task": "write json",
		"output_schema": map[string]any{
			"type":     "object",
			"required": []any{"name"},
			"properties": map[string]any{
				"name": map[string]any{"type": "string"},
			},
		},
	}, func(_ context.Context, result *toolshared.ToolResult) { results <- result })
	if ack == nil || ack.IsError {
		t.Fatalf("spawn should be acknowledged, got: %+v", ack)
	}

	select {
	case result := <-results:
		for _, want := range []string{"schema_valid=false", "required property is missing"} {
			if !strings.Contains(result.ForLLM, want) {
				t.Errorf("result missing %q:\n%s", want, result.ForLLM)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("callback never ran")
	}
}

func TestValidateOutputSchema(t *testing.T) {
	schema := map[string]any{
		"type":     "object",
		"required": []any{"name", "count"},
		"properties": map[string]any{
			"name":  map[string]any{"type": "string", "minLength": float64(2)},
			"count": map[string]any{"type": "integer"},
			"tags": map[string]any{
				"type":  "array",
				"items": map[string]any{"type": "string"},
			},
		},
	}

	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "valid", content: `{"name":"ok","count":3,"tags":["a","b"]}`},
		{name: "invalid json", content: `not json`, wantErr: "not valid JSON"},
		{name: "missing required", content: `{"name":"ok"}`, wantErr: "count: required property is missing"},
		{name: "wrong type", content: `{"name":"ok","count":"three"}`, wantErr: "count: expected integer"},
		{name: "short string", content: `{"name":"x","count":3}`, wantErr: "shorter than 2 characters"},
		{name: "bad item", content: `{"name":"ok","count":3,"tags":[1]}`, wantErr: "tags[0]: expected string"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errors := validateOutputSchema(tt.content, schema)
			if tt.wantErr == "" {
				if len(errors) != 0 {
					t.Fatalf("unexpected errors: %v", errors)
				}
				return
			}
			if len(errors) == 0 {
				t.Fatalf("expected error containing %q, got none", tt.wantErr)
			}
			if !strings.Contains(errors[0], tt.wantErr) {
				t.Errorf("error = %q, want %q", errors[0], tt.wantErr)
			}
		})
	}
}

func TestFormatSubagentBlockStructuredFields(t *testing.T) {
	req := subagentRequest{
		ChildID: "subturn-9",
		Goal:    "write the report",
		Label:   "report",
		Group:   "research",
		Outcome: &SubTurnOutcome{
			ChildID:      "subturn-9",
			Status:       SubTurnStatusTimeout,
			Reason:       "inactivity",
			Duration:     1500 * time.Millisecond,
			ResultLen:    42,
			Truncated:    true,
			SpillPath:    "/tmp/out.txt",
			TimeoutPhase: "tools",
			LastEventAge: 30 * time.Second,
			Outstanding: []SubTurnOutstanding{
				{Kind: "shell", ID: "sess-1", Detail: "npm run dev"},
				{Kind: "subagent", ID: "subturn-10", Detail: "helper, running: watch logs"},
			},
		},
	}
	result := &toolshared.ToolResult{ForLLM: "partial output"}

	block := formatSubagentBlock(req, result)
	for _, want := range []string{
		"child_id=subturn-9",
		"status=timeout",
		"duration_ms=1500",
		"truncated=true",
		`reason="inactivity"`,
		`group="research"`,
		`label="report"`,
		"timeout_phase=tools",
		"last_event_age_ms=30000",
		"full_output=/tmp/out.txt",
		"Goal:\nwrite the report",
		"Result:\npartial output",
		"outstanding:",
		"- shell (sess-1): npm run dev",
		"- subagent subturn-10 (helper, running: watch logs)",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("block missing %q:\n%s", want, block)
		}
	}
}

func TestSpawnTool_WaitReturnsSynchronousResult(t *testing.T) {
	spawner := &batchMockSpawner{max: 3}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	result := tool.Execute(context.Background(), map[string]any{
		"task": "write the report",
		"wait": true,
	})
	if result == nil || result.IsError {
		t.Fatalf("wait spawn failed: %+v", result)
	}
	if result.Async {
		t.Error("wait=true must return a synchronous result")
	}
	for _, want := range []string{
		"[Subagent result]",
		"status=completed",
		"Goal:\nwrite the report",
		"done: write the report",
	} {
		if !strings.Contains(result.ForLLM, want) {
			t.Errorf("result missing %q:\n%s", want, result.ForLLM)
		}
	}
}

func TestSpawnTool_WaitBatchReturnsOneResult(t *testing.T) {
	spawner := &batchMockSpawner{max: 3}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	result := tool.Execute(context.Background(), map[string]any{
		"wait": true,
		"tasks": []any{
			map[string]any{"task": "first"},
			map[string]any{"task": "second"},
		},
	})
	if result == nil || result.IsError {
		t.Fatalf("wait batch failed: %+v", result)
	}
	if result.Async {
		t.Error("wait=true batch must return a synchronous result")
	}
	for _, want := range []string{
		"[Spawn batch result]",
		"tasks=2",
		"completed=2",
		"first",
		"second",
	} {
		if !strings.Contains(result.ForLLM, want) {
			t.Errorf("batch result missing %q:\n%s", want, result.ForLLM)
		}
	}
}
