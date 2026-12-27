package agent

import (
	"context"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestSteeringQueue_ReadyScope(t *testing.T) {
	sq := newSteeringQueue(SteeringOneAtATime)

	ready := sq.readyScope("s1")
	if isClosed(ready) {
		t.Fatal("empty queue must not signal")
	}
	if err := sq.pushScope("s2", providers.Message{Role: "user", Content: "other scope"}); err != nil {
		t.Fatal(err)
	}
	if isClosed(ready) {
		t.Fatal("a push to another scope must not signal")
	}

	if err := sq.pushScope("s1", providers.Message{Role: "user", Content: "hi"}); err != nil {
		t.Fatal(err)
	}
	if !isClosed(ready) {
		t.Fatal("a push must close the channel handed out before it")
	}
	if !isClosed(sq.readyScope("s1")) {
		t.Fatal("a non-empty queue must hand out a closed channel")
	}

	sq.dequeueScope("s1")
	if isClosed(sq.readyScope("s1")) {
		t.Fatal("a drained queue must not hand out a stale signal")
	}
}

// signalTool blocks the way a long exec wait does, until a message is queued.
type signalTool struct {
	started  chan struct{}
	released chan bool
}

func (t *signalTool) Name() string        { return "signal_tool" }
func (t *signalTool) Description() string { return "blocks until a user message is queued" }
func (t *signalTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func (t *signalTool) Execute(ctx context.Context, _ map[string]any) *toolshared.ToolResult {
	close(t.started)
	select {
	case <-toolshared.SteerSignal(ctx):
		t.released <- true
	case <-time.After(5 * time.Second):
		t.released <- false
	}
	return toolshared.SilentResult("done")
}

// A queued user message must reach a tool that is blocking mid-turn, so the
// turn can pick the message up without waiting for the tool to finish.
func TestAgentLoop_Steering_ReleasesBlockedTool(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         t.TempDir(),
				ModelName:         "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
			},
		},
	}
	tool := &signalTool{started: make(chan struct{}), released: make(chan bool, 1)}
	provider := &toolCallProvider{
		toolCalls: []providers.ToolCall{{
			ID:        "call_1",
			Type:      "function",
			Name:      "signal_tool",
			Function:  &providers.FunctionCall{Name: "signal_tool", Arguments: "{}"},
			Arguments: map[string]any{},
		}},
		finalResp: "steered response",
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	al.RegisterTool(tool)

	done := make(chan error, 1)
	go func() {
		_, err := al.ProcessDirectWithChannel(context.Background(), "go", "test-session", "test", "chat1")
		done <- err
	}()

	select {
	case <-tool.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for the tool to start")
	}
	start := time.Now()
	steerForTest(al, providers.Message{Role: "user", Content: "change course"})

	select {
	case released := <-tool.released:
		if !released {
			t.Fatal("tool was not released by the queued message")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for the tool release")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("release took %v", elapsed)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("turn failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for the turn to finish")
	}
}
