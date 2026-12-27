package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestSpawnStatusContinueReusesChildSession(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()
	provider := &contractProvider{response: "round response"}
	useContractProvider(t, al, provider)

	parent := newContractParent(t, al)
	firstOutcome := &tools.SubTurnOutcome{}
	_, err := spawnSubTurn(context.Background(), al, parent, tools.SubTurnConfig{
		Goal:    "first round",
		Label:   "worker",
		Outcome: firstOutcome,
	})
	if err != nil {
		t.Fatalf("first spawn: %v", err)
	}
	if firstOutcome.ChildID == "" {
		t.Fatal("first child ID missing")
	}

	statusTool := tools.NewSpawnStatusTool()
	statusTool.SetStatusProvider(newSubagentStatusProvider(al))
	statusTool.SetSpawner(NewSubTurnSpawner(al))

	ctx := withTurnState(context.Background(), parent)
	ctx = toolshared.WithToolSessionContext(ctx, "main", parent.sessionKey, nil)
	result := statusTool.Execute(ctx, map[string]any{
		"action":  "continue",
		"task_id": firstOutcome.ChildID,
		"message": "second round",
		"wait":    true,
	})
	if result == nil || result.IsError {
		t.Fatalf("continue failed: %+v", result)
	}
	for _, want := range []string{
		"child_id=" + firstOutcome.ChildID,
		"Goal:\nsecond round",
		"round response",
	} {
		if !strings.Contains(result.ForLLM, want) {
			t.Errorf("continued result missing %q:\n%s", want, result.ForLLM)
		}
	}

	provider.mu.Lock()
	requests := append([][]providers.Message(nil), provider.requests...)
	provider.mu.Unlock()
	if len(requests) < 2 {
		t.Fatalf("provider requests = %d, want at least 2", len(requests))
	}
	last := requests[len(requests)-1]
	joined := ""
	for _, message := range last {
		joined += message.Role + ":" + message.Content + "\n"
	}
	if !strings.Contains(joined, "assistant:round response") {
		t.Errorf("continuation did not reuse prior history:\n%s", joined)
	}
	if !strings.Contains(joined, "user:Goal:\nsecond round") {
		t.Errorf("continuation prompt missing:\n%s", joined)
	}

	statuses := newSubagentStatusProvider(al).ListSubagents(parent.sessionKey)
	if len(statuses) != 1 {
		t.Fatalf("roster after continuation = %d entries, want 1", len(statuses))
	}
	if statuses[0].ID != firstOutcome.ChildID || statuses[0].Status != tools.SubTurnStatusCompleted {
		t.Errorf("roster entry = %+v", statuses[0])
	}
}
