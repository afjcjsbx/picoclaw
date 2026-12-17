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
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func retryDefaults() config.AgentDefaults {
	return config.AgentDefaults{
		LLMRetryOnEmptyContent:  true,
		LLMRetryOnFinishReasons: []string{"length"},
	}
}

func TestSemanticRetryError_RetriableResponses(t *testing.T) {
	tests := []struct {
		name     string
		resp     *providers.LLMResponse
		contains string
	}{
		{
			name:     "empty content",
			resp:     &providers.LLMResponse{FinishReason: "stop"},
			contains: "empty content",
		},
		{
			name:     "whitespace only content",
			resp:     &providers.LLMResponse{Content: " \n\t ", FinishReason: "stop"},
			contains: "empty content",
		},
		{
			name:     "truncated with partial content",
			resp:     &providers.LLMResponse{Content: "partial", FinishReason: "length"},
			contains: "finish_reason",
		},
		{
			// openai_compat rewrites "length" to "truncated" on the
			// non-streaming path, so the default config must cover both.
			name:     "truncated spelling from openai-compatible path",
			resp:     &providers.LLMResponse{Content: "partial", FinishReason: "truncated"},
			contains: "truncated",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := semanticRetryError(retryDefaults(), tc.resp)
			if err == nil {
				t.Fatal("expected a retriable error, got nil")
			}
			if !errors.Is(err, errSemanticRetry) {
				t.Fatalf("error %v does not wrap errSemanticRetry", err)
			}
			if !strings.Contains(err.Error(), tc.contains) {
				t.Fatalf("error %q does not mention %q", err, tc.contains)
			}
		})
	}
}

func TestSemanticRetryError_UsableResponses(t *testing.T) {
	tests := []struct {
		name string
		opts config.AgentDefaults
		resp *providers.LLMResponse
	}{
		{
			name: "normal answer",
			opts: retryDefaults(),
			resp: &providers.LLMResponse{Content: "done", FinishReason: "stop"},
		},
		{
			name: "empty content when retry disabled",
			opts: config.AgentDefaults{LLMRetryOnFinishReasons: []string{"length"}},
			resp: &providers.LLMResponse{FinishReason: "stop"},
		},
		{
			name: "tool call without text",
			opts: retryDefaults(),
			resp: &providers.LLMResponse{
				FinishReason: "tool_calls",
				ToolCalls:    []providers.ToolCall{{ID: "call-1", Name: "read_file"}},
			},
		},
		{
			name: "truncated when finish reasons are not configured",
			opts: config.AgentDefaults{LLMRetryOnEmptyContent: true},
			resp: &providers.LLMResponse{Content: "partial", FinishReason: "length"},
		},
		{
			name: "nil response",
			opts: retryDefaults(),
			resp: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := semanticRetryError(tc.opts, tc.resp); err != nil {
				t.Fatalf("expected nil, got %v", err)
			}
		})
	}
}

func TestSemanticRetryError_CustomFinishReasons(t *testing.T) {
	opts := config.AgentDefaults{
		LLMRetryOnFinishReasons: []string{"length", "max_tokens"},
	}
	for reason, want := range map[string]bool{
		"length":         true,
		"max_tokens":     true,
		"stop":           false,
		"content_filter": false,
	} {
		err := semanticRetryError(opts, &providers.LLMResponse{Content: "ok", FinishReason: reason})
		if got := err != nil; got != want {
			t.Errorf("finish_reason=%q: retry=%v, want %v (err=%v)", reason, got, want, err)
		}
	}
}

func TestTransientLLMRetryReason_ClassifiesSemanticError(t *testing.T) {
	reason, ok := transientLLMRetryReason(fmt.Errorf("wrapped: %w", errSemanticRetry))
	if !ok {
		t.Fatal("expected semantic error to be retriable")
	}
	if reason != "semantic" {
		t.Fatalf("reason = %q, want %q", reason, "semantic")
	}
}

func TestDefaultConfig_RetriesEmptyAndTruncatedResponses(t *testing.T) {
	defaults := config.DefaultConfig().Agents.Defaults
	if !defaults.LLMRetryOnEmptyContent {
		t.Error("llm_retry_on_empty_content should default to true")
	}
	if len(defaults.LLMRetryOnFinishReasons) != 1 || defaults.LLMRetryOnFinishReasons[0] != "length" {
		t.Errorf("llm_retry_on_finish_reasons = %v, want [length]", defaults.LLMRetryOnFinishReasons)
	}
}

// sequenceLLMProvider replays canned responses and counts calls.
type sequenceLLMProvider struct {
	responses []providers.LLMResponse
	mu        sync.Mutex
	calls     int
}

func (p *sequenceLLMProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	opts map[string]any,
) (*providers.LLMResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	index := min(p.calls, len(p.responses)-1)
	p.calls++
	resp := p.responses[index]
	return &resp, nil
}

func (p *sequenceLLMProvider) GetDefaultModel() string { return "sequence-model" }

func (p *sequenceLLMProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func newSemanticRetryLoop(
	t *testing.T,
	provider providers.LLMProvider,
	retries int,
) (*AgentLoop, *AgentInstance, *turnState, func()) {
	t.Helper()

	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:               t.TempDir(),
				ModelName:               "test-model",
				MaxTokens:               4096,
				MaxToolIterations:       10,
				MaxLLMRetries:           retries,
				LLMRetryBackoffSecs:     1,
				LLMRetryOnEmptyContent:  true,
				LLMRetryOnFinishReasons: []string{"length"},
			},
		},
	}

	msgBus := bus.NewMessageBus()
	al := NewAgentLoop(cfg, msgBus, provider)
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		al.Close()
		t.Fatal("expected default agent")
	}

	ts := newTurnState(agent, makeTestProcessOpts("test-session"), turnEventScope{
		turnID:  "turn-1",
		context: newTurnContext(nil, nil, nil),
	})
	return al, agent, ts, al.Close
}

func newSemanticRetryPipeline(
	t *testing.T,
	provider providers.LLMProvider,
	retries int,
) (*Pipeline, *turnState, func()) {
	t.Helper()

	al, _, ts, cleanup := newSemanticRetryLoop(t, provider, retries)
	return NewPipeline(al), ts, cleanup
}

func runSemanticRetryTurn(t *testing.T, provider providers.LLMProvider, retries int) (*turnExecution, error) {
	t.Helper()

	pipeline, ts, cleanup := newSemanticRetryPipeline(t, provider, retries)
	defer cleanup()

	exec, err := pipeline.SetupTurn(context.Background(), ts)
	if err != nil {
		t.Fatalf("SetupTurn failed: %v", err)
	}
	_, err = pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 1)
	return exec, err
}

func TestPipeline_CallLLM_RetriesEmptyContent(t *testing.T) {
	provider := &sequenceLLMProvider{responses: []providers.LLMResponse{
		{FinishReason: "stop"},
		{Content: "recovered answer", FinishReason: "stop"},
	}}

	exec, err := runSemanticRetryTurn(t, provider, 1)
	if err != nil {
		t.Fatalf("expected recovery, got error: %v", err)
	}
	if got := provider.callCount(); got != 2 {
		t.Fatalf("callCount = %d, want 2", got)
	}
	if exec.finalContent != "recovered answer" {
		t.Fatalf("finalContent = %q, want recovered answer", exec.finalContent)
	}
}

func TestPipeline_CallLLM_RetriesTruncatedFinishReason(t *testing.T) {
	provider := &sequenceLLMProvider{responses: []providers.LLMResponse{
		{Content: "partial", FinishReason: "length"},
		{Content: "complete answer", FinishReason: "stop"},
	}}

	exec, err := runSemanticRetryTurn(t, provider, 1)
	if err != nil {
		t.Fatalf("expected recovery, got error: %v", err)
	}
	if got := provider.callCount(); got != 2 {
		t.Fatalf("callCount = %d, want 2", got)
	}
	if exec.finalContent != "complete answer" {
		t.Fatalf("finalContent = %q, want complete answer", exec.finalContent)
	}
}

func TestPipeline_CallLLM_KeepsEmptyResponseAfterRetryBudget(t *testing.T) {
	provider := &sequenceLLMProvider{responses: []providers.LLMResponse{
		{FinishReason: "stop"},
	}}

	exec, err := runSemanticRetryTurn(t, provider, 2)
	if err != nil {
		t.Fatalf("exhausted retries should not fail the turn, got %v", err)
	}
	if got := provider.callCount(); got != 3 {
		t.Fatalf("callCount = %d, want 3 (initial attempt + 2 retries)", got)
	}
	if exec.finalContent != "" {
		t.Fatalf("finalContent = %q, want empty", exec.finalContent)
	}
}

func TestPipeline_CallLLM_DoesNotRetryToolCallResponse(t *testing.T) {
	provider := &sequenceLLMProvider{responses: []providers.LLMResponse{
		{
			FinishReason: "tool_calls",
			ToolCalls: []providers.ToolCall{{
				ID:   "call-1",
				Name: "read_file",
			}},
		},
		{Content: "should not be reached", FinishReason: "stop"},
	}}

	_, err := runSemanticRetryTurn(t, provider, 2)
	if err != nil {
		t.Fatalf("tool call response should be accepted, got %v", err)
	}
	if got := provider.callCount(); got != 1 {
		t.Fatalf("callCount = %d, want 1", got)
	}
}

func TestPipeline_CallLLM_EmptyPrimaryAdvancesFallbackChain(t *testing.T) {
	primary := &sequenceLLMProvider{responses: []providers.LLMResponse{
		{FinishReason: "stop"},
	}}
	backup := &sequenceLLMProvider{responses: []providers.LLMResponse{
		{Content: "backup answer", FinishReason: "stop"},
	}}

	al, agent, ts, cleanup := newSemanticRetryLoop(t, primary, 2)
	defer cleanup()

	primaryCandidate := providers.FallbackCandidate{
		Provider: "test", Model: "primary-model", DisplayName: "primary-model",
	}
	backupCandidate := providers.FallbackCandidate{
		Provider: "test", Model: "backup-model", DisplayName: "backup-model",
	}
	agent.Model = "primary-model"
	agent.Candidates = []providers.FallbackCandidate{primaryCandidate, backupCandidate}
	agent.CandidateProviders = map[string]providers.LLMProvider{
		candidateProviderKey(primaryCandidate): primary,
		candidateProviderKey(backupCandidate):  backup,
	}

	pipeline := NewPipeline(al)
	exec, err := pipeline.SetupTurn(context.Background(), ts)
	if err != nil {
		t.Fatalf("SetupTurn failed: %v", err)
	}
	if _, err := pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 1); err != nil {
		t.Fatalf("CallLLM failed: %v", err)
	}

	if got := primary.callCount(); got != 1 {
		t.Fatalf("primary calls = %d, want 1", got)
	}
	if got := backup.callCount(); got != 1 {
		t.Fatalf("backup calls = %d, want 1 (chain must advance on an unusable response)", got)
	}
	if exec.finalContent != "backup answer" {
		t.Fatalf("finalContent = %q, want backup answer", exec.finalContent)
	}
}

func TestPipeline_CallLLM_EmitsSemanticRetryEvent(t *testing.T) {
	provider := &sequenceLLMProvider{responses: []providers.LLMResponse{
		{FinishReason: "stop"},
		{Content: "recovered answer", FinishReason: "stop"},
	}}

	al, _, ts, cleanup := newSemanticRetryLoop(t, provider, 1)
	defer cleanup()

	events, closeEvents := subscribeRuntimeEventsForTest(
		t, al, 16, runtimeevents.KindAgentLLMRetry,
	)
	defer closeEvents()

	pipeline := NewPipeline(al)
	exec, err := pipeline.SetupTurn(context.Background(), ts)
	if err != nil {
		t.Fatalf("SetupTurn failed: %v", err)
	}
	if _, err := pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 1); err != nil {
		t.Fatalf("CallLLM failed: %v", err)
	}

	evt := waitForRuntimeEvent(t, events, 5*time.Second, func(e runtimeevents.Event) bool {
		return e.Kind == runtimeevents.KindAgentLLMRetry
	})
	payload, ok := evt.Payload.(LLMRetryPayload)
	if !ok {
		t.Fatalf("expected LLMRetryPayload, got %T", evt.Payload)
	}
	if payload.Reason != "semantic" {
		t.Fatalf("retry reason = %q, want semantic", payload.Reason)
	}
}

func TestPipeline_CallLLM_KeepsPartialTruncatedResponseAfterBudget(t *testing.T) {
	provider := &sequenceLLMProvider{responses: []providers.LLMResponse{
		{Content: "partial answer", FinishReason: "length"},
	}}

	exec, err := runSemanticRetryTurn(t, provider, 1)
	if err != nil {
		t.Fatalf("exhausted retries should not fail the turn, got %v", err)
	}
	if got := provider.callCount(); got != 2 {
		t.Fatalf("callCount = %d, want 2", got)
	}
	// The token-limit fallback from the upstream only speaks for empty
	// content, so partial truncated text is returned as-is.
	if exec.finalContent != "partial answer" {
		t.Fatalf("finalContent = %q, want partial answer", exec.finalContent)
	}
}

func TestStreamPublishedVisible(t *testing.T) {
	tests := []struct {
		name string
		exec *turnExecution
		want bool
	}{
		{name: "no streaming publisher", exec: &turnExecution{}},
		{
			name: "nothing published",
			exec: &turnExecution{streamingPublisher: &streamingChunkPublisher{}},
		},
		{
			name: "content published",
			exec: &turnExecution{streamingPublisher: &streamingChunkPublisher{published: true}},
			want: true,
		},
		{
			name: "reasoning published",
			exec: &turnExecution{streamingPublisher: &streamingChunkPublisher{reasoningPublished: true}},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := streamPublishedVisible(tc.exec); got != tc.want {
				t.Fatalf("streamPublishedVisible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPipeline_CallLLM_KeepsPartialTextWhenEveryCandidateIsUnusable(t *testing.T) {
	tests := []struct {
		name            string
		primaryResponse providers.LLMResponse
		backupResponse  providers.LLMResponse
	}{
		{
			name:            "partial primary, empty backup",
			primaryResponse: providers.LLMResponse{Content: "partial answer", FinishReason: "length"},
			backupResponse:  providers.LLMResponse{FinishReason: "stop"},
		},
		{
			name:            "empty primary, partial backup",
			primaryResponse: providers.LLMResponse{FinishReason: "stop"},
			backupResponse:  providers.LLMResponse{Content: "partial answer", FinishReason: "length"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			primary := &sequenceLLMProvider{responses: []providers.LLMResponse{tc.primaryResponse}}
			backup := &sequenceLLMProvider{responses: []providers.LLMResponse{tc.backupResponse}}

			al, agent, ts, cleanup := newSemanticRetryLoop(t, primary, 1)
			defer cleanup()

			primaryCandidate := providers.FallbackCandidate{
				Provider: "test", Model: "primary-model", DisplayName: "primary-model",
			}
			backupCandidate := providers.FallbackCandidate{
				Provider: "test", Model: "backup-model", DisplayName: "backup-model",
			}
			agent.Model = "primary-model"
			agent.Candidates = []providers.FallbackCandidate{primaryCandidate, backupCandidate}
			agent.CandidateProviders = map[string]providers.LLMProvider{
				candidateProviderKey(primaryCandidate): primary,
				candidateProviderKey(backupCandidate):  backup,
			}

			pipeline := NewPipeline(al)
			exec, err := pipeline.SetupTurn(context.Background(), ts)
			if err != nil {
				t.Fatalf("SetupTurn failed: %v", err)
			}
			if _, err := pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 1); err != nil {
				t.Fatalf("CallLLM failed: %v", err)
			}

			if exec.finalContent != "partial answer" {
				t.Fatalf("finalContent = %q, want the partial answer", exec.finalContent)
			}
			if got := ts.GetLastFinishReason(); got != "length" {
				t.Fatalf("lastFinishReason = %q, want length", got)
			}
			// One initial attempt plus one retry, each running both candidates.
			if got := primary.callCount(); got != 2 {
				t.Fatalf("primary calls = %d, want 2", got)
			}
			if got := backup.callCount(); got != 2 {
				t.Fatalf("backup calls = %d, want 2", got)
			}
		})
	}
}

// transientFailProvider fails the first failures calls with reason, then
// returns content. It counts calls so retry ordering can be asserted.
type transientFailProvider struct {
	mu       sync.Mutex
	failures int
	calls    int
	content  string
	reason   string
}

func (p *transientFailProvider) Chat(
	context.Context,
	[]providers.Message,
	[]providers.ToolDefinition,
	string,
	map[string]any,
) (*providers.LLMResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.calls++
	if p.calls <= p.failures {
		reason := p.reason
		if reason == "" {
			reason = "status: 429 - rate limit exceeded"
		}
		return nil, errors.New(reason)
	}
	return &providers.LLMResponse{Content: p.content, FinishReason: "stop"}, nil
}

func (p *transientFailProvider) GetDefaultModel() string { return "transient-fail-model" }

func (p *transientFailProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func newFallbackRetryPipeline(
	t *testing.T,
	primary, backup providers.LLMProvider,
	retries int,
) (*Pipeline, *turnState, *turnExecution, func()) {
	t.Helper()

	al, agent, ts, cleanup := newSemanticRetryLoop(t, primary, retries)
	primaryCandidate := providers.FallbackCandidate{
		Provider: "test", Model: "primary-model", DisplayName: "primary-model",
	}
	backupCandidate := providers.FallbackCandidate{
		Provider: "test", Model: "backup-model", DisplayName: "backup-model",
	}
	agent.Model = "primary-model"
	agent.Candidates = []providers.FallbackCandidate{primaryCandidate, backupCandidate}
	agent.CandidateProviders = map[string]providers.LLMProvider{
		candidateProviderKey(primaryCandidate): primary,
		candidateProviderKey(backupCandidate):  backup,
	}

	pipeline := NewPipeline(al)
	exec, err := pipeline.SetupTurn(context.Background(), ts)
	if err != nil {
		cleanup()
		t.Fatalf("SetupTurn failed: %v", err)
	}
	return pipeline, ts, exec, cleanup
}

func TestPipeline_CallLLM_RetriesTransientPrimaryBeforeFallback(t *testing.T) {
	primary := &transientFailProvider{failures: 1, content: "primary recovered"}
	backup := &sequenceLLMProvider{responses: []providers.LLMResponse{
		{Content: "backup answer", FinishReason: "stop"},
	}}

	pipeline, ts, exec, cleanup := newFallbackRetryPipeline(t, primary, backup, 1)
	defer cleanup()

	if _, err := pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 1); err != nil {
		t.Fatalf("CallLLM failed: %v", err)
	}

	if got := primary.callCount(); got != 2 {
		t.Fatalf("primary calls = %d, want 2 (initial attempt + retry)", got)
	}
	if got := backup.callCount(); got != 0 {
		t.Fatalf("backup calls = %d, want 0 (retry must recover before failover)", got)
	}
	if exec.finalContent != "primary recovered" {
		t.Fatalf("finalContent = %q, want primary recovered", exec.finalContent)
	}
}

func TestPipeline_CallLLM_FallsBackAfterPrimaryRetriesExhausted(t *testing.T) {
	primary := &transientFailProvider{failures: 2, content: "should not be reached"}
	backup := &sequenceLLMProvider{responses: []providers.LLMResponse{
		{Content: "backup answer", FinishReason: "stop"},
	}}

	pipeline, ts, exec, cleanup := newFallbackRetryPipeline(t, primary, backup, 1)
	defer cleanup()

	if _, err := pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 1); err != nil {
		t.Fatalf("CallLLM failed: %v", err)
	}

	if got := primary.callCount(); got != 2 {
		t.Fatalf("primary calls = %d, want 2 (initial attempt + retry)", got)
	}
	if got := backup.callCount(); got != 1 {
		t.Fatalf("backup calls = %d, want 1 (chain must advance after retries)", got)
	}
	if exec.finalContent != "backup answer" {
		t.Fatalf("finalContent = %q, want backup answer", exec.finalContent)
	}

	// The exhausted primary is in cooldown: the next call skips it and goes
	// straight to the fallback.
	if _, err := pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 2); err != nil {
		t.Fatalf("second CallLLM failed: %v", err)
	}
	if got := primary.callCount(); got != 2 {
		t.Fatalf("primary calls after cooldown = %d, want 2 (skipped)", got)
	}
	if got := backup.callCount(); got != 2 {
		t.Fatalf("backup calls after cooldown = %d, want 2", got)
	}
}

func TestPipeline_CallLLM_DoesNotRetryNonTransientFailure(t *testing.T) {
	primary := &transientFailProvider{
		failures: 10,
		reason:   "status: 401 - unauthorized",
	}
	backup := &sequenceLLMProvider{responses: []providers.LLMResponse{
		{Content: "backup answer", FinishReason: "stop"},
	}}

	pipeline, ts, exec, cleanup := newFallbackRetryPipeline(t, primary, backup, 2)
	defer cleanup()

	if _, err := pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 1); err != nil {
		t.Fatalf("CallLLM failed: %v", err)
	}

	if got := primary.callCount(); got != 1 {
		t.Fatalf("primary calls = %d, want 1 (auth failures must fail over immediately)", got)
	}
	if got := backup.callCount(); got != 1 {
		t.Fatalf("backup calls = %d, want 1", got)
	}
	if exec.finalContent != "backup answer" {
		t.Fatalf("finalContent = %q, want backup answer", exec.finalContent)
	}
}
