// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	integrationtools "github.com/afjcjsbx/picoclaw/pkg/tools/integration"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type failingTurnProvider struct {
	err error
}

func (p *failingTurnProvider) Chat(
	context.Context,
	[]providers.Message,
	[]providers.ToolDefinition,
	string,
	map[string]any,
) (*providers.LLMResponse, error) {
	return nil, p.err
}

func (p *failingTurnProvider) GetDefaultModel() string {
	return "failing-turn-model"
}

type sequenceTurnProvider struct {
	mu            sync.Mutex
	calls         int
	firstResponse string
	secondErr     error
	onFirstCall   func()
}

func (p *sequenceTurnProvider) Chat(
	context.Context,
	[]providers.Message,
	[]providers.ToolDefinition,
	string,
	map[string]any,
) (*providers.LLMResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.calls == 1 {
		if p.onFirstCall != nil {
			p.onFirstCall()
		}
		return &providers.LLMResponse{Content: p.firstResponse}, nil
	}
	return nil, p.secondErr
}

func (p *sequenceTurnProvider) GetDefaultModel() string {
	return "sequence-turn-model"
}

func newTurnFailureTestLoop(
	t *testing.T,
	provider providers.LLMProvider,
) (*AgentLoop, *bus.MessageBus) {
	t.Helper()
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:           t.TempDir(),
				ModelName:           "test-model",
				MaxTokens:           4096,
				MaxToolIterations:   10,
				MaxLLMRetries:       0,
				LLMRetryBackoffSecs: 0,
			},
		},
	}
	msgBus := bus.NewMessageBus()
	al := NewAgentLoop(cfg, msgBus, provider)
	t.Cleanup(al.Close)
	return al, msgBus
}

func newPicoFailureInbound(messageID, content string) bus.InboundMessage {
	return bus.NormalizeInboundMessage(bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:   "pico",
			ChatID:    "pico:session-1",
			ChatType:  "direct",
			SenderID:  "pico-user",
			MessageID: messageID,
		},
		Content:    content,
		SessionKey: "session-1",
		Channel:    "pico",
		ChatID:     "pico:session-1",
		MessageID:  messageID,
	})
}

func TestPublishTurnFailureBypassesMessageToolSuppression(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	defaultAgent := al.registry.GetDefaultAgent()
	if defaultAgent == nil {
		t.Fatal("expected default agent")
	}
	messageTool := integrationtools.NewMessageTool()
	messageTool.SetSendCallback(func(
		context.Context,
		string, string, string, string,
		[]bus.MediaPart,
	) error {
		return nil
	})
	defaultAgent.Tools.Register(messageTool)

	result := messageTool.Execute(
		toolshared.WithToolSessionContext(context.Background(), "main", "session-1", nil),
		map[string]any{
			"content": "ack",
			"channel": "telegram",
			"chat_id": "-100123",
		},
	)
	if result == nil || result.IsError {
		t.Fatalf("message tool execute failed: %+v", result)
	}

	al.publishTurnFailure(context.Background(), nil, "telegram", "-100123", "session-1", turnFailure{
		Outbound: bus.OutboundError{Code: bus.OutboundErrorTurn, Retryable: true},
		Notice:   "turn failed",
	})

	select {
	case outbound := <-msgBus.OutboundChan():
		if outbound.Content != "turn failed" {
			t.Fatalf("outbound content = %q, want turn failed", outbound.Content)
		}
		if outbound.Error == nil || outbound.Error.Code != bus.OutboundErrorTurn {
			t.Fatalf("outbound error = %+v, want turn_error", outbound.Error)
		}
	case <-time.After(time.Second):
		t.Fatal("expected failure notice despite the message tool having sent earlier")
	}
}

func TestPublishTurnFailureSurvivesCanceledContext(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	al.publishTurnFailure(ctx, nil, "telegram", "-100123", "session-1", turnFailure{
		Outbound: bus.OutboundError{Code: bus.OutboundErrorTurn, Retryable: true},
		Notice:   "turn failed",
	})

	select {
	case outbound := <-msgBus.OutboundChan():
		if outbound.Content != "turn failed" {
			t.Fatalf("outbound content = %q, want turn failed", outbound.Content)
		}
	case <-time.After(time.Second):
		t.Fatal("expected failure notice to survive a canceled parent context")
	}
}

func TestPublishTurnFailureSkipsInternalChannels(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	al.publishTurnFailure(context.Background(), nil, "cli", "chat-1", "session-1", turnFailure{
		Outbound: bus.OutboundError{Code: bus.OutboundErrorTurn, Retryable: true},
		Notice:   "turn failed",
	})

	select {
	case outbound := <-msgBus.OutboundChan():
		t.Fatalf("unexpected outbound for internal channel: %q", outbound.Content)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestMaybePublishErrorUsesSafeClassifiedNotice(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	if !al.maybePublishError(
		context.Background(),
		nil,
		"telegram",
		"-100123",
		"session-1",
		errors.New("provider exploded with secret body"),
	) {
		t.Fatal("maybePublishError() = false, want true")
	}

	select {
	case outbound := <-msgBus.OutboundChan():
		if outbound.Content != turnFailureNotice {
			t.Fatalf("outbound content = %q, want %q", outbound.Content, turnFailureNotice)
		}
		if strings.Contains(outbound.Content, "provider exploded") {
			t.Fatalf("outbound content leaked provider detail: %q", outbound.Content)
		}
		if outbound.Error == nil {
			t.Fatal("outbound error metadata is nil")
		}
		if outbound.Error.Code != bus.OutboundErrorTurn || !outbound.Error.Retryable {
			t.Fatalf("outbound error = %+v, want retryable turn_error", outbound.Error)
		}
		if outbound.Context.Raw[metadataKeyOutboundKind] != outboundKindFinal {
			t.Fatalf("outbound kind = %q, want %q",
				outbound.Context.Raw[metadataKeyOutboundKind], outboundKindFinal)
		}
	case <-time.After(time.Second):
		t.Fatal("expected processing error notice")
	}
}

func TestMaybePublishErrorPreservesCorrelationAndHidesProviderDetails(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	inbound := &bus.InboundContext{
		Channel:   "pico",
		ChatID:    "pico:session-1",
		MessageID: "req-123",
	}
	err := errors.New(
		`LLM call failed after retries: API request failed: Status: 429 Body: {"error":"provider secret 429 body"}`,
	)
	if !al.maybePublishError(
		context.Background(),
		inbound,
		"pico",
		"pico:session-1",
		"session-1",
		err,
	) {
		t.Fatal("maybePublishError() = false, want true")
	}

	select {
	case outbound := <-msgBus.OutboundChan():
		if outbound.Error == nil {
			t.Fatal("outbound error metadata is nil")
		}
		if outbound.Error.Code != bus.OutboundErrorRateLimit || !outbound.Error.Retryable {
			t.Fatalf("outbound error = %+v, want retryable rate_limit", outbound.Error)
		}
		if outbound.Content != rateLimitFailureNotice {
			t.Fatalf("outbound content = %q, want %q", outbound.Content, rateLimitFailureNotice)
		}
		if strings.Contains(outbound.Content, "provider secret") ||
			strings.Contains(outbound.Content, "429") {
			t.Fatalf("outbound content leaked provider detail: %q", outbound.Content)
		}
		if outbound.Context.MessageID != "req-123" {
			t.Fatalf("outbound MessageID = %q, want req-123", outbound.Context.MessageID)
		}
		if outbound.Context.ReplyToMessageID != "req-123" {
			t.Fatalf("outbound ReplyToMessageID = %q, want req-123", outbound.Context.ReplyToMessageID)
		}
	case <-time.After(time.Second):
		t.Fatal("expected processing error notice")
	}
}

func TestMaybePublishErrorReturnsFalseOnCanceledContext(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	if al.maybePublishError(
		context.Background(),
		nil,
		"pico",
		"pico:session-1",
		"session-1",
		context.Canceled,
	) {
		t.Fatal("maybePublishError() = true for context.Canceled, want false")
	}
	select {
	case outbound := <-msgBus.OutboundChan():
		t.Fatalf("unexpected outbound on context cancellation: %+v", outbound)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRunTurnWithSteering_ProviderFailurePublishesStructuredError(t *testing.T) {
	errSecret := errors.New(
		`LLM call failed after retries: API request failed: Status: 401 Body: {"error":"secret upstream detail"}`,
	)
	al, msgBus := newTurnFailureTestLoop(t, &failingTurnProvider{err: errSecret})

	al.runTurnWithSteering(context.Background(), newPicoFailureInbound("req-steer", "hello"))

	outbound := receiveOutboundMessage(t, msgBus)
	assertStructuredTurnFailure(t, outbound, bus.OutboundErrorAuth, "req-steer", "secret upstream detail")
}

func TestRunTurnWithSteering_ContinuationFailurePublishesStructuredError(t *testing.T) {
	continuationErr := errors.New(
		`LLM call failed after retries: API request failed: Status: 401 Body: {"error":"continuation secret"}`,
	)
	provider := &sequenceTurnProvider{
		firstResponse: "initial answer",
		secondErr:     continuationErr,
	}
	al, msgBus := newTurnFailureTestLoop(t, provider)

	msg := newPicoFailureInbound("req-cont", "hello")
	// Queue a steering message while the first provider call is running so
	// the turn ends by draining a continuation that fails.
	target, err := al.buildContinuationTarget(msg)
	if err != nil {
		t.Fatalf("buildContinuationTarget() error = %v", err)
	}
	if target == nil {
		t.Fatal("expected a continuation target")
	}
	provider.onFirstCall = func() {
		if err := al.enqueueSteeringMessage(
			target.SessionKey,
			"main",
			providers.Message{Role: "user", Content: "follow-up"},
		); err != nil {
			t.Errorf("enqueueSteeringMessage() error = %v", err)
		}
	}

	al.runTurnWithSteering(context.Background(), msg)

	var failure *bus.OutboundMessage
	deadline := time.After(2 * time.Second)
	for failure == nil {
		select {
		case outbound := <-msgBus.OutboundChan():
			if outbound.Error != nil {
				snapshot := outbound
				failure = &snapshot
			}
		case <-deadline:
			t.Fatal("expected structured continuation failure")
		}
	}
	assertStructuredTurnFailure(t, *failure, bus.OutboundErrorAuth, "req-cont", "continuation secret")

	provider.mu.Lock()
	calls := provider.calls
	provider.mu.Unlock()
	if calls != 2 {
		t.Fatalf("provider calls = %d, want 2", calls)
	}
}

func TestProcessMessageSync_SystemFailurePublishesToOriginChannel(t *testing.T) {
	errSecret := errors.New(
		`LLM call failed after retries: API request failed: Status: 401 Body: {"error":"system secret 401"}`,
	)
	al, msgBus := newTurnFailureTestLoop(t, &failingTurnProvider{err: errSecret})

	msg := bus.NormalizeInboundMessage(bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:   "system",
			ChatID:    "pico:pico:session-1",
			ChatType:  "direct",
			SenderID:  "async:exec",
			MessageID: "req-system",
		},
		Content: "background done",
	})
	al.processMessageSync(context.Background(), msg)

	outbound := receiveOutboundMessage(t, msgBus)
	if outbound.Channel != "pico" || outbound.ChatID != "pico:session-1" {
		t.Fatalf("outbound target = %s/%s, want pico/pico:session-1", outbound.Channel, outbound.ChatID)
	}
	assertStructuredTurnFailure(t, outbound, bus.OutboundErrorAuth, "req-system", "system secret 401")
}

func TestRunWorkerPanicPublishesStructuredFailure(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         t.TempDir(),
				ModelName:         "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
				MaxParallelTurns:  1,
			},
		},
	}
	msgBus := bus.NewMessageBus()
	provider := &panicAfterStartProvider{started: make(chan struct{})}
	al := NewAgentLoop(cfg, msgBus, provider)
	defer al.Close()

	runCtx, cancelRun := context.WithCancel(context.Background())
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

	msg := bus.NormalizeInboundMessage(bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:   "pico",
			ChatID:    "pico:session-1",
			ChatType:  "direct",
			SenderID:  "pico-user",
			MessageID: "req-panic",
		},
		Content:    "trigger panic",
		SessionKey: "panic-session",
	})
	if err := msgBus.PublishInbound(context.Background(), msg); err != nil {
		t.Fatalf("PublishInbound() error = %v", err)
	}

	select {
	case <-provider.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for provider panic")
	}

	outbound := receiveOutboundMessage(t, msgBus)
	if outbound.Content != panicNoticeMessage {
		t.Fatalf("outbound content = %q, want %q", outbound.Content, panicNoticeMessage)
	}
	if outbound.Error == nil ||
		outbound.Error.Code != bus.OutboundErrorInternal ||
		!outbound.Error.Retryable {
		t.Fatalf("outbound error = %+v, want retryable internal_error", outbound.Error)
	}
	if outbound.Context.MessageID != "req-panic" {
		t.Fatalf("outbound MessageID = %q, want req-panic", outbound.Context.MessageID)
	}
	if outbound.Context.ReplyToMessageID != "req-panic" {
		t.Fatalf("outbound ReplyToMessageID = %q, want req-panic", outbound.Context.ReplyToMessageID)
	}
}

func receiveOutboundMessage(t *testing.T, msgBus *bus.MessageBus) bus.OutboundMessage {
	t.Helper()
	select {
	case outbound := <-msgBus.OutboundChan():
		return outbound
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for outbound message")
		return bus.OutboundMessage{}
	}
}

func assertStructuredTurnFailure(
	t *testing.T,
	outbound bus.OutboundMessage,
	wantCode bus.OutboundErrorCode,
	wantRequestID, forbiddenDetail string,
) {
	t.Helper()
	if outbound.Error == nil {
		t.Fatal("outbound error metadata is nil")
	}
	if outbound.Error.Code != wantCode {
		t.Fatalf("outbound error code = %q, want %q", outbound.Error.Code, wantCode)
	}
	if strings.Contains(outbound.Content, forbiddenDetail) {
		t.Fatalf("outbound content leaked provider detail %q: %q", forbiddenDetail, outbound.Content)
	}
	if outbound.Context.MessageID != wantRequestID {
		t.Fatalf("outbound MessageID = %q, want %q", outbound.Context.MessageID, wantRequestID)
	}
	if outbound.Context.ReplyToMessageID != wantRequestID {
		t.Fatalf("outbound ReplyToMessageID = %q, want %q", outbound.Context.ReplyToMessageID, wantRequestID)
	}
}
