package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// TestCallLLM_BudgetsFollowTheModelThatAnswered pins that the turn's context
// budgets track the candidate that served the last request in both directions:
// a failover to a small fallback shrinks them, and the primary answering again
// restores them instead of leaving the turn pinned to the fallback's window.
func TestCallLLM_BudgetsFollowTheModelThatAnswered(t *testing.T) {
	workspace := t.TempDir()

	var primaryCalls atomic.Int32
	primaryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if primaryCalls.Add(1) <= 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{"message": "rate limit exceeded", "type": "rate_limit_error"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message":       map[string]any{"content": "primary reply"},
				"finish_reason": "stop",
			}},
		})
	}))
	defer primaryServer.Close()

	fallbackCalls := 0
	fallbackServer := newStrictChatCompletionTestServer(
		t, "fallback", "gemma-3-27b-it", "fallback reply", &fallbackCalls,
	)
	defer fallbackServer.Close()

	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:           workspace,
				ModelName:           "mistral-primary",
				ModelFallbacks:      []string{"gemma-fallback"},
				MaxTokens:           4096,
				MaxToolIterations:   3,
				MaxLLMRetries:       1,
				LLMRetryBackoffSecs: 1,
			},
		},
		ModelList: []*config.ModelConfig{
			{
				ModelName:     "mistral-primary",
				Model:         "openrouter/mistralai/mistral-small-3.1",
				APIBase:       primaryServer.URL,
				APIKeys:       config.SimpleSecureStrings("primary-key"),
				Workspace:     workspace,
				ContextWindow: 200_000,
			},
			{
				ModelName:     "gemma-fallback",
				Model:         "openrouter/gemma-3-27b-it",
				APIBase:       fallbackServer.URL,
				APIKeys:       config.SimpleSecureStrings("fallback-key"),
				Workspace:     workspace,
				ContextWindow: 32_000,
			},
		},
	}
	provider, _, err := providers.CreateProvider(cfg)
	if err != nil {
		t.Fatalf("CreateProvider() error = %v", err)
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("no default agent")
	}

	pipeline := NewPipeline(al)
	ts := newTurnState(agent, makeTestProcessOpts("budget-follow"), turnEventScope{
		turnID:  "turn-budget-follow",
		context: newTurnContext(nil, nil, nil),
	})
	exec, err := pipeline.SetupTurn(context.Background(), ts)
	if err != nil {
		t.Fatalf("SetupTurn failed: %v", err)
	}
	if exec.contextWindow != 200_000 {
		t.Fatalf("initial window = %d, want the primary's 200000", exec.contextWindow)
	}

	if _, err := pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 1); err != nil {
		t.Fatalf("first CallLLM failed: %v", err)
	}
	if fallbackCalls != 1 {
		t.Fatalf("fallback calls = %d, want 1", fallbackCalls)
	}
	if exec.contextWindow != 32_000 {
		t.Fatalf("window after failover = %d, want the fallback's 32000", exec.contextWindow)
	}
	shrunkBudget := exec.toolTurnBudgetRunes

	// The 429 put the primary in cooldown; a fresh chain stands in for the
	// cooldown having elapsed.
	pipeline.Fallback = providers.NewFallbackChain(providers.NewCooldownTracker(), nil)
	if _, err := pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 2); err != nil {
		t.Fatalf("second CallLLM failed: %v", err)
	}
	if exec.contextWindow != 200_000 {
		t.Fatalf("window after the primary answered again = %d, want 200000", exec.contextWindow)
	}
	if exec.toolTurnBudgetRunes <= shrunkBudget {
		t.Fatalf("turn budget = %d, want it restored above the fallback's %d",
			exec.toolTurnBudgetRunes, shrunkBudget)
	}
}

// TestFinalizeCompactsToTheAgentWindowNotTheActiveModel pins that the post-turn
// compaction, which reshapes the shared session, does not shrink it to the
// window of a light or fallback model that answered this turn.
func TestFinalizeCompactsToTheAgentWindowNotTheActiveModel(t *testing.T) {
	al, agent, cleanup := newTurnCoordTestLoop(t, &issue3445FinalProvider{content: "done"})
	defer cleanup()
	agent.ContextWindow = 200_000
	cm := &recordingContextManager{}
	al.contextManager = cm

	opts := makeTestProcessOpts("finalize-window")
	opts.EnableSummary = true
	ts := newTurnState(agent, opts, turnEventScope{
		turnID:  "turn-finalize-window",
		context: newTurnContext(nil, nil, nil),
	})
	exec := newTurnExecution(agent, opts, nil, "", nil)
	exec.contextWindow, exec.maxTokens = 32_000, 4096

	pipeline := NewPipeline(al)
	if _, err := pipeline.Finalize(
		context.Background(), context.Background(), ts, exec, TurnEndStatusCompleted, "done",
	); err != nil {
		t.Fatalf("Finalize failed: %v", err)
	}

	if cm.lastRequest == nil {
		t.Fatal("expected a post-turn compaction request")
	}
	if got, want := cm.lastRequest.Budget, usableContextTokens(agent); got != want {
		t.Fatalf("post-turn budget = %d, want the agent's %d", got, want)
	}
	if cm.lastRequest.Protection != nil {
		t.Fatalf("post-turn protection = %+v, want the agent's own policy", cm.lastRequest.Protection)
	}
}

// TestWebFetchBudgetIsNotPinnedToThePrimaryModel pins that web_fetch is built
// with the configured ceiling, not the primary model's budget: the model serving
// the turn lowers it per call through the context, so a turn on a larger model
// than the primary gets a larger page again.
func TestWebFetchBudgetIsNotPinnedToThePrimaryModel(t *testing.T) {
	page := strings.Repeat("0123456789 ", 3000) // 33,000 chars
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(page))
	}))
	defer server.Close()

	workspace := t.TempDir()
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace: workspace,
				ModelName: "small-primary",
				MaxTokens: 1024,
			},
		},
		ModelList: []*config.ModelConfig{{
			ModelName:     "small-primary",
			Model:         "openrouter/small",
			APIBase:       server.URL,
			APIKeys:       config.SimpleSecureStrings("k"),
			Workspace:     workspace,
			ContextWindow: 8192, // 4 KiB per-result budget
		}},
	}
	cfg.Tools.Web.Enabled = true
	cfg.Tools.WebFetch.Enabled = true
	cfg.Tools.Web.PrivateHostWhitelist = config.FlexibleStringSlice{"127.0.0.0/8"}
	provider, _, err := providers.CreateProvider(cfg)
	if err != nil {
		t.Fatalf("CreateProvider() error = %v", err)
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("no default agent")
	}
	if agent.MaxInlineResultRunes != 4096 {
		t.Fatalf("primary budget = %d, want 4096", agent.MaxInlineResultRunes)
	}

	// The turn escalated to a 200k model: its per-result budget is 64 KiB.
	ctx := toolshared.WithToolResultBudget(context.Background(), 64*1024)
	result := agent.Tools.ExecuteWithContext(ctx, "web_fetch", map[string]any{"url": server.URL}, "", "", nil)
	if result.IsError {
		t.Fatalf("web_fetch failed: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "Truncated: false") {
		t.Fatalf("a 33k page on a 64 KiB budget was truncated at the primary's size:\n%.300s", result.ForLLM)
	}
}
