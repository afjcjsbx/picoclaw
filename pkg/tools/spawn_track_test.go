package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type recTracker struct{ got chan *toolshared.ToolResult }

func (r *recTracker) Begin() func(*toolshared.ToolResult) {
	return func(res *toolshared.ToolResult) { r.got <- res }
}

func TestSpawnTool_TrackedAckAndAttribution(t *testing.T) {
	tool := NewSpawnTool()
	tool.SetSpawner(&mockSpawner{})
	tr := &recTracker{got: make(chan *toolshared.ToolResult, 1)}

	res := tool.Execute(
		WithChildTracker(context.Background(), tr),
		map[string]any{"task": "t", "label": "pricing", "agent_id": "researcher"},
	)
	if !strings.Contains(res.ForLLM, "before you finish") {
		t.Errorf("tracked ack should say the result is delivered before finishing, got: %s", res.ForLLM)
	}

	select {
	case r := <-tr.got:
		if !strings.HasPrefix(r.ForLLM, "[Subagent result]") {
			t.Errorf("result should start with the structured header, got: %s", r.ForLLM)
		}
		for _, want := range []string{`label="pricing"`, "agent=researcher", "status=completed"} {
			if !strings.Contains(r.ForLLM, want) {
				t.Errorf("result should contain %q, got: %s", want, r.ForLLM)
			}
		}
	case <-time.After(time.Second):
		t.Fatal("tracker never received the child result")
	}
}

type sharedResultSpawner struct{ res *toolshared.ToolResult }

func (s *sharedResultSpawner) SpawnSubTurn(context.Context, SubTurnConfig) (*toolshared.ToolResult, error) {
	return s.res, nil
}

// With Async=true the real spawner has already handed the same *ToolResult to
// the parent's pendingResults, so the attribution prefix must not mutate it.
func TestSpawnTool_AttributionDoesNotMutateSharedResult(t *testing.T) {
	shared := &toolshared.ToolResult{ForLLM: "body"}
	tool := NewSpawnTool()
	tool.SetSpawner(&sharedResultSpawner{res: shared})

	got := make(chan *toolshared.ToolResult, 1)
	tool.ExecuteAsync(context.Background(), map[string]any{"task": "t", "label": "x"},
		func(_ context.Context, r *toolshared.ToolResult) { got <- r })

	select {
	case r := <-got:
		if !strings.HasPrefix(r.ForLLM, "[Subagent result]") || !strings.Contains(r.ForLLM, `label="x"`) {
			t.Errorf("callback result should carry the structured attribution, got: %s", r.ForLLM)
		}
	case <-time.After(time.Second):
		t.Fatal("callback never ran")
	}
	if shared.ForLLM != "body" {
		t.Errorf("shared result was mutated: %q", shared.ForLLM)
	}
}
