package agent

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type contractProvider struct {
	mu       sync.Mutex
	requests [][]providers.Message
	response string
	err      error
	block    bool
}

func (p *contractProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.mu.Lock()
	p.requests = append(p.requests, append([]providers.Message(nil), messages...))
	block := p.block
	err := p.err
	response := p.response
	p.mu.Unlock()

	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return &providers.LLMResponse{Content: response}, nil
}

func (p *contractProvider) GetDefaultModel() string { return "contract-model" }

func (p *contractProvider) lastUserMessage() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := len(p.requests) - 1; i >= 0; i-- {
		for j := len(p.requests[i]) - 1; j >= 0; j-- {
			if p.requests[i][j].Role == "user" {
				return p.requests[i][j].Content
			}
		}
	}
	return ""
}

func newContractParent(t *testing.T, al *AgentLoop) *turnState {
	t.Helper()
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("default agent missing")
	}
	return &turnState{
		ctx:            context.Background(),
		turnID:         "parent-contract",
		sessionKey:     "session-contract",
		depth:          0,
		agent:          agent,
		session:        newEphemeralSession(),
		pendingResults: make(chan *toolshared.ToolResult, 4),
		concurrencySem: make(chan struct{}, 3),
	}
}

func useContractProvider(t *testing.T, al *AgentLoop, provider *contractProvider) {
	t.Helper()
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("default agent missing")
	}
	agent.Provider = provider
}

func TestSpawnSubTurnGoalContractAndOutcome(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()
	provider := &contractProvider{response: "done"}
	useContractProvider(t, al, provider)

	parent := newContractParent(t, al)
	outcome := &tools.SubTurnOutcome{}
	cfg := tools.SubTurnConfig{
		Goal:    "write the report",
		Context: "the parent is auditing pricing",
		Outcome: outcome,
	}

	result, err := spawnSubTurn(context.Background(), al, parent, cfg)
	if err != nil {
		t.Fatalf("spawnSubTurn: %v", err)
	}
	if result == nil || result.ForLLM != "done" {
		t.Fatalf("result = %+v, want done", result)
	}

	if got := provider.lastUserMessage(); got != "Context:\nthe parent is auditing pricing\n\nGoal:\nwrite the report" {
		t.Errorf("child first message = %q", got)
	}
	if outcome.ChildID == "" {
		t.Error("outcome ChildID should be set")
	}
	if outcome.Status != tools.SubTurnStatusCompleted {
		t.Errorf("outcome Status = %q, want completed", outcome.Status)
	}
	if outcome.Duration <= 0 {
		t.Errorf("outcome Duration = %v, want > 0", outcome.Duration)
	}
	if outcome.ResultLen != len("done") {
		t.Errorf("outcome ResultLen = %d, want 4", outcome.ResultLen)
	}
	if outcome.Truncated {
		t.Error("small result should not be truncated")
	}
}

func TestSpawnSubTurnOutcomeFailureKeepsError(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()
	provider := &contractProvider{err: errors.New("provider exploded")}
	useContractProvider(t, al, provider)

	parent := newContractParent(t, al)
	outcome := &tools.SubTurnOutcome{}
	result, err := spawnSubTurn(context.Background(), al, parent, tools.SubTurnConfig{
		Goal:    "fail",
		Outcome: outcome,
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if result == nil || !result.IsError {
		t.Fatalf("result = %+v, want an error result", result)
	}
	if outcome.Status != tools.SubTurnStatusFailed {
		t.Errorf("outcome Status = %q, want failed", outcome.Status)
	}
	if !strings.Contains(outcome.Reason, "provider exploded") {
		t.Errorf("outcome Reason = %q", outcome.Reason)
	}
}

func TestSpawnSubTurnInactivityTimeout(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()
	provider := &contractProvider{block: true}
	useContractProvider(t, al, provider)

	parent := newContractParent(t, al)
	outcome := &tools.SubTurnOutcome{}
	start := time.Now()
	_, err := spawnSubTurn(context.Background(), al, parent, tools.SubTurnConfig{
		Goal:              "stall",
		InactivityTimeout: 80 * time.Millisecond,
		Outcome:           outcome,
	})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("inactivity timeout did not fire promptly")
	}
	if outcome.Status != tools.SubTurnStatusTimeout {
		t.Errorf("outcome Status = %q, want timeout", outcome.Status)
	}
	if outcome.Reason != "inactivity" {
		t.Errorf("outcome Reason = %q, want inactivity", outcome.Reason)
	}
	if outcome.TimeoutPhase == "" {
		t.Error("outcome TimeoutPhase should be set")
	}
	if outcome.LastEventAge <= 0 {
		t.Errorf("outcome LastEventAge = %v, want > 0", outcome.LastEventAge)
	}
}

func TestSpillSubTurnResult(t *testing.T) {
	workspace := t.TempDir()
	result := &toolshared.ToolResult{
		ForLLM:  strings.Repeat("x", subTurnInlineResultRunes+500),
		ForUser: strings.Repeat("u", 2000),
	}
	outcome := &tools.SubTurnOutcome{}

	spillSubTurnResult(workspace, "subturn-spill", result, outcome)

	if !outcome.Truncated {
		t.Fatal("outcome should be marked truncated")
	}
	if outcome.SpillPath == "" {
		t.Fatal("outcome SpillPath should be set")
	}
	if _, err := os.Stat(outcome.SpillPath); err != nil {
		t.Fatalf("artifact missing: %v", err)
	}
	if !strings.Contains(result.ForLLM, "Full output: "+outcome.SpillPath) {
		t.Errorf("result should point at the artifact:\n%s", result.ForLLM)
	}
	if len(result.ForLLM) > subTurnInlineResultRunes+2000 {
		t.Errorf("spilled result is still too large: %d", len(result.ForLLM))
	}
	if len(result.ForUser) > 1200 {
		t.Errorf("ForUser was not bounded: %d", len(result.ForUser))
	}
}

func TestSubTurnEventsCarryGoalAndOutcome(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()
	provider := &contractProvider{response: "done"}
	useContractProvider(t, al, provider)

	events, closeEvents := subscribeRuntimeEventsForTest(
		t,
		al,
		16,
		runtimeevents.KindAgentSubTurnSpawn,
		runtimeevents.KindAgentSubTurnEnd,
	)
	defer closeEvents()

	parent := newContractParent(t, al)
	_, err := spawnSubTurn(context.Background(), al, parent, tools.SubTurnConfig{
		Goal:    "emit fields",
		Label:   "emitter",
		Context: "context body",
		Outcome: &tools.SubTurnOutcome{},
		ChildID: "subturn-events",
	})
	if err != nil {
		t.Fatalf("spawnSubTurn: %v", err)
	}

	var spawned *SubTurnSpawnPayload
	var ended *SubTurnEndPayload
	deadline := time.After(2 * time.Second)
	for spawned == nil || ended == nil {
		select {
		case event := <-events:
			switch payload := event.Payload.(type) {
			case SubTurnSpawnPayload:
				spawned = &payload
			case SubTurnEndPayload:
				ended = &payload
			}
		case <-deadline:
			t.Fatalf("timed out waiting for events: spawn=%v end=%v", spawned, ended)
		}
	}

	if spawned.Goal != "emit fields" {
		t.Errorf("spawn Goal = %q", spawned.Goal)
	}
	if spawned.ContextLen != len("context body") {
		t.Errorf("spawn ContextLen = %d", spawned.ContextLen)
	}
	if spawned.Depth != 1 {
		t.Errorf("spawn Depth = %d, want 1", spawned.Depth)
	}
	if spawned.Model == "" {
		t.Error("spawn Model should be populated")
	}
	if ended.ChildID != "subturn-events" {
		t.Errorf("end ChildID = %q", ended.ChildID)
	}
	if ended.Status != tools.SubTurnStatusCompleted {
		t.Errorf("end Status = %q", ended.Status)
	}
	if ended.DurationMS < 0 {
		t.Errorf("end DurationMS = %d", ended.DurationMS)
	}
	if ended.ResultLen != len("done") {
		t.Errorf("end ResultLen = %d, want 4", ended.ResultLen)
	}
	if ended.Truncated {
		t.Error("end Truncated should be false")
	}
}

func TestSpawnSubTurnWallClockTimeoutMetadata(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()
	provider := &contractProvider{block: true}
	useContractProvider(t, al, provider)

	parent := newContractParent(t, al)
	outcome := &tools.SubTurnOutcome{}
	start := time.Now()
	_, err := spawnSubTurn(context.Background(), al, parent, tools.SubTurnConfig{
		Goal:    "deadline",
		Timeout: 80 * time.Millisecond,
		Outcome: outcome,
	})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("wall-clock timeout did not fire promptly")
	}
	if outcome.Status != tools.SubTurnStatusTimeout {
		t.Errorf("outcome Status = %q, want timeout", outcome.Status)
	}
	if outcome.TimeoutPhase == "" {
		t.Error("outcome TimeoutPhase should be set")
	}
	if outcome.LastEventAge <= 0 {
		t.Errorf("outcome LastEventAge = %v, want > 0", outcome.LastEventAge)
	}
}

func TestSpawnSubTurnIsRememberedInRoster(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()
	provider := &contractProvider{response: "done"}
	useContractProvider(t, al, provider)

	parent := newContractParent(t, al)
	outcome := &tools.SubTurnOutcome{}
	result, err := spawnSubTurn(context.Background(), al, parent, tools.SubTurnConfig{
		Goal:    "recent goal",
		Label:   "recent",
		Outcome: outcome,
	})
	if err != nil {
		t.Fatalf("spawnSubTurn: %v", err)
	}
	if result == nil {
		t.Fatal("expected result")
	}

	statuses := newSubagentStatusProvider(al).ListSubagents(parent.sessionKey)
	if len(statuses) != 1 {
		t.Fatalf("statuses = %d, want 1", len(statuses))
	}
	status := statuses[0]
	if status.Status != tools.SubTurnStatusCompleted {
		t.Errorf("status = %q, want completed", status.Status)
	}
	if status.Task != "recent goal" || status.Label != "recent" {
		t.Errorf("status task/label = %+v", status)
	}
	if status.ResultSummary != "done" {
		t.Errorf("result summary = %q, want done", status.ResultSummary)
	}
}
