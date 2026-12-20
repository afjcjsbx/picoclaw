package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func observedTestMessage(sender, username, content string) bus.InboundMessage {
	return bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:  "telegram",
			ChatID:   "chat-1",
			ChatType: "group",
			SenderID: "sender-1",
			Observe:  true,
		},
		Sender: bus.SenderInfo{
			Platform:    "telegram",
			PlatformID:  "sender-1",
			DisplayName: sender,
			Username:    username,
		},
		Content: content,
	}
}

func TestObservedGroupBuffer_AppendTakeAndFormat(t *testing.T) {
	buffer := newObservedGroupBuffer()
	buffer.append("session-1", observedTestMessage("Alice", "alice", "hello everyone"))
	buffer.append("session-1", observedTestMessage("Bob", "", "hi Alice"))

	entries := buffer.take("session-1")
	if len(entries) != 2 {
		t.Fatalf("take() returned %d entries, want 2", len(entries))
	}
	if entries[0].content != "Alice: hello everyone" {
		t.Fatalf("first entry = %q", entries[0].content)
	}
	if entries[1].content != "Bob: hi Alice" {
		t.Fatalf("second entry = %q", entries[1].content)
	}
	if got := buffer.take("session-1"); len(got) != 0 {
		t.Fatalf("take() must clear the buffer, got %d entries", len(got))
	}

	context := formatObservedGroupContext(entries)
	if !strings.Contains(context, "not addressed to you") {
		t.Fatalf("formatted context missing header: %q", context)
	}
	if !strings.Contains(context, "Alice: hello everyone") ||
		!strings.Contains(context, "Bob: hi Alice") {
		t.Fatalf("formatted context missing entries: %q", context)
	}
}

func TestObservedGroupBuffer_KeepsNewestMessages(t *testing.T) {
	buffer := newObservedGroupBuffer()
	for i := 0; i < maxObservedGroupMessages+5; i++ {
		buffer.append("session-1", observedTestMessage("Alice", "", "message"))
	}

	entries := buffer.take("session-1")
	if len(entries) != maxObservedGroupMessages {
		t.Fatalf("buffer kept %d entries, want %d", len(entries), maxObservedGroupMessages)
	}
}

func TestObservedGroupBuffer_ExpiresStaleSessions(t *testing.T) {
	buffer := newObservedGroupBuffer()
	buffer.sessions["stale"] = []observedGroupEntry{{
		content: "old chatter",
		at:      time.Now().Add(-2 * observedGroupTTL),
	}}
	buffer.append("fresh", observedTestMessage("Alice", "", "new chatter"))

	if _, ok := buffer.sessions["stale"]; ok {
		t.Fatal("stale session was not pruned")
	}
	if entries := buffer.take("fresh"); len(entries) != 1 {
		t.Fatalf("fresh session entries = %d, want 1", len(entries))
	}
}

func TestObservedGroupBuffer_IgnoresEmptyContentAndEmptySession(t *testing.T) {
	buffer := newObservedGroupBuffer()
	buffer.append("", observedTestMessage("Alice", "", "hello"))
	buffer.append("session-1", observedTestMessage("Alice", "", "   "))

	if got := buffer.take("session-1"); len(got) != 0 {
		t.Fatalf("empty content must not be buffered, got %d entries", len(got))
	}
}

func TestFormatObservedGroupContext_BoundsTotalSize(t *testing.T) {
	entries := make([]observedGroupEntry, 0, maxObservedGroupMessages)
	for i := 0; i < maxObservedGroupMessages; i++ {
		entries = append(entries, observedGroupEntry{
			content: strings.Repeat("x", maxObservedGroupMessageRunes),
			at:      time.Now(),
		})
	}

	context := formatObservedGroupContext(entries)
	body := strings.TrimPrefix(context, "[Recent group chat messages — context only, not addressed to you]\n"+
		"Use them as background. Do not answer them individually.\n")
	if len([]rune(body)) > maxObservedGroupContextRunes {
		t.Fatalf("formatted context = %d runes, want <= %d", len([]rune(body)), maxObservedGroupContextRunes)
	}
}

func TestPrependObservedGroupContext(t *testing.T) {
	got := prependObservedGroupContext("[context]", " @bot hello ")
	if got != "[context]\n\n@bot hello" {
		t.Fatalf("prependObservedGroupContext() = %q", got)
	}
	if got := prependObservedGroupContext("[context]", "   "); got != "[context]" {
		t.Fatalf("empty message = %q, want context", got)
	}
}

func TestInjectObservedGroupContext_UsesFirstSteeringMessage(t *testing.T) {
	opts := processOptions{
		Dispatch: DispatchRequest{SessionKey: "session-1"},
		InitialSteeringMessages: []providers.Message{
			{Role: "user", Content: "@bot what do you think?"},
		},
	}
	injectObservedGroupContext(&opts, "[context]")

	if opts.Dispatch.UserMessage != "" {
		t.Fatalf("UserMessage = %q, want empty", opts.Dispatch.UserMessage)
	}
	if got := opts.InitialSteeringMessages[0].Content; got != "[context]\n\n@bot what do you think?" {
		t.Fatalf("steering content = %q", got)
	}
}

func TestObservedGroupBuffer_TakeDropsExpiredEntries(t *testing.T) {
	buffer := newObservedGroupBuffer()
	buffer.sessions["session-1"] = []observedGroupEntry{
		{content: "old", at: time.Now().Add(-2 * observedGroupTTL)},
		{content: "fresh", at: time.Now()},
	}

	entries := buffer.take("session-1")
	if len(entries) != 1 || entries[0].content != "fresh" {
		t.Fatalf("take() = %#v, want only the fresh entry", entries)
	}
}

type observedTestProvider struct {
	mu       sync.Mutex
	requests [][]providers.Message
}

func (p *observedTestProvider) Chat(
	_ context.Context,
	messages []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.mu.Lock()
	p.requests = append(p.requests, append([]providers.Message(nil), messages...))
	p.mu.Unlock()
	return &providers.LLMResponse{Content: "Mock response", ToolCalls: []providers.ToolCall{}}, nil
}

func (p *observedTestProvider) GetDefaultModel() string { return "mock-model" }

func (p *observedTestProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.requests)
}

func (p *observedTestProvider) firstRequest() []providers.Message {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.requests) == 0 {
		return nil
	}
	return p.requests[0]
}

func TestAgentLoopRun_ObservedGroupMessagesBecomeContext(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         t.TempDir(),
				ModelName:         "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
			},
		},
		Session: config.SessionConfig{Dimensions: []string{"chat"}},
	}
	msgBus := bus.NewMessageBus()
	provider := &observedTestProvider{}
	al := NewAgentLoop(cfg, msgBus, provider)
	defer al.Close()

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	runDone := make(chan error, 1)
	go func() { runDone <- al.Run(runCtx) }()
	defer func() {
		cancelRun()
		select {
		case err := <-runDone:
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for Run() to exit")
		}
	}()

	observed := bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:  "telegram",
			ChatID:   "-100",
			ChatType: "group",
			SenderID: "u1",
			Observe:  true,
		},
		Sender: bus.SenderInfo{
			Platform:    "telegram",
			PlatformID:  "u1",
			CanonicalID: "telegram:u1",
			DisplayName: "Alice",
		},
		Content: "hello everyone",
	}
	if err := msgBus.PublishInbound(context.Background(), observed); err != nil {
		t.Fatalf("PublishInbound(observed) error = %v", err)
	}

	// The observation must not start a turn.
	time.Sleep(150 * time.Millisecond)
	if got := provider.callCount(); got != 0 {
		t.Fatalf("observed message started %d turns, want 0", got)
	}

	addressed := bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:   "telegram",
			ChatID:    "-100",
			ChatType:  "group",
			SenderID:  "u2",
			Mentioned: true,
		},
		Sender: bus.SenderInfo{
			Platform:    "telegram",
			PlatformID:  "u2",
			CanonicalID: "telegram:u2",
			DisplayName: "Bob",
		},
		Content: "@bot what do you think?",
	}
	route, _, err := al.resolveMessageRoute(addressed)
	if err != nil {
		t.Fatalf("resolveMessageRoute() error = %v", err)
	}
	scopeKey := resolveScopeKey(al.allocateRouteSession(route, addressed).SessionKey, addressed.SessionKey)
	if err := msgBus.PublishInbound(context.Background(), addressed); err != nil {
		t.Fatalf("PublishInbound(addressed) error = %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for provider.callCount() == 0 || al.getActiveTurnState(scopeKey) != nil {
		if time.Now().After(deadline) {
			t.Fatal("addressed message did not finish its turn")
		}
		time.Sleep(10 * time.Millisecond)
	}

	request := provider.firstRequest()
	var joined strings.Builder
	for _, message := range request {
		joined.WriteString(message.Content)
		joined.WriteString("\n")
	}
	all := joined.String()
	if !strings.Contains(all, "Alice: hello everyone") {
		t.Fatalf("turn prompt does not contain observed chatter:\n%s", all)
	}
	if !strings.Contains(all, "@bot what do you think?") {
		t.Fatalf("turn prompt does not contain the addressed message:\n%s", all)
	}
}
