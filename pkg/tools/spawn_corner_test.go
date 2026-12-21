package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestSpawnTool_BatchItemValidationErrors(t *testing.T) {
	tool := NewSpawnTool()
	tool.SetSpawner(&batchMockSpawner{max: 3})

	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			name: "empty batch",
			args: map[string]any{"tasks": []any{}},
			want: "at least one task",
		},
		{
			name: "non-object item",
			args: map[string]any{"tasks": []any{"just a string"}},
			want: "tasks must be an array of objects",
		},
		{
			name: "missing task",
			args: map[string]any{"tasks": []any{map[string]any{"label": "x"}}},
			want: `tasks[0]: task is required and must be a non-empty string`,
		},
		{
			name: "blank task in second item",
			args: map[string]any{"tasks": []any{
				map[string]any{"task": "ok"},
				map[string]any{"task": "   "},
			}},
			want: `tasks[1]: task is required and must be a non-empty string`,
		},
		{
			name: "negative timeout",
			args: map[string]any{"tasks": []any{map[string]any{
				"task": "ok", "timeout_seconds": float64(-1),
			}}},
			want: `tasks[0]: timeout_seconds must not be negative`,
		},
		{
			name: "non-object output schema",
			args: map[string]any{"tasks": []any{map[string]any{
				"task": "ok", "output_schema": "not-a-schema",
			}}},
			want: `tasks[0]: output_schema must be an object`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Execute goes straight to the tool; registry-level typos are
			// covered by TestSpawnTool_RegistryRejectsUnknownBatchItemField.
			result := tool.Execute(context.Background(), tt.args)
			if result == nil || !result.IsError {
				t.Fatalf("expected error %q, got %+v", tt.want, result)
			}
			if !strings.Contains(result.ForLLM, tt.want) {
				t.Fatalf("error = %q, want substring %q", result.ForLLM, tt.want)
			}
		})
	}
}

func TestSpawnTool_RegistryRejectsUnknownBatchItemField(t *testing.T) {
	tool := NewSpawnTool()
	tool.SetSpawner(&batchMockSpawner{max: 3})
	registry := NewToolRegistry()
	registry.Register(tool)

	result := registry.Execute(context.Background(), "spawn", map[string]any{
		"tasks": []any{map[string]any{"task": "ok", "tsak": "typo"}},
	})
	if result == nil || !result.IsError {
		t.Fatalf("expected registry error, got %+v", result)
	}
	if !strings.Contains(result.ForLLM, `unexpected property "tsak"`) {
		t.Fatalf("error = %q", result.ForLLM)
	}
}

func TestSpawnTool_RegistryAcceptsTopLevelGroup(t *testing.T) {
	tool := NewSpawnTool()
	tool.SetSpawner(&batchMockSpawner{max: 3})
	registry := NewToolRegistry()
	registry.Register(tool)

	result := registry.Execute(context.Background(), "spawn", map[string]any{
		"task":  "single goal",
		"group": "alpha",
		"wait":  true,
	})
	if result == nil || result.IsError {
		t.Fatalf("registry rejected top-level group: %+v", result)
	}
	if !strings.Contains(result.ForLLM, `group="alpha"`) {
		t.Fatalf("result does not carry the group: %s", result.ForLLM)
	}
}

func TestSpawnTool_BatchTopLevelGroupIsDefault(t *testing.T) {
	spawner := &batchMockSpawner{max: 3}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	results := make(chan *toolshared.ToolResult, 3)
	ack := tool.ExecuteAsync(context.Background(), map[string]any{
		"group": "shared",
		"tasks": []any{
			map[string]any{"task": "inherit group"},
			map[string]any{"task": "override group", "group": "own"},
			map[string]any{"task": "override with empty group", "group": ""},
		},
	}, func(_ context.Context, result *toolshared.ToolResult) { results <- result })
	if ack == nil || ack.IsError {
		t.Fatalf("batch spawn should be acknowledged, got: %+v", ack)
	}

	var delivered []string
	for i := 0; i < 3; i++ {
		select {
		case result := <-results:
			delivered = append(delivered, result.ForLLM)
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of 3 group results arrived", i)
		}
	}
	joined := strings.Join(delivered, "\n")
	if !strings.Contains(joined, "inherit group") || !strings.Contains(joined, "override group") {
		t.Fatalf("missing batch results:\n%s", joined)
	}
	// The inherited group is shared with nothing else; item-level values win,
	// including an explicit empty group that opts out of the top-level default.
	if strings.Count(joined, `group="shared"`) != 1 {
		t.Errorf("top-level group should apply to exactly one item:\n%s", joined)
	}
}

func TestSpawnTool_BatchDefaultsMergeIntoItems(t *testing.T) {
	spawner := &batchMockSpawner{max: 3}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	result := tool.Execute(context.Background(), map[string]any{
		"wait":            true,
		"context":         "shared context",
		"timeout_seconds": float64(30),
		"tasks": []any{
			map[string]any{"task": "inherit all"},
			map[string]any{"task": "override", "context": "own context", "timeout_seconds": float64(5)},
		},
	})
	if result == nil || result.IsError {
		t.Fatalf("batch failed: %+v", result)
	}

	configs := spawner.snapshot()
	byGoal := map[string]SubTurnConfig{}
	for _, cfg := range configs {
		byGoal[cfg.Goal] = cfg
	}
	if got := byGoal["inherit all"]; got.Context != "shared context" || got.Timeout != 30*time.Second {
		t.Errorf("inherited config = %+v", got)
	}
	if got := byGoal["override"]; got.Context != "own context" || got.Timeout != 5*time.Second {
		t.Errorf("overridden config = %+v", got)
	}
}

func TestSpawnTool_BatchDifferentGroupsDeliverSeparateResults(t *testing.T) {
	spawner := &batchMockSpawner{max: 3}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	results := make(chan *toolshared.ToolResult, 4)
	ack := tool.ExecuteAsync(context.Background(), map[string]any{
		"tasks": []any{
			map[string]any{"task": "alpha goal", "group": "alpha"},
			map[string]any{"task": "beta goal", "group": "beta"},
		},
	}, func(_ context.Context, result *toolshared.ToolResult) { results <- result })
	if ack == nil || ack.IsError {
		t.Fatalf("batch spawn should be acknowledged, got: %+v", ack)
	}

	var delivered []string
	for i := 0; i < 2; i++ {
		select {
		case result := <-results:
			delivered = append(delivered, result.ForLLM)
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of 2 group results arrived", i)
		}
	}
	joined := strings.Join(delivered, "\n")
	for _, want := range []string{`group="alpha"`, `group="beta"`, "alpha goal", "beta goal"} {
		if !strings.Contains(joined, want) {
			t.Errorf("delivered results missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "[Subagent group result]") {
		t.Error("single-task groups should not be rendered as a group result")
	}
}

func TestSpawnTool_WaitBatchMixedStatuses(t *testing.T) {
	spawner := &batchMockSpawner{
		max: 3,
		result: func(cfg SubTurnConfig) *toolshared.ToolResult {
			if strings.Contains(cfg.Goal, "fail") {
				return toolshared.ErrorResult("child failed")
			}
			return &toolshared.ToolResult{ForLLM: "done: " + cfg.Goal}
		},
	}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	result := tool.Execute(context.Background(), map[string]any{
		"wait": true,
		"tasks": []any{
			map[string]any{"task": "succeed"},
			map[string]any{"task": "fail"},
		},
	})
	if result == nil {
		t.Fatal("batch returned nil")
	}
	if result.IsError {
		t.Fatalf("mixed batch should not be a total failure: %s", result.ForLLM)
	}
	for _, want := range []string{"completed=1", "failed=1", "succeed", "fail"} {
		if !strings.Contains(result.ForLLM, want) {
			t.Errorf("result missing %q:\n%s", want, result.ForLLM)
		}
	}
}

// slotWaiterSpawner admits the first slot and refuses the second, emulating a
// pool that fills between admissions.
type slotWaiterSpawner struct {
	*batchMockSpawner
	mu       sync.Mutex
	acquired int
	releases int
}

func (s *slotWaiterSpawner) WaitForSubTurnSlot(context.Context) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.acquired >= 1 {
		return nil, fmt.Errorf("pool full")
	}
	s.acquired++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.releases++
	}, nil
}

func TestSpawnTool_BatchSlotFailureReleasesAdmittedSlots(t *testing.T) {
	spawner := &slotWaiterSpawner{batchMockSpawner: &batchMockSpawner{max: 3}}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	result := tool.Execute(context.Background(), map[string]any{
		"tasks": []any{
			map[string]any{"task": "first"},
			map[string]any{"task": "second"},
		},
	})
	if result == nil || !result.IsError {
		t.Fatalf("expected admission failure, got %+v", result)
	}
	if !strings.Contains(result.ForLLM, "pool full") {
		t.Fatalf("error = %q, want pool full", result.ForLLM)
	}
	if configs := spawner.snapshot(); len(configs) != 0 {
		t.Errorf("no child should start after admission failure, started %d", len(configs))
	}
	spawner.mu.Lock()
	defer spawner.mu.Unlock()
	if spawner.releases != 1 {
		t.Errorf("released slots = %d, want 1", spawner.releases)
	}
}

func TestSpawnTool_BatchSuppressedItemDoesNotBlockOthers(t *testing.T) {
	spawner := &batchMockSpawner{
		max: 3,
		result: func(cfg SubTurnConfig) *toolshared.ToolResult {
			if strings.Contains(cfg.Goal, "stopped") {
				return &toolshared.ToolResult{ForLLM: "canceled child", SuppressDelivery: true}
			}
			return &toolshared.ToolResult{ForLLM: "done: " + cfg.Goal}
		},
	}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	results := make(chan *toolshared.ToolResult, 2)
	ack := tool.ExecuteAsync(context.Background(), map[string]any{
		"tasks": []any{
			map[string]any{"task": "stopped goal", "group": "shared"},
			map[string]any{"task": "ok goal", "group": "shared"},
		},
	}, func(_ context.Context, result *toolshared.ToolResult) { results <- result })
	if ack == nil || ack.IsError {
		t.Fatalf("batch spawn should be acknowledged, got: %+v", ack)
	}

	select {
	case result := <-results:
		if strings.Contains(result.ForLLM, "canceled child") {
			t.Fatalf("suppressed item leaked into the delivered result: %s", result.ForLLM)
		}
		if !strings.Contains(result.ForLLM, "ok goal") {
			t.Fatalf("delivered result missing the surviving item: %s", result.ForLLM)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("surviving item was not delivered")
	}
	select {
	case extra := <-results:
		t.Fatalf("unexpected extra delivery: %+v", extra)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestSpawnTool_NoArguments(t *testing.T) {
	tool := NewSpawnTool()
	tool.SetSpawner(&batchMockSpawner{max: 3})

	result := tool.Execute(context.Background(), map[string]any{})
	if result == nil || !result.IsError {
		t.Fatalf("expected error, got %+v", result)
	}
	if !strings.Contains(result.ForLLM, "task is required") {
		t.Fatalf("error = %q, want task required", result.ForLLM)
	}
}

func TestSpawnTool_SpawnerErrorIsReported(t *testing.T) {
	spawner := &batchMockSpawner{
		max: 3,
		result: func(SubTurnConfig) *toolshared.ToolResult {
			return toolshared.ErrorResult("spawner exploded").WithError(errors.New("spawner exploded"))
		},
	}
	tool := NewSpawnTool()
	tool.SetSpawner(spawner)

	result := tool.Execute(context.Background(), map[string]any{"task": "x", "wait": true})
	if result == nil || !result.IsError {
		t.Fatalf("expected error result, got %+v", result)
	}
	if !strings.Contains(result.ForLLM, "spawner exploded") {
		t.Fatalf("error = %q", result.ForLLM)
	}
}
