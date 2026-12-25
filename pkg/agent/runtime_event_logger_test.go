package agent

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func TestRuntimeEventLogFieldsSummarizeAgentPayload(t *testing.T) {
	fields := runtimeEventLogFields(runtimeevents.Event{
		ID:       "evt-test",
		Kind:     runtimeevents.KindAgentToolExecStart,
		Severity: runtimeevents.SeverityInfo,
		Source: runtimeevents.Source{
			Component: "agent",
			Name:      "main",
		},
		Scope: runtimeevents.Scope{
			AgentID:    "main",
			SessionKey: "session-1",
			TurnID:     "turn-1",
		},
		Payload: ToolExecStartPayload{
			Tool: "exec",
			Arguments: map[string]any{
				"secret": "should-not-be-logged-by-default",
			},
		},
	})

	if fields["event_id"] != "evt-test" || fields["source_component"] != "agent" {
		t.Fatalf("missing common event fields: %#v", fields)
	}
	if fields["tool"] != "exec" || fields["args_count"] != 1 {
		t.Fatalf("missing safe agent payload summary fields: %#v", fields)
	}
	if _, ok := fields["payload"]; ok {
		t.Fatalf("raw payload should not be included by runtimeEventLogFields: %#v", fields)
	}
}

func TestRuntimeEventLogFieldsSummarizeLLMTokenUsage(t *testing.T) {
	fields := runtimeEventLogFields(runtimeevents.Event{
		Kind:     runtimeevents.KindAgentLLMResponse,
		Severity: runtimeevents.SeverityInfo,
		Payload: LLMResponsePayload{
			ContentLen:   42,
			ToolCalls:    1,
			HasReasoning: true,
			InputTokens:  120,
			OutputTokens: 30,
			TotalTokens:  150,
		},
	})

	if fields["content_len"] != 42 || fields["tool_calls"] != 1 || fields["has_reasoning"] != true {
		t.Fatalf("missing LLM response summary fields: %#v", fields)
	}
	if fields["input_tokens"] != 120 ||
		fields["output_tokens"] != 30 ||
		fields["total_tokens"] != 150 {
		t.Fatalf("missing LLM token usage summary fields: %#v", fields)
	}
}

func TestRuntimeEventLogFieldsSummarizeLifecyclePayloads(t *testing.T) {
	start := runtimeEventLogFields(runtimeevents.Event{
		Kind:    runtimeevents.KindAgentSessionStart,
		Payload: SessionStartPayload{Reason: SessionStartReasonResume},
	})
	if start["reason"] != SessionStartReasonResume {
		t.Fatalf("session start fields = %#v", start)
	}
	end := runtimeEventLogFields(runtimeevents.Event{
		Kind:    runtimeevents.KindAgentSessionEnd,
		Payload: SessionEndPayload{Reason: SessionEndReasonShutdown},
	})
	if end["reason"] != SessionEndReasonShutdown {
		t.Fatalf("session end fields = %#v", end)
	}
	before := runtimeEventLogFields(runtimeevents.Event{
		Kind: runtimeevents.KindAgentCompactBefore,
		Payload: CompactBeforePayload{
			Reason:             ContextCompressReasonManual,
			Budget:             120000,
			ActiveTurnMessages: 3,
			Instructions:       "focus on API decisions",
		},
	})
	if before["reason"] != ContextCompressReasonManual || before["budget"] != 120000 ||
		before["active_turn_messages"] != 3 || before["instructions"] != "focus on API decisions" {
		t.Fatalf("compact before fields = %#v", before)
	}
	after := runtimeEventLogFields(runtimeevents.Event{
		Kind: runtimeevents.KindAgentCompactAfter,
		Payload: CompactAfterPayload{
			Reason:             ContextCompressReasonManual,
			Compacted:          true,
			TokensBefore:       3400,
			TokensAfter:        1200,
			LeafSummaries:      2,
			CondensedSummaries: 1,
		},
	})
	if after["reason"] != ContextCompressReasonManual || after["compacted"] != true ||
		after["tokens_before"] != 3400 || after["tokens_after"] != 1200 ||
		after["leaf_summaries"] != 2 || after["condensed_summaries"] != 1 {
		t.Fatalf("compact after fields = %#v", after)
	}
}

func TestRuntimeEventLogFieldsSummarizeSkippedToolHookOutcome(t *testing.T) {
	fields := runtimeEventLogFields(runtimeevents.Event{
		Kind:     runtimeevents.KindAgentToolExecSkipped,
		Severity: runtimeevents.SeverityWarn,
		Payload: ToolExecSkippedPayload{
			Tool:        "bash",
			Reason:      "Tool execution denied by hook: policy timeout",
			HookOutcome: HookOutcomeHookTimeout,
		},
	})

	if fields["tool"] != "bash" || fields["reason"] != "Tool execution denied by hook: policy timeout" {
		t.Fatalf("missing skipped tool summary fields: %#v", fields)
	}
	if fields["hook_outcome"] != HookOutcomeHookTimeout {
		t.Fatalf("hook_outcome = %#v, want %q", fields["hook_outcome"], HookOutcomeHookTimeout)
	}

	fields = runtimeEventLogFields(runtimeevents.Event{
		Kind:     runtimeevents.KindAgentToolExecSkipped,
		Severity: runtimeevents.SeverityWarn,
		Payload: ToolExecSkippedPayload{
			Tool:   "bash",
			Reason: "turn aborted",
		},
	})
	if _, ok := fields["hook_outcome"]; ok {
		t.Fatalf("non-hook skip should not include hook_outcome: %#v", fields)
	}
}

func TestRuntimeEventLogFieldsIncludeSafeAttrs(t *testing.T) {
	fields := runtimeEventLogFields(runtimeevents.Event{
		ID:       "evt-gateway",
		Kind:     runtimeevents.KindGatewayReady,
		Severity: runtimeevents.SeverityInfo,
		Attrs: map[string]any{
			"duration_ms": 42,
			"error":       "startup failed",
			"event_kind":  "conflict",
		},
	})

	if fields["duration_ms"] != 42 || fields["error"] != "startup failed" {
		t.Fatalf("missing safe attrs: %#v", fields)
	}
	if fields["event_kind"] != runtimeevents.KindGatewayReady.String() {
		t.Fatalf("event_kind overwritten by attrs: %#v", fields)
	}
	if fields["attr_event_kind"] != "conflict" {
		t.Fatalf("conflicting attr not preserved with prefix: %#v", fields)
	}
	if _, ok := fields["payload"]; ok {
		t.Fatalf("raw payload should not be included by runtimeEventLogFields: %#v", fields)
	}
}

func runtimeEventLoggerStateForTest(
	al *AgentLoop,
) (*runtimeEventLogger, runtimeevents.Subscription) {
	al.runtimeEventLogMu.RLock()
	defer al.runtimeEventLogMu.RUnlock()
	return al.runtimeEventLogger, al.runtimeEventLogSub
}

func TestReloadProviderAndConfigRefreshesRuntimeEventLogger(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	cfg.Events.Logging.Include = []string{"agent.*"}

	al := NewAgentLoop(cfg, bus.NewMessageBus(), &mockProvider{})
	defer al.Close()

	eventLogger, logSub := runtimeEventLoggerStateForTest(al)
	if eventLogger == nil || logSub == nil {
		t.Fatal("expected initial runtime event logger subscription")
	}
	if eventLogger.shouldLog(runtimeevents.Event{
		Kind:     runtimeevents.KindGatewayReloadCompleted,
		Severity: runtimeevents.SeverityInfo,
	}) {
		t.Fatal("initial agent-only logging should not log gateway reload events")
	}

	reloaded := config.DefaultConfig()
	reloaded.Agents.Defaults.Workspace = cfg.Agents.Defaults.Workspace
	reloaded.Events.Logging.Include = []string{"gateway.*"}
	if err := al.ReloadProviderAndConfig(context.Background(), &mockProvider{}, reloaded); err != nil {
		t.Fatalf("ReloadProviderAndConfig() error = %v", err)
	}

	eventLogger, logSub = runtimeEventLoggerStateForTest(al)
	if eventLogger == nil || logSub == nil {
		t.Fatal("expected runtime event logger subscription after reload")
	}
	if !eventLogger.shouldLog(runtimeevents.Event{
		Kind:     runtimeevents.KindGatewayReloadCompleted,
		Severity: runtimeevents.SeverityInfo,
	}) {
		t.Fatal("reloaded gateway logging should log gateway reload events")
	}
	if eventLogger.shouldLog(runtimeevents.Event{
		Kind:     runtimeevents.KindAgentTurnStart,
		Severity: runtimeevents.SeverityInfo,
	}) {
		t.Fatal("reloaded gateway-only logging should not log agent events")
	}

	disabled := config.DefaultConfig()
	disabled.Agents.Defaults.Workspace = cfg.Agents.Defaults.Workspace
	disabled.Events.Logging.Enabled = false
	if err := al.ReloadProviderAndConfig(context.Background(), &mockProvider{}, disabled); err != nil {
		t.Fatalf("ReloadProviderAndConfig() with disabled logging error = %v", err)
	}
	eventLogger, logSub = runtimeEventLoggerStateForTest(al)
	if eventLogger != nil || logSub != nil {
		t.Fatal("expected runtime event logger to be disabled after reload")
	}
}

type reloadBlockingProvider struct {
	chatStarted chan struct{}
	releaseChat chan struct{}
	closeCalled chan struct{}
}

func (p *reloadBlockingProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	options map[string]any,
) (*providers.LLMResponse, error) {
	select {
	case <-p.chatStarted:
	default:
		close(p.chatStarted)
	}

	select {
	case <-p.releaseChat:
		return &providers.LLMResponse{Content: "done"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *reloadBlockingProvider) GetDefaultModel() string {
	return "reload-blocking"
}

func (p *reloadBlockingProvider) Close() {
	select {
	case <-p.closeCalled:
	default:
		close(p.closeCalled)
	}
}

func TestReloadProviderAndConfigWaitsForInFlightRequestsBeforeClosingOldProvider(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()

	oldProvider := &reloadBlockingProvider{
		chatStarted: make(chan struct{}),
		releaseChat: make(chan struct{}),
		closeCalled: make(chan struct{}),
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), oldProvider)
	defer al.Close()

	msg := testInboundMessage(bus.InboundMessage{
		Channel:  "test",
		ChatID:   "reload-chat",
		SenderID: "user-1",
		Content:  "hold request open",
	})

	reqDone := make(chan error, 1)
	go func() {
		_, err := al.processMessage(context.Background(), msg)
		reqDone <- err
	}()

	select {
	case <-oldProvider.chatStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight provider request")
	}

	reloadDone := make(chan error, 1)
	go func() {
		reloaded := config.DefaultConfig()
		reloaded.Agents.Defaults.Workspace = cfg.Agents.Defaults.Workspace
		reloadDone <- al.ReloadProviderAndConfig(context.Background(), &mockProvider{}, reloaded)
	}()

	select {
	case <-oldProvider.closeCalled:
		t.Fatal("old provider closed before in-flight request completed")
	case err := <-reloadDone:
		t.Fatalf("reload returned early: %v", err)
	case <-time.After(150 * time.Millisecond):
	}

	close(oldProvider.releaseChat)

	select {
	case err := <-reqDone:
		if err != nil {
			t.Fatalf("processMessage() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight request to complete")
	}

	select {
	case err := <-reloadDone:
		if err != nil {
			t.Fatalf("ReloadProviderAndConfig() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for reload to finish")
	}

	select {
	case <-oldProvider.closeCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for old provider close")
	}
}

func TestWaitForActiveRequestsHonorsContextCancellation(t *testing.T) {
	al := &AgentLoop{}
	al.activeReqCond = sync.NewCond(&al.activeReqMu)
	al.activeRequestsInc()
	defer al.activeRequestsDec()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if al.waitForActiveRequests(ctx, time.Second) {
		t.Fatal("waitForActiveRequests() = true, want false on canceled context")
	}
}

func TestReloadProviderAndConfigReturnsCanceledErrorWhenRegistryCreationPanics(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()

	al := NewAgentLoop(cfg, bus.NewMessageBus(), &mockProvider{})
	defer al.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := al.ReloadProviderAndConfig(ctx, &panicProviderForReloadTest{}, cfg)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ReloadProviderAndConfig() error = %v, want context canceled", err)
	}
}

type panicProviderForReloadTest struct{}

func (p *panicProviderForReloadTest) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	options map[string]any,
) (*providers.LLMResponse, error) {
	return &providers.LLMResponse{Content: "unused"}, nil
}

func (p *panicProviderForReloadTest) GetDefaultModel() string {
	panic("boom")
}

func TestCloseRuntimeEventLoggerSubscriptionWaitsForDrain(t *testing.T) {
	eventBus := runtimeevents.NewBus()
	defer func() {
		if err := eventBus.Close(); err != nil {
			t.Fatalf("Close failed: %v", err)
		}
	}()

	var handled atomic.Uint64
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	sub, err := eventBus.Channel().Subscribe(
		context.Background(),
		runtimeevents.SubscribeOptions{
			Name:        "runtime-event-logger",
			Buffer:      2,
			Concurrency: runtimeevents.Locked,
		},
		func(context.Context, runtimeevents.Event) error {
			if handled.Add(1) == 1 {
				close(firstStarted)
				<-releaseFirst
			}
			return nil
		},
	)
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}

	first := eventBus.Publish(context.Background(), runtimeevents.Event{Kind: runtimeevents.Kind("test.first")})
	if first.Delivered != 1 {
		t.Fatalf("first Publish = %+v, want one delivered event", first)
	}
	select {
	case <-firstStarted:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for first handler to start")
	}
	second := eventBus.Publish(context.Background(), runtimeevents.Event{Kind: runtimeevents.Kind("test.second")})
	if second.Delivered != 1 {
		t.Fatalf("second Publish = %+v, want one delivered event", second)
	}

	closeReturned := make(chan struct{})
	go func() {
		closeRuntimeEventLoggerSubscription(sub)
		close(closeReturned)
	}()

	select {
	case <-closeReturned:
		t.Fatal("runtime event logger close returned before buffered events drained")
	case <-time.After(50 * time.Millisecond):
	}

	close(releaseFirst)
	select {
	case <-closeReturned:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for runtime event logger close to return")
	}
	if got := handled.Load(); got != 2 {
		t.Fatalf("handled = %d, want 2", got)
	}
}
