package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func TestCurrentContextUsage_LegacyReflectsManualCompaction(t *testing.T) {
	al := newSummarizeThresholdAgentLoop(t, 8000)
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}

	const sessionKey = "legacy-context-usage"
	history := alternatingHistory(10, strings.Repeat("word ", 200))
	if err := agent.Sessions.SetHistory(context.Background(), sessionKey, history); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}

	before, beforeCount := al.currentContextUsage(agent, sessionKey)
	if before == nil {
		t.Fatal("expected usage before compaction")
	}
	if beforeCount != len(history) {
		t.Fatalf("message count before = %d, want %d", beforeCount, len(history))
	}

	if err := al.contextManager.Compact(context.Background(), &CompactRequest{
		SessionKey: sessionKey,
		Reason:     ContextCompressReasonManual,
		Budget:     agent.ContextWindow,
	}); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	after, afterCount := al.currentContextUsage(agent, sessionKey)
	if after == nil {
		t.Fatal("expected usage after compaction")
	}
	if afterCount >= beforeCount {
		t.Fatalf("message count after compaction = %d, want fewer than %d", afterCount, beforeCount)
	}
	if after.HistoryTokens >= before.HistoryTokens {
		t.Fatalf("history tokens after compaction = %d, want fewer than %d", after.HistoryTokens, before.HistoryTokens)
	}
	if after.UsedTokens >= before.UsedTokens {
		t.Fatalf("used tokens after compaction = %d, want fewer than %d", after.UsedTokens, before.UsedTokens)
	}
}

// When the ContextManager cannot assemble a prompt, usage must still fall back
// to the session store instead of disappearing from /context and outbound
// messages.
func TestCurrentContextUsage_FallsBackToSessionStore(t *testing.T) {
	al := newSummarizeThresholdAgentLoop(t, 8000)
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}

	const sessionKey = "context-usage-fallback"
	history := []providers.Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi there"},
	}
	if err := agent.Sessions.SetHistory(context.Background(), sessionKey, history); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	al.contextManager = &failingAssembleContextManager{}

	usage, count := al.currentContextUsage(agent, sessionKey)
	if usage == nil {
		t.Fatal("expected usage from the session store fallback")
	}
	if count != len(history) {
		t.Fatalf("message count = %d, want %d", count, len(history))
	}
	if usage.HistoryTokens == 0 {
		t.Fatal("expected non-zero history tokens from the fallback")
	}
}

func TestContextUsageFromPrompt_CountsBuiltPromptAndToolDefs(t *testing.T) {
	al := newSummarizeThresholdAgentLoop(t, 12000)
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}

	messages := []providers.Message{
		{Role: "system", Content: strings.Repeat("s", 700)},
		{Role: "user", Content: strings.Repeat("u", 350)},
		{Role: "assistant", Content: strings.Repeat("a", 210)},
	}
	toolDefs := []providers.ToolDefinition{{
		Type: "function",
		Function: providers.ToolFunctionDefinition{
			Name:        "read_file",
			Description: "Read a file",
			Parameters:  map[string]any{"type": "object"},
		},
	}}

	usage := contextUsageFromPrompt(agent, 12000, 2000, messages, toolDefs)
	if usage == nil {
		t.Fatal("expected usage for a built prompt")
	}

	wantUsed := estimatePromptTokens(agent.Provider, messages, toolDefs)
	if usage.UsedTokens != wantUsed {
		t.Fatalf("UsedTokens = %d, want %d", usage.UsedTokens, wantUsed)
	}
	wantHistory := promptHistoryTokens(agent.Provider, messages)
	if usage.HistoryTokens != wantHistory {
		t.Fatalf("HistoryTokens = %d, want %d", usage.HistoryTokens, wantHistory)
	}
	if usage.UsedTokens <= usage.HistoryTokens {
		t.Fatalf("used tokens = %d must include the system prompt and tools, history = %d",
			usage.UsedTokens, usage.HistoryTokens)
	}
	if usage.TotalTokens != 12000 {
		t.Fatalf("TotalTokens = %d, want 12000", usage.TotalTokens)
	}
	if usage.CompressAtTokens != 10000 {
		t.Fatalf("CompressAtTokens = %d, want 10000", usage.CompressAtTokens)
	}
	wantSummarize := summarizeThresholdFor(12000, 2000, agent.SummarizeTokenPercent)
	if usage.SummarizeAtTokens != wantSummarize {
		t.Fatalf("SummarizeAtTokens = %d, want %d", usage.SummarizeAtTokens, wantSummarize)
	}
	if wantPercent := usage.UsedTokens * 100 / usage.CompressAtTokens; usage.UsedPercent != wantPercent {
		t.Fatalf("UsedPercent = %d, want %d", usage.UsedPercent, wantPercent)
	}
}

type contextUsageChannel struct {
	fakeChannel
	mu     sync.Mutex
	usages []bus.ContextUsage
}

func (c *contextUsageChannel) SetContextUsage(
	_ context.Context,
	_ string,
	usage *bus.ContextUsage,
) error {
	if usage == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.usages = append(c.usages, *usage)
	return nil
}

func (c *contextUsageChannel) recordedUsages() []bus.ContextUsage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]bus.ContextUsage(nil), c.usages...)
}

func TestContextUsage_ForwardedToCapableChannel(t *testing.T) {
	cfg := testConfig(t)
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "test"})
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}
	ch := &contextUsageChannel{}
	al.channelManager = &staticChannelManager{channel: ch}
	ts := &turnState{
		agent:      agent,
		sessionKey: "sk-live-usage",
		channel:    "pico",
		chatID:     "pico:sk-live-usage",
	}
	exec := &turnExecution{
		contextWindow: 10000,
		maxTokens:     2000,
		callMessages: []providers.Message{
			{Role: "system", Content: "system prompt"},
			{Role: "user", Content: "hello"},
		},
	}

	al.notifyContextUsage(ts, exec)

	got := ch.recordedUsages()
	if len(got) != 1 {
		t.Fatalf("usages = %d, want 1", len(got))
	}
	if got[0].TotalTokens != 10000 || got[0].CompressAtTokens != 8000 {
		t.Fatalf("usage = %+v, want a 10000 window with an 8000 prompt budget", got[0])
	}
	if got[0].UsedTokens == 0 {
		t.Fatal("expected a non-zero live prompt estimate")
	}
}

type liveUsageToolProvider struct {
	calls int
}

func (m *liveUsageToolProvider) Chat(
	context.Context,
	[]providers.Message,
	[]providers.ToolDefinition,
	string,
	map[string]any,
) (*providers.LLMResponse, error) {
	m.calls++
	if m.calls == 1 {
		return &providers.LLMResponse{
			Content: "Running the tool",
			ToolCalls: []providers.ToolCall{{
				ID:        "call_live_usage",
				Type:      "function",
				Name:      "mock_custom",
				Arguments: map[string]any{},
			}},
		}, nil
	}
	return &providers.LLMResponse{Content: "done", ToolCalls: []providers.ToolCall{}}, nil
}

func (m *liveUsageToolProvider) GetDefaultModel() string { return "live-usage-model" }

type liveUsageChannel struct {
	fakeMediaChannel
	mu     sync.Mutex
	usages []bus.ContextUsage
}

func (c *liveUsageChannel) SetContextUsage(
	_ context.Context,
	_ string,
	usage *bus.ContextUsage,
) error {
	if usage == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.usages = append(c.usages, *usage)
	return nil
}

func (c *liveUsageChannel) recordedUsages() []bus.ContextUsage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]bus.ContextUsage(nil), c.usages...)
}

func TestTurnPublishesLiveContextUsageUpdates(t *testing.T) {
	cfg := testConfig(t)
	cfg.Agents.Defaults.ContextWindow = 64000
	cfg.Agents.Defaults.SummarizeTokenPercent = 90

	msgBus := bus.NewMessageBus()
	al := NewAgentLoop(cfg, msgBus, &liveUsageToolProvider{})
	al.RegisterTool(&mockCustomTool{})
	ch := &liveUsageChannel{fakeMediaChannel: fakeMediaChannel{
		fakeChannel: fakeChannel{id: "pico"},
	}}
	al.SetChannelManager(newStartedTestChannelManager(
		t, msgBus, media.NewFileMediaStore(), "pico", ch,
	))

	if _, err := al.processMessage(context.Background(), testInboundMessage(bus.InboundMessage{
		Channel:  "pico",
		ChatID:   "pico:live-usage",
		SenderID: "user1",
		Content:  "run the tool",
	})); err != nil {
		t.Fatalf("processMessage() error = %v", err)
	}

	got := ch.recordedUsages()
	if len(got) < 2 {
		t.Fatalf("context usage updates = %d, want at least one per LLM iteration", len(got))
	}
	if got[0].TotalTokens != 64000 {
		t.Fatalf("TotalTokens = %d, want 64000", got[0].TotalTokens)
	}
	if last := got[len(got)-1]; last.UsedTokens <= got[0].UsedTokens {
		t.Fatalf("used tokens grew from %d to %d, want the tool result to increase the prompt",
			got[0].UsedTokens, last.UsedTokens)
	}
}

func TestContextUsage_IgnoredForUncapableChannel(t *testing.T) {
	cfg := testConfig(t)
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "test"})
	agent := al.registry.GetDefaultAgent()
	al.channelManager = &staticChannelManager{channel: &fakeChannel{}}
	ts := &turnState{
		agent:      agent,
		sessionKey: "sk-live-usage-noop",
		channel:    "pico",
		chatID:     "pico:sk-live-usage-noop",
	}
	exec := &turnExecution{
		contextWindow: 10000,
		maxTokens:     2000,
		callMessages:  []providers.Message{{Role: "user", Content: "hello"}},
	}

	// A channel without ContextUsageCapable must not receive or require the
	// update; reaching this point without a panic is the assertion.
	al.notifyContextUsage(ts, exec)
}

type failingAssembleContextManager struct{}

func (m *failingAssembleContextManager) Assemble(
	context.Context,
	*AssembleRequest,
) (*AssembleResponse, error) {
	return nil, errors.New("assemble failed")
}

func (m *failingAssembleContextManager) Compact(context.Context, *CompactRequest) error {
	return nil
}

func (m *failingAssembleContextManager) Ingest(context.Context, *IngestRequest) error {
	return nil
}

func (m *failingAssembleContextManager) Clear(context.Context, string) error {
	return nil
}
