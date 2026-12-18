package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// sleepyBudgetTool outlasts the run-budget warning point of the test below.
type sleepyBudgetTool struct{ toolLimitTestTool }

func (sleepyBudgetTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	time.Sleep(150 * time.Millisecond)
	return toolshared.SilentResult("slow result")
}

func runBudgetCfg(t *testing.T, seconds int) *config.Config {
	return &config.Config{Agents: config.AgentsConfig{Defaults: config.AgentDefaults{
		Workspace:                 t.TempDir(),
		ModelName:                 "test-model",
		MaxTokens:                 4096,
		MaxToolIterations:         10,
		RunBudgetSeconds:          seconds,
		RunBudgetWarningThreshold: 0.1, // 100ms of a 1s budget
	}}}
}

func TestAgentLoop_RunBudgetNoticeRidesOnToolResultOnce(t *testing.T) {
	for _, tt := range []struct {
		name    string
		seconds int
		want    int // notices seen by the last LLM call
	}{
		{"enabled", 1, 1},
		{"disabled", 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			provider := &budgetNoticeProvider{toolCalls: 3}
			al := NewAgentLoop(runBudgetCfg(t, tt.seconds), bus.NewMessageBus(), provider)
			al.RegisterTool(&sleepyBudgetTool{})
			if _, err := al.ProcessDirectWithChannel(context.Background(), "hi", "rb", "test", "chat1"); err != nil {
				t.Fatalf("ProcessDirectWithChannel: %v", err)
			}
			count := func(msgs []providers.Message) (n int) {
				for _, m := range msgs {
					if strings.Contains(m.Content, runBudgetNotice) {
						if m.Role != "tool" {
							t.Fatalf("notice in a %q message, want only a tool result", m.Role)
						}
						n++
					}
				}
				return n
			}
			if got := count(provider.msgs[0]); got != 0 {
				t.Fatalf("first call saw %d notices, want 0", got)
			}
			// Latch: the notice stays in history but is never added again.
			if got := count(provider.msgs[len(provider.msgs)-1]); got != tt.want {
				t.Fatalf("last call saw %d notices, want %d", got, tt.want)
			}
			if tt.want > 0 && provider.toolDefs[1] == 0 {
				t.Fatal("tools must stay available after the notice")
			}
		})
	}
}

func TestPruneIgnoresRunBudgetNoticeLength(t *testing.T) {
	short := strings.Repeat("v", 60)
	both := short + "\n\n" + fmt.Sprintf(iterationBudgetWarningTemplate, 3, 6) + "\n\n" + runBudgetNotice
	rev := short + "\n\n" + runBudgetNotice + "\n\n" + fmt.Sprintf(iterationBudgetWarningTemplate, 3, 6)
	history := []providers.Message{
		{Role: "tool", Content: short + "\n\n" + runBudgetNotice},
		{Role: "tool", Content: both},
		{Role: "tool", Content: rev},
	}
	if pruneToolResultsInRange(history, 0, len(history), "") {
		t.Fatalf("short results carrying notices were pruned: %+v", history)
	}
}

func TestRunBudgetDurations(t *testing.T) {
	for _, tt := range []struct {
		secs          int
		threshold     float64
		budget, after time.Duration
	}{
		{0, 0.8, 0, 0},
		{-5, 0.8, 0, 0},
		{900, 0.8, 900 * time.Second, 720 * time.Second}, // the 12-minute mark of a 15-minute run
		{900, 0, 900 * time.Second, 720 * time.Second},   // unset -> default
		{900, 1.5, 900 * time.Second, 720 * time.Second},
		{1800, 0.5, 1800 * time.Second, 900 * time.Second},
	} {
		b, a := runBudgetDurations(tt.secs, tt.threshold)
		if b != tt.budget || a != tt.after {
			t.Errorf(
				"runBudgetDurations(%d, %v) = %v, %v; want %v, %v",
				tt.secs,
				tt.threshold,
				b,
				a,
				tt.budget,
				tt.after,
			)
		}
	}
}

func TestImplicitCallTimeout(t *testing.T) {
	ts := func(budget, elapsed time.Duration) *turnState {
		return &turnState{agent: &AgentInstance{RunBudget: budget}, startedAt: time.Now().Add(-elapsed)}
	}
	near := func(got, want time.Duration) bool { return got > want-time.Second && got <= want }

	if got := ts(0, 0).implicitCallTimeout(nil); got != 0 {
		t.Errorf("no budget: %v, want 0", got)
	}
	if got := ts(900*time.Second, 100*time.Second).implicitCallTimeout(nil); !near(got, 800*time.Second) {
		t.Errorf("time left: %v, want ~800s", got)
	}
	if got := ts(900*time.Second, 890*time.Second).implicitCallTimeout(nil); got != runBudgetMinCall {
		t.Errorf("nearly spent: %v, want floor %v", got, runBudgetMinCall)
	}
	if got := ts(900*time.Second, 2000*time.Second).implicitCallTimeout(nil); got != runBudgetMinCall {
		t.Errorf("spent: %v, want floor %v", got, runBudgetMinCall)
	}
	if got := ts(900*time.Second, 0).implicitCallTimeout(&config.ModelConfig{RequestTimeout: 300}); got != 0 {
		t.Errorf("explicit request_timeout: %v, want untouched (0)", got)
	}
	sub := ts(900*time.Second, 0)
	sub.parentTurnState = &turnState{}
	if got := sub.implicitCallTimeout(nil); got != 0 {
		t.Errorf("sub-turn: %v, want 0", got)
	}
}

func shortenRunBudget(t *testing.T, al *AgentLoop, budget time.Duration) {
	t.Helper()
	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("default agent is nil")
	}
	agent.RunBudget = budget
	agent.RunBudgetWarnAfter = budget / 2
}

type budgetHangTool struct {
	toolLimitTestTool
	calls    atomic.Int32
	started  chan struct{}
	canceled chan error
}

func (t *budgetHangTool) Execute(ctx context.Context, _ map[string]any) *toolshared.ToolResult {
	if t.calls.Add(1) == 1 {
		close(t.started)
	}
	<-ctx.Done()
	t.canceled <- ctx.Err()
	return toolshared.ErrorResult("tool canceled: " + ctx.Err().Error()).WithError(ctx.Err())
}

type budgetTwoCallProvider struct {
	calls atomic.Int32
}

func (p *budgetTwoCallProvider) Chat(
	_ context.Context,
	_ []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.calls.Add(1)
	return &providers.LLMResponse{ToolCalls: []providers.ToolCall{
		{
			ID:        "call_1",
			Type:      "function",
			Name:      "tool_limit_test_tool",
			Arguments: map[string]any{"value": "first"},
		},
		{
			ID:        "call_2",
			Type:      "function",
			Name:      "tool_limit_test_tool",
			Arguments: map[string]any{"value": "second"},
		},
	}}, nil
}

func (p *budgetTwoCallProvider) GetDefaultModel() string { return "budget-two-call-model" }

func TestAgentLoop_RunBudgetCancelsInFlightToolAndSkipsRemaining(t *testing.T) {
	provider := &budgetTwoCallProvider{}
	al := NewAgentLoop(runBudgetCfg(t, 1), bus.NewMessageBus(), provider)
	shortenRunBudget(t, al, 150*time.Millisecond)
	tool := &budgetHangTool{
		started:  make(chan struct{}),
		canceled: make(chan error, 2),
	}
	al.RegisterTool(tool)

	start := time.Now()
	response, err := al.ProcessDirectWithChannel(context.Background(), "hi", "rb-cancel", "test", "chat1")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ProcessDirectWithChannel error: %v", err)
	}
	if response != runBudgetExceededResponse {
		t.Fatalf("response = %q, want budget-exhausted response", response)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("turn took %v, want the 150ms budget to cancel it promptly", elapsed)
	}
	select {
	case <-tool.started:
	default:
		t.Fatal("hanging tool never started")
	}
	select {
	case ctxErr := <-tool.canceled:
		if !errors.Is(ctxErr, context.Canceled) {
			t.Fatalf("tool context error = %v, want context.Canceled", ctxErr)
		}
	default:
		t.Fatal("hanging tool did not observe context cancellation")
	}
	if got := tool.calls.Load(); got != 1 {
		t.Fatalf("tool calls = %d, want 1 (queued call must be skipped after budget)", got)
	}
	if got := provider.calls.Load(); got != 1 {
		t.Fatalf("LLM calls = %d, want 1 (no iteration after budget)", got)
	}
}

type budgetHangProvider struct {
	calls    atomic.Int32
	started  chan struct{}
	canceled chan error
}

func (p *budgetHangProvider) Chat(
	ctx context.Context,
	_ []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	if p.calls.Add(1) == 1 {
		close(p.started)
	}
	<-ctx.Done()
	p.canceled <- ctx.Err()
	return nil, ctx.Err()
}

func (p *budgetHangProvider) GetDefaultModel() string { return "budget-hang-model" }

func TestAgentLoop_RunBudgetCancelsHungModelCall(t *testing.T) {
	provider := &budgetHangProvider{
		started:  make(chan struct{}),
		canceled: make(chan error, 1),
	}
	al := NewAgentLoop(runBudgetCfg(t, 1), bus.NewMessageBus(), provider)
	shortenRunBudget(t, al, 150*time.Millisecond)

	start := time.Now()
	response, err := al.ProcessDirectWithChannel(context.Background(), "hi", "rb-hang-llm", "test", "chat1")
	if err != nil {
		t.Fatalf("ProcessDirectWithChannel error: %v", err)
	}
	if response != runBudgetExceededResponse {
		t.Fatalf("response = %q, want budget-exhausted response", response)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("turn took %v, want the 150ms budget to cancel the hung model call", elapsed)
	}
	select {
	case <-provider.started:
	default:
		t.Fatal("model call never started")
	}
	select {
	case ctxErr := <-provider.canceled:
		if !errors.Is(ctxErr, context.Canceled) {
			t.Fatalf("provider context error = %v, want context.Canceled", ctxErr)
		}
	case <-time.After(time.Second):
		t.Fatal("provider did not observe context cancellation")
	}
	if got := provider.calls.Load(); got != 1 {
		t.Fatalf("LLM calls = %d, want 1", got)
	}
}
