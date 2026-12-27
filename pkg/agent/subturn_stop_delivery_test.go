package agent

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type blockingSubTurnProvider struct {
	started chan struct{}
	once    sync.Once
}

func (p *blockingSubTurnProvider) Chat(
	ctx context.Context,
	_ []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.once.Do(func() { close(p.started) })
	<-ctx.Done()
	return nil, ctx.Err()
}

func (p *blockingSubTurnProvider) GetDefaultModel() string { return "blocking-subturn" }

// TestStoppedSubagentDoesNotQueueCanceledFollowUp locks the stop contract:
// spawn_status stop returns the acknowledgement, and the explicitly stopped
// child must not later inject a duplicate "canceled" follow-up into the parent.
// The child still appears in the recent roster with status=canceled.
func TestStoppedSubagentDoesNotQueueCanceledFollowUp(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         t.TempDir(),
				ModelName:         "blocking-subturn",
				MaxTokens:         1000,
				MaxToolIterations: 5,
			},
		},
	}
	msgBus := bus.NewMessageBus()
	t.Cleanup(msgBus.Close)
	provider := &blockingSubTurnProvider{started: make(chan struct{})}
	al := NewAgentLoop(cfg, msgBus, provider)
	t.Cleanup(al.Close)

	parent := &turnState{
		ctx:            context.Background(),
		turnID:         "main-turn-1",
		sessionKey:     "stop-delivery",
		agentID:        "main",
		depth:          0,
		agent:          al.registry.GetDefaultAgent(),
		session:        newEphemeralSession(),
		pendingResults: make(chan *toolshared.ToolResult, 4),
		concurrencySem: make(chan struct{}, 3),
	}
	al.activeTurnStates.Store(parent.sessionKey, parent)
	t.Cleanup(func() { al.activeTurnStates.Delete(parent.sessionKey) })

	childID := al.generateSubTurnID()
	outcome := &tools.SubTurnOutcome{ChildID: childID}
	done := make(chan error, 1)
	go func() {
		_, err := spawnSubTurn(context.Background(), al, parent, SubTurnConfig{
			Async:   true,
			ChildID: childID,
			Goal:    "block until stopped",
			Outcome: outcome,
		})
		done <- err
	}()

	select {
	case <-provider.started:
	case <-time.After(3 * time.Second):
		t.Fatal("child never started its LLM call")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, ok := al.activeTurnStates.Load(childID); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child was never registered")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := newSubagentController(al).StopSubagent(parent.sessionKey, childID); err != nil {
		t.Fatalf("StopSubagent: %v", err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stopped child did not finish")
	}

	select {
	case result := <-parent.pendingResults:
		t.Fatalf("explicit stop queued a duplicate follow-up: %+v", result)
	case <-time.After(200 * time.Millisecond):
	}

	recent := al.recentSubTurns.list(parent.sessionKey)
	if len(recent) != 1 || recent[0].childID != childID {
		t.Fatalf("recent roster = %+v, want one entry for %s", recent, childID)
	}
	if recent[0].status != tools.SubTurnStatusCanceled {
		t.Fatalf("recent status = %q, want %q", recent[0].status, tools.SubTurnStatusCanceled)
	}
}
