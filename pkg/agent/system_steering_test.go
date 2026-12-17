package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func startSystemSteeringLoop(t *testing.T) (*AgentLoop, *bus.MessageBus, *lateSteeringProvider) {
	t.Helper()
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
	msgBus := bus.NewMessageBus()
	provider := &lateSteeringProvider{
		firstCallStarted: make(chan struct{}),
		releaseFirstCall: make(chan struct{}),
	}
	al := NewAgentLoop(cfg, msgBus, provider)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- al.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("timeout waiting for Run to stop")
		}
		// Run stops accepting messages when its context is canceled but does
		// not wait for workers already publishing or persisting a reply.
		// Drain them before t.TempDir removes the session directory they may
		// still be writing to.
		waitForAgentWorkers(t, al)
		al.Stop()
		al.Close()
	})
	return al, msgBus, provider
}

func waitForAgentWorkers(t *testing.T, al *AgentLoop) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	acquired := 0
	defer func() {
		for i := 0; i < acquired; i++ {
			<-al.workerSem
		}
	}()
	for acquired < cap(al.workerSem) {
		select {
		case al.workerSem <- struct{}{}:
			acquired++
		case <-time.After(time.Until(deadline)):
			t.Errorf("timeout waiting for %d agent workers to finish", cap(al.workerSem)-acquired)
			return
		}
	}
}

func systemSteeringUserMessage(content string) bus.InboundMessage {
	return bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:  "test",
			ChatID:   "chat1",
			ChatType: "direct",
			SenderID: "user1",
		},
		Content: content,
	}
}

func systemSteeringNotice(sessionKey string) bus.InboundMessage {
	return bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:  "system",
			ChatID:   "test:chat1",
			ChatType: "direct",
			SenderID: "async:exec",
		},
		SessionKey: sessionKey,
		Content:    "background done",
	}
}

func publishForSystemSteeringTest(t *testing.T, msgBus *bus.MessageBus, msg bus.InboundMessage) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := msgBus.PublishInbound(ctx, msg); err != nil {
		t.Fatalf("publish inbound: %v", err)
	}
}

func awaitSystemSteeringReply(t *testing.T, msgBus *bus.MessageBus) string {
	t.Helper()
	select {
	case out := <-msgBus.OutboundChan():
		return out.Content
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for outbound response")
		return ""
	}
}

func hasUserMessageContaining(msgs []providers.Message, want string) bool {
	for _, m := range msgs {
		if m.Role == "user" && strings.Contains(m.Content, want) {
			return true
		}
	}
	return false
}

// A background completion that arrives while the session is mid-turn must
// join that turn as steering. Running it as a second turn on the same session
// overwrites the active turn state and races on the history.
func TestAgentLoop_Run_SystemMessageDuringActiveTurnIsSteered(t *testing.T) {
	al, msgBus, provider := startSystemSteeringLoop(t)

	first := systemSteeringUserMessage("first message")
	publishForSystemSteeringTest(t, msgBus, first)
	select {
	case <-provider.firstCallStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for first provider call")
	}

	scope, _, ok := al.resolveSteeringTarget(first)
	if !ok {
		t.Fatal("expected a steering scope for the user message")
	}
	publishForSystemSteeringTest(t, msgBus, systemSteeringNotice(scope))
	waitForSteeringPending(t, al, scope)

	provider.mu.Lock()
	calls := provider.calls
	provider.mu.Unlock()
	if calls != 1 {
		t.Fatalf("provider calls while the first turn runs = %d, want 1 (no second turn)", calls)
	}

	close(provider.releaseFirstCall)
	if got := awaitSystemSteeringReply(t, msgBus); got != "continued response" {
		t.Fatalf("reply = %q, want %q", got, "continued response")
	}

	provider.mu.Lock()
	second := append([]providers.Message(nil), provider.secondCallMessages...)
	provider.mu.Unlock()
	if !hasUserMessageContaining(second, "[System: async:exec] background done") {
		t.Fatal("expected the completion notice in the continued turn")
	}
}

// A follow-up turn started by a background completion must not stall the
// receive loop: a user message sent meanwhile has to reach the steering queue
// and be answered once the turn ends.
func TestAgentLoop_Run_SystemTurnDoesNotBlockInbound(t *testing.T) {
	al, msgBus, provider := startSystemSteeringLoop(t)

	user := systemSteeringUserMessage("while you were away")
	scope, _, ok := al.resolveSteeringTarget(user)
	if !ok {
		t.Fatal("expected a steering scope for the user message")
	}

	publishForSystemSteeringTest(t, msgBus, systemSteeringNotice(scope))
	select {
	case <-provider.firstCallStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for the system turn to reach the provider")
	}

	publishForSystemSteeringTest(t, msgBus, user)
	waitForSteeringPending(t, al, scope)

	close(provider.releaseFirstCall)
	if got := awaitSystemSteeringReply(t, msgBus); got != "continued response" {
		t.Fatalf("reply = %q, want %q", got, "continued response")
	}

	provider.mu.Lock()
	second := append([]providers.Message(nil), provider.secondCallMessages...)
	provider.mu.Unlock()
	if !hasUserMessageContaining(second, "while you were away") {
		t.Fatal("expected the queued user message in the continued turn")
	}
}
