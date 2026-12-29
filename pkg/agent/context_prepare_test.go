// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
)

type preparedCompactionTestProvider struct {
	mu               sync.Mutex
	summaryCalls     int
	chatCalls        int
	chatRequests     [][]providers.Message
	summaryResponse  string
	chatResponse     string
	summaryStarted   chan struct{}
	summaryStartedOn sync.Once
	chatStarted      chan struct{}
	chatStartedOnce  sync.Once
	// blockFirstSummary, when non-nil, blocks only the first summary call
	// until it is closed or its context is canceled.
	blockFirstSummary chan struct{}
}

func (p *preparedCompactionTestProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	if len(messages) == 1 &&
		strings.HasPrefix(messages[0].Content, "You are a context-compaction summarizer") {
		p.mu.Lock()
		p.summaryCalls++
		call := p.summaryCalls
		resp := p.summaryResponse
		started := p.summaryStarted
		block := p.blockFirstSummary
		p.mu.Unlock()
		if started != nil {
			p.summaryStartedOn.Do(func() { close(started) })
		}
		if call == 1 && block != nil {
			select {
			case <-block:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if resp == "" {
			resp = "PREPARED-SUMMARY"
		}
		return &providers.LLMResponse{Content: resp}, nil
	}
	p.mu.Lock()
	p.chatCalls++
	p.chatRequests = append(p.chatRequests, append([]providers.Message(nil), messages...))
	resp := p.chatResponse
	started := p.chatStarted
	p.mu.Unlock()
	if started != nil {
		p.chatStartedOnce.Do(func() { close(started) })
	}
	if resp == "" {
		resp = "answer"
	}
	return &providers.LLMResponse{Content: resp}, nil
}

func (p *preparedCompactionTestProvider) GetDefaultModel() string { return "prepare-model" }

func newPreparedCompactionTestLoop(
	t *testing.T,
	provider providers.LLMProvider,
) (*AgentLoop, *AgentInstance, *legacyContextManager) {
	t.Helper()
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:             t.TempDir(),
				ModelName:             "test-model",
				MaxTokens:             1000,
				MaxToolIterations:     10,
				SummarizeTokenPercent: 75,
			},
		},
	}
	legacyProtectionOff(&cfg.Agents.Defaults)
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}
	lcm, ok := al.contextManager.(*legacyContextManager)
	if !ok {
		t.Fatalf("context manager = %T, want *legacyContextManager", al.contextManager)
	}
	return al, agent, lcm
}

func waitPreparedCompactionDone(
	t *testing.T,
	lcm *legacyContextManager,
	agent *AgentInstance,
	sessionKey string,
) *preparedCompaction {
	t.Helper()
	key := compactionHealthKey(agent, sessionKey)
	deadline := time.Now().Add(3 * time.Second)
	for {
		lcm.preparedMu.Lock()
		entry := lcm.prepared[key]
		lcm.preparedMu.Unlock()
		if entry != nil {
			select {
			case <-entry.done:
				lcm.preparedMu.Lock()
				result := entry.result
				lcm.preparedMu.Unlock()
				if result == nil {
					t.Fatalf("prepared compaction for %q finished without a result", sessionKey)
				}
				return result
			default:
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for prepared compaction for %q", sessionKey)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func preparedNumberedHistory(turns int, payload string) []providers.Message {
	history := make([]providers.Message, 0, turns*2)
	for i := 0; i < turns; i++ {
		history = append(history,
			providers.Message{Role: "user", Content: fmt.Sprintf("user-%d %s", i, payload)},
			providers.Message{Role: "assistant", Content: fmt.Sprintf("assistant-%d %s", i, payload)},
		)
	}
	return history
}

func TestLegacyPreparedCompaction_StartDoesNotMutateAndApplySplices(t *testing.T) {
	provider := &preparedCompactionTestProvider{summaryResponse: "PREPARED-SUMMARY"}
	_, agent, lcm := newPreparedCompactionTestLoop(t, provider)
	const sessionKey = "prepared-apply"
	ctx := context.Background()

	seed := preparedNumberedHistory(4, strings.Repeat("old-message ", 40))
	if err := agent.Sessions.SetHistory(ctx, sessionKey, seed); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	if err := agent.Sessions.SetSummary(ctx, sessionKey, "BASE-SUMMARY"); err != nil {
		t.Fatalf("SetSummary: %v", err)
	}

	if !lcm.StartPreparedCompaction(ctx, &PrepareCompactionRequest{SessionKey: sessionKey}) {
		t.Fatal("StartPreparedCompaction returned false")
	}
	if lcm.StartPreparedCompaction(ctx, &PrepareCompactionRequest{SessionKey: sessionKey}) {
		t.Fatal("second StartPreparedCompaction started a duplicate pass")
	}
	waitPreparedCompactionDone(t, lcm, agent, sessionKey)

	if provider.summaryCalls != 1 {
		t.Fatalf("summary calls = %d, want 1", provider.summaryCalls)
	}
	// The background pass must leave the live session untouched.
	unchanged, _ := agent.Sessions.GetHistory(ctx, sessionKey)
	if len(unchanged) != len(seed) {
		t.Fatalf("prepared pass changed history length: got %d, want %d", len(unchanged), len(seed))
	}
	if summary, _ := agent.Sessions.GetSummary(ctx, sessionKey); summary != "BASE-SUMMARY" {
		t.Fatalf("prepared pass changed summary to %q", summary)
	}

	// A newer turn appended after the snapshot must survive the splice.
	newer := []providers.Message{
		{Role: "user", Content: "newer question"},
		{Role: "assistant", Content: "newer answer"},
	}
	current := append(append([]providers.Message(nil), seed...), newer...)
	if err := agent.Sessions.SetHistory(ctx, sessionKey, current); err != nil {
		t.Fatalf("SetHistory current: %v", err)
	}

	status, err := lcm.ApplyPreparedCompaction(ctx, &CompactRequest{
		SessionKey: sessionKey,
		Reason:     ContextCompressReasonThreshold,
	})
	if err != nil {
		t.Fatalf("ApplyPreparedCompaction: %v", err)
	}
	if status != PreparedCompactionApplied {
		t.Fatalf("status = %v, want PreparedCompactionApplied", status)
	}
	summary, _ := agent.Sessions.GetSummary(ctx, sessionKey)
	if summary != "PREPARED-SUMMARY" {
		t.Fatalf("summary = %q, want PREPARED-SUMMARY", summary)
	}
	got, _ := agent.Sessions.GetHistory(ctx, sessionKey)
	if len(got) == 0 {
		t.Fatal("history is empty after prepared splice")
	}
	if len(got) != 6 {
		t.Fatalf("history length = %d, want 6 (old tail 4 + newer 2)", len(got))
	}
	if got[len(got)-2].Content != "newer question" || got[len(got)-1].Content != "newer answer" {
		t.Fatalf("newer messages were not preserved: %+v", got)
	}
	if strings.Contains(got[0].Content, "user-0") || strings.Contains(got[0].Content, "assistant-0") {
		t.Fatal("old summarized prefix was not removed")
	}
	// The prepared summary is consumed.
	status, err = lcm.ApplyPreparedCompaction(ctx, &CompactRequest{
		SessionKey: sessionKey,
		Reason:     ContextCompressReasonThreshold,
	})
	if err != nil || status != PreparedCompactionNone {
		t.Fatalf("second apply = (%v, %v), want (None, nil)", status, err)
	}
}

func TestLegacyPreparedCompaction_InvalidatesOnChangedPrefixOrBaseline(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(t *testing.T, agent *AgentInstance, history []providers.Message, sessionKey string)
	}{
		{
			name: "prefix rewritten",
			mutate: func(t *testing.T, agent *AgentInstance, history []providers.Message, sessionKey string) {
				history[0].Content = "changed"
				if err := agent.Sessions.SetHistory(context.Background(), sessionKey, history); err != nil {
					t.Fatalf("SetHistory: %v", err)
				}
			},
		},
		{
			name: "summary baseline changed",
			mutate: func(t *testing.T, agent *AgentInstance, _ []providers.Message, sessionKey string) {
				if err := agent.Sessions.SetSummary(context.Background(), sessionKey, "NEW-BASELINE"); err != nil {
					t.Fatalf("SetSummary: %v", err)
				}
			},
		},
		{
			name: "head protection increased",
			mutate: func(t *testing.T, agent *AgentInstance, _ []providers.Message, _ string) {
				agent.Protection.ProtectFirstN = 2
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &preparedCompactionTestProvider{summaryResponse: "PREPARED-SUMMARY"}
			_, agent, lcm := newPreparedCompactionTestLoop(t, provider)
			const sessionKey = "prepared-invalidate"
			ctx := context.Background()
			history := alternatingHistory(4, strings.Repeat("old-message ", 40))
			if err := agent.Sessions.SetHistory(ctx, sessionKey, history); err != nil {
				t.Fatalf("SetHistory: %v", err)
			}
			if !lcm.StartPreparedCompaction(ctx, &PrepareCompactionRequest{SessionKey: sessionKey}) {
				t.Fatal("StartPreparedCompaction returned false")
			}
			waitPreparedCompactionDone(t, lcm, agent, sessionKey)

			current, _ := agent.Sessions.GetHistory(ctx, sessionKey)
			tt.mutate(t, agent, current, sessionKey)
			beforeSummary, _ := agent.Sessions.GetSummary(ctx, sessionKey)
			beforeHistory, _ := agent.Sessions.GetHistory(ctx, sessionKey)

			status, err := lcm.ApplyPreparedCompaction(ctx, &CompactRequest{
				SessionKey: sessionKey,
				Reason:     ContextCompressReasonThreshold,
			})
			if err != nil {
				t.Fatalf("ApplyPreparedCompaction: %v", err)
			}
			if status != PreparedCompactionNone {
				t.Fatalf("status = %v, want PreparedCompactionNone", status)
			}
			afterSummary, _ := agent.Sessions.GetSummary(ctx, sessionKey)
			if afterSummary != beforeSummary {
				t.Fatalf("summary changed on rejected prepared splice: %q -> %q", beforeSummary, afterSummary)
			}
			afterHistory, _ := agent.Sessions.GetHistory(ctx, sessionKey)
			if len(afterHistory) != len(beforeHistory) {
				t.Fatalf("history changed on rejected prepared splice: %d -> %d", len(beforeHistory), len(afterHistory))
			}
			lcm.preparedMu.Lock()
			_, stillPresent := lcm.prepared[compactionHealthKey(agent, sessionKey)]
			lcm.preparedMu.Unlock()
			if stillPresent {
				t.Fatal("invalid prepared entry was not discarded")
			}
		})
	}
}

func TestLegacyPreparedCompaction_ProtectsActiveTurn(t *testing.T) {
	provider := &preparedCompactionTestProvider{summaryResponse: "PREPARED-SUMMARY"}
	_, agent, lcm := newPreparedCompactionTestLoop(t, provider)
	const sessionKey = "prepared-active-turn"
	ctx := context.Background()

	older := alternatingHistory(3, strings.Repeat("older-message ", 40))
	active := []providers.Message{
		{Role: "user", Content: "active question"},
		{Role: "assistant", Content: "active working"},
	}
	history := append(append([]providers.Message(nil), older...), active...)
	if err := agent.Sessions.SetHistory(ctx, sessionKey, history); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	if !lcm.StartPreparedCompaction(ctx, &PrepareCompactionRequest{
		SessionKey:         sessionKey,
		ActiveTurnMessages: active,
	}) {
		t.Fatal("StartPreparedCompaction returned false")
	}
	waitPreparedCompactionDone(t, lcm, agent, sessionKey)

	status, err := lcm.ApplyPreparedCompaction(ctx, &CompactRequest{
		SessionKey:         sessionKey,
		Reason:             ContextCompressReasonThreshold,
		ActiveTurnMessages: len(active),
	})
	if err != nil {
		t.Fatalf("ApplyPreparedCompaction: %v", err)
	}
	if status != PreparedCompactionApplied {
		t.Fatalf("status = %v, want PreparedCompactionApplied", status)
	}
	got, _ := agent.Sessions.GetHistory(ctx, sessionKey)
	if len(got) < len(active) {
		t.Fatalf("history length = %d, want active turn preserved", len(got))
	}
	for i := range active {
		if got[len(got)-len(active)+i].Content != active[i].Content {
			t.Fatalf("active message %d changed or was removed: %+v", i, got)
		}
	}
}

func TestCompactBeforeLLM_UsesPreparedSummaryWithoutSecondSummarization(t *testing.T) {
	provider := &preparedCompactionTestProvider{
		summaryResponse: "PREPARED-SUMMARY",
		chatResponse:    "done",
	}
	al, agent, lcm := newPreparedCompactionTestLoop(t, provider)
	const sessionKey = "prepared-before-llm"
	ctx := context.Background()

	seed := alternatingHistory(4, strings.Repeat("seed-message ", 60))
	if err := agent.Sessions.SetHistory(ctx, sessionKey, seed); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	// Generate the prepared summary for the seeded history.
	if !lcm.StartPreparedCompaction(ctx, &PrepareCompactionRequest{SessionKey: sessionKey}) {
		t.Fatal("StartPreparedCompaction returned false")
	}
	waitPreparedCompactionDone(t, lcm, agent, sessionKey)
	preparedSummaryCalls := provider.summaryCalls
	if preparedSummaryCalls == 0 {
		t.Fatal("prepared pass made no summary request")
	}
	// Disable new turn-end preparation so the assertion below counts only the
	// prepared pass and any threshold summaries.
	agent.PrepareCompaction = false

	setThresholdAbove(t, agent, sessionKey, -100)
	runCompactionTurn(t, al, agent, sessionKey)

	if provider.summaryCalls != preparedSummaryCalls {
		t.Fatalf("summary calls = %d after turn, want only the %d from the prepared pass",
			provider.summaryCalls, preparedSummaryCalls)
	}
	if len(provider.chatRequests) != 1 {
		t.Fatalf("chat calls = %d, want 1", len(provider.chatRequests))
	}
	if !requestContains(provider.chatRequests[0], "PREPARED-SUMMARY") {
		t.Fatal("first LLM request did not carry the prepared summary")
	}
	if summary, _ := agent.Sessions.GetSummary(ctx, sessionKey); summary != "PREPARED-SUMMARY" {
		t.Fatalf("stored summary = %q, want PREPARED-SUMMARY", summary)
	}
}

func TestCompactBeforeLLM_DefersWhilePreparedPassRunningWhenRequestFits(t *testing.T) {
	summaryStarted := make(chan struct{})
	summaryRelease := make(chan struct{})
	chatStarted := make(chan struct{})
	provider := &preparedCompactionTestProvider{
		summaryResponse:   "PREPARED-SUMMARY",
		chatResponse:      "done",
		summaryStarted:    summaryStarted,
		chatStarted:       chatStarted,
		blockFirstSummary: summaryRelease,
	}
	al, agent, lcm := newPreparedCompactionTestLoop(t, provider)
	const sessionKey = "prepared-running"
	ctx := context.Background()

	seed := preparedNumberedHistory(4, strings.Repeat("seed-message ", 6))
	if err := agent.Sessions.SetHistory(ctx, sessionKey, seed); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	setThresholdAbove(t, agent, sessionKey, -100)
	if !lcm.StartPreparedCompaction(ctx, &PrepareCompactionRequest{SessionKey: sessionKey}) {
		t.Fatal("StartPreparedCompaction returned false")
	}
	select {
	case <-summaryStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("prepared summary did not start")
	}
	agent.PrepareCompaction = false

	done := make(chan error, 1)
	go func() {
		_, err := al.runAgentLoop(context.Background(), agent, processOptions{
			Dispatch:        DispatchRequest{SessionKey: sessionKey, UserMessage: "run the bulky tool"},
			DefaultResponse: defaultResponse,
			EnableSummary:   true,
		})
		done <- err
	}()
	select {
	case <-chatStarted:
		// The main request went out while the prepared summary was still
		// running, so the turn did not wait for the summary.
	case <-time.After(2 * time.Second):
		close(summaryRelease)
		t.Fatal("turn blocked on the running prepared summary instead of deferring")
	}
	close(summaryRelease)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runAgentLoop: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("turn did not complete after releasing the prepared pass")
	}
	waitPreparedCompactionDone(t, lcm, agent, sessionKey)
	// The deferred turn proceeded uncompressed; no synchronous summary ran.
	if summary, _ := agent.Sessions.GetSummary(ctx, sessionKey); summary != "" {
		t.Fatalf("summary = %q after deferred turn, want no synchronous compaction", summary)
	}
	history, _ := agent.Sessions.GetHistory(ctx, sessionKey)
	if len(history) != len(seed)+2 {
		t.Fatalf("history length = %d, want the uncompressed %d", len(history), len(seed)+2)
	}
}

func TestPipeline_PrepareCompactionBeforeToolsStartsInBand(t *testing.T) {
	summaryStarted := make(chan struct{})
	provider := &preparedCompactionTestProvider{
		summaryResponse: "PREPARED-SUMMARY",
		summaryStarted:  summaryStarted,
	}
	al, agent, lcm := newPreparedCompactionTestLoop(t, provider)
	defer al.Close()
	const sessionKey = "prepared-before-tools"
	ctx := context.Background()

	if err := agent.Sessions.SetHistory(
		ctx,
		sessionKey,
		preparedNumberedHistory(4, strings.Repeat("old-message ", 40)),
	); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	// usable = 1200, threshold = 900, band floor = 792; prompt ~844 tokens.
	agent.ContextWindow = 2200
	agent.MaxTokens = 1000
	ts := newTurnState(agent, processOptions{EnableSummary: true}, turnEventScope{
		turnID:  "turn-before-tools",
		context: newTurnContext(nil, nil, nil),
	})
	ts.sessionKey = sessionKey
	exec := newTurnExecution(agent, ts.opts, nil, "", []providers.Message{
		{Role: "system", Content: strings.Repeat("x", 2100)},
	})
	exec.contextWindow = agent.ContextWindow
	exec.maxTokens = agent.MaxTokens
	exec.activeProvider = provider

	NewPipeline(al).prepareCompactionBeforeTools(ctx, ts, exec)
	select {
	case <-summaryStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("prepareCompactionBeforeTools did not start a pass inside the band")
	}
	waitPreparedCompactionDone(t, lcm, agent, sessionKey)
}

func TestFinalize_StartsPreparedCompactionAtTurnEnd(t *testing.T) {
	summaryStarted := make(chan struct{})
	provider := &preparedCompactionTestProvider{
		summaryResponse: "PREPARED-SUMMARY",
		summaryStarted:  summaryStarted,
	}
	al, agent, lcm := newPreparedCompactionTestLoop(t, provider)
	defer al.Close()
	const sessionKey = "prepared-finalize"
	ctx := context.Background()

	seed := preparedNumberedHistory(4, strings.Repeat("old-message ", 40))
	if err := agent.Sessions.SetHistory(ctx, sessionKey, seed); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	// Put the context after the final assistant message at ~92% of the threshold.
	finalMsg := providers.Message{Role: "assistant", Content: "final answer"}
	afterTurn := append(append([]providers.Message(nil), seed...), finalMsg)
	afterUsage := contextUsageFromMessages(agent, afterTurn, "")
	if afterUsage == nil {
		t.Fatal("expected context usage")
	}
	threshold := afterUsage.UsedTokens * 100 / 92
	agent.ContextWindow = threshold*100/agent.SummarizeTokenPercent + agent.MaxTokens

	ts := newTurnState(agent, processOptions{EnableSummary: true}, turnEventScope{
		turnID:  "turn-finalize",
		context: newTurnContext(nil, nil, nil),
	})
	ts.sessionKey = sessionKey
	exec := newTurnExecution(agent, ts.opts, nil, "", nil)
	exec.contextWindow = agent.ContextWindow
	exec.maxTokens = agent.MaxTokens
	pipeline := NewPipeline(al)
	if _, err := pipeline.Finalize(ctx, ctx, ts, exec, TurnEndStatusCompleted, "final answer"); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	select {
	case <-summaryStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("Finalize did not start a prepared compaction near the threshold")
	}
	waitPreparedCompactionDone(t, lcm, agent, sessionKey)
}

type runningPreparedContextManager struct {
	compactCalls int
	cancelCalls  int
}

func (m *runningPreparedContextManager) Assemble(context.Context, *AssembleRequest) (*AssembleResponse, error) {
	return &AssembleResponse{}, nil
}

func (m *runningPreparedContextManager) Compact(context.Context, *CompactRequest) error {
	m.compactCalls++
	return errors.New("sync compaction attempted")
}

func (m *runningPreparedContextManager) Ingest(context.Context, *IngestRequest) error { return nil }
func (m *runningPreparedContextManager) Clear(context.Context, string) error          { return nil }

func (m *runningPreparedContextManager) StartPreparedCompaction(
	context.Context,
	*PrepareCompactionRequest,
) bool {
	return true
}

func (m *runningPreparedContextManager) ApplyPreparedCompaction(
	context.Context,
	*CompactRequest,
) (PreparedCompactionStatus, error) {
	return PreparedCompactionRunning, nil
}

func (m *runningPreparedContextManager) CancelPreparedCompaction(string) {
	m.cancelCalls++
}

func TestCompactBeforeLLM_FallsBackToSyncWhenPreparedRunningAndRequestDoesNotFit(t *testing.T) {
	manager := &runningPreparedContextManager{}
	agent := &AgentInstance{
		ID:                    "agent-over-budget",
		Provider:              usageAnchorTestProvider{},
		ContextWindow:         1000,
		MaxTokens:             500,
		SummarizeTokenPercent: 75,
		PrepareCompaction:     true,
		Tools:                 tools.NewToolRegistry(),
	}
	ts := &turnState{
		agent:      agent,
		sessionKey: "over-budget",
		opts:       processOptions{EnableSummary: true},
	}
	exec := &turnExecution{
		activeProvider: agent.Provider,
		llmModelName:   "anchor-test-model",
		contextWindow:  agent.ContextWindow,
		maxTokens:      agent.MaxTokens,
		messages: []providers.Message{
			{Role: "user", Content: strings.Repeat("x", 1500)},
		},
	}
	p := &Pipeline{al: &AgentLoop{}, ContextManager: manager}
	p.CompactBeforeLLM(context.Background(), ts, exec)

	if manager.cancelCalls != 1 {
		t.Fatalf("cancel calls = %d, want the running pass canceled before sync fallback", manager.cancelCalls)
	}
	if manager.compactCalls != 1 {
		t.Fatalf("sync compact calls = %d, want 1 when the request no longer fits", manager.compactCalls)
	}
}

func TestPreparedCompaction_DisabledByAgentConfig(t *testing.T) {
	provider := &preparedCompactionTestProvider{summaryResponse: "PREPARED-SUMMARY"}
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:             t.TempDir(),
				ModelName:             "test-model",
				MaxTokens:             1000,
				MaxToolIterations:     10,
				SummarizeTokenPercent: 75,
			},
		},
	}
	legacyProtectionOff(&cfg.Agents.Defaults)
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	agent := al.registry.GetDefaultAgent()
	if !agent.PrepareCompaction {
		t.Fatal("PrepareCompaction default = false, want true")
	}
	disabled := false
	cfg.Agents.Defaults.PrepareCompaction = &disabled
	al2 := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	agent2 := al2.registry.GetDefaultAgent()
	if agent2.PrepareCompaction {
		t.Fatal("PrepareCompaction = true with config false")
	}

	const sessionKey = "prepared-disabled"
	ctx := context.Background()
	seed := preparedNumberedHistory(4, strings.Repeat("seed-message ", 60))
	if err := agent2.Sessions.SetHistory(ctx, sessionKey, seed); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	// Put the current context in the preparation band (92% of the threshold).
	hist, summ := readSessionContext(agent2, sessionKey)
	usage := contextUsageFromMessages(agent2, hist, summ)
	if usage == nil || usage.UsedTokens <= 0 {
		t.Fatal("expected non-zero context usage")
	}
	threshold := usage.UsedTokens * 100 / 92
	agent2.ContextWindow = threshold*100/agent2.SummarizeTokenPercent + agent2.MaxTokens
	pipeline := NewPipeline(al2)
	ts := newTurnState(agent2, processOptions{EnableSummary: true}, turnEventScope{
		turnID:  "turn-disabled",
		context: newTurnContext(nil, nil, nil),
	})
	ts.sessionKey = sessionKey
	pipeline.prepareCompactionAtTurnEnd(ts)
	time.Sleep(50 * time.Millisecond)
	if provider.summaryCalls != 0 {
		t.Fatalf("summary calls = %d with PrepareCompaction disabled", provider.summaryCalls)
	}

	// The same state with preparation enabled starts a pass.
	provider2 := &preparedCompactionTestProvider{
		summaryResponse: "PREPARED-SUMMARY",
		summaryStarted:  make(chan struct{}),
	}
	// Restore the default (nil) so the new agent defaults to enabled.
	cfg.Agents.Defaults.PrepareCompaction = nil
	al4 := NewAgentLoop(cfg, bus.NewMessageBus(), provider2)
	agent4 := al4.registry.GetDefaultAgent()
	if err := agent4.Sessions.SetHistory(ctx, sessionKey, seed); err != nil {
		t.Fatalf("SetHistory enabled default: %v", err)
	}
	agent4.ContextWindow = agent2.ContextWindow
	agent4.MaxTokens = agent2.MaxTokens
	ts4 := newTurnState(agent4, processOptions{EnableSummary: true}, turnEventScope{
		turnID:  "turn-enabled",
		context: newTurnContext(nil, nil, nil),
	})
	ts4.sessionKey = sessionKey
	NewPipeline(al4).prepareCompactionAtTurnEnd(ts4)
	select {
	case <-provider2.summaryStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("prepareCompactionAtTurnEnd did not start a pass when enabled")
	}
}

func TestPreparedCompaction_ClearCancelsPass(t *testing.T) {
	summaryStarted := make(chan struct{})
	summaryRelease := make(chan struct{})
	provider := &preparedCompactionTestProvider{
		summaryResponse:   "PREPARED-SUMMARY",
		summaryStarted:    summaryStarted,
		blockFirstSummary: summaryRelease,
	}
	_, agent, lcm := newPreparedCompactionTestLoop(t, provider)
	const sessionKey = "prepared-clear"
	ctx := context.Background()
	if err := agent.Sessions.SetHistory(
		ctx,
		sessionKey,
		alternatingHistory(4, strings.Repeat("seed ", 40)),
	); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	if !lcm.StartPreparedCompaction(ctx, &PrepareCompactionRequest{SessionKey: sessionKey}) {
		t.Fatal("StartPreparedCompaction returned false")
	}
	select {
	case <-summaryStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("prepared summary did not start")
	}
	if err := lcm.Clear(ctx, sessionKey); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	close(summaryRelease)
	deadline := time.Now().Add(2 * time.Second)
	for {
		lcm.preparedMu.Lock()
		_, present := lcm.prepared[compactionHealthKey(agent, sessionKey)]
		lcm.preparedMu.Unlock()
		if !present {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("prepared entry survived Clear")
		}
		time.Sleep(5 * time.Millisecond)
	}
	status, err := lcm.ApplyPreparedCompaction(ctx, &CompactRequest{
		SessionKey: sessionKey,
		Reason:     ContextCompressReasonThreshold,
	})
	if err != nil || status != PreparedCompactionNone {
		t.Fatalf("Apply after Clear = (%v, %v), want (None, nil)", status, err)
	}
}
