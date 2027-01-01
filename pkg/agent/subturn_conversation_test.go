package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestGetSubagentConversationReadsActiveTurnHistory(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	store := newEphemeralSession()
	if err := store.AddMessage(context.Background(), "subturn-1", "user", "inspect the logs"); err != nil {
		t.Fatal(err)
	}
	if err := store.AddMessage(context.Background(), "subturn-1", "assistant", "checked"); err != nil {
		t.Fatal(err)
	}
	al.activeTurnStates.Store("subturn-1", &turnState{
		turnID:               "subturn-1",
		childID:              "subturn-1",
		label:                "Logs",
		goal:                 "inspect the logs",
		agentID:              "main",
		sessionKey:           "subturn-1",
		chatID:               "pico:session-1",
		depth:                1,
		startedAt:            time.Now().Add(-time.Minute),
		session:              store,
		userMessage:          "Goal:\ninspect the logs",
		initialHistoryLength: 0,
	})
	t.Cleanup(func() { al.activeTurnStates.Delete("subturn-1") })

	info, ok := al.GetSubagentConversation("subturn-1", "pico:session-1")
	if !ok {
		t.Fatal("GetSubagentConversation() = not found, want active subagent")
	}
	if info.Status != "running" || info.Label != "Logs" || info.Goal != "inspect the logs" ||
		info.AgentID != "main" || info.ChatID != "pico:session-1" {
		t.Fatalf("conversation metadata = %+v", info)
	}
	if len(info.Messages) != 2 ||
		info.Messages[0].Role != "user" || info.Messages[0].Content != "inspect the logs" ||
		info.Messages[1].Role != "assistant" || info.Messages[1].Content != "checked" {
		t.Fatalf("conversation messages = %+v", info.Messages)
	}

	if _, found := al.GetSubagentConversation("subturn-1", "pico:other"); found {
		t.Fatal("conversation leaked across chat scopes")
	}
	if _, found := al.GetSubagentConversation("subturn-missing", ""); found {
		t.Fatal("missing subagent unexpectedly found")
	}
}

func TestGetSubagentConversationReadsActiveLiveTranscript(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	live := &turnState{
		turnID:      "subturn-live",
		childID:     "subturn-live",
		label:       "Live",
		goal:        "watch progress",
		agentID:     "main",
		sessionKey:  "subturn-live",
		chatID:      "pico:session-1",
		depth:       1,
		startedAt:   time.Now().Add(-time.Minute),
		session:     newEphemeralSession(),
		userMessage: "Goal:\nwatch progress",
	}
	live.setLiveTranscript([]providers.Message{
		{Role: "system", Content: "system prompt"},
		{Role: "user", Content: "Goal:\nwatch progress"},
		{Role: "assistant", Content: "working on it"},
	})
	al.activeTurnStates.Store("subturn-live", live)
	t.Cleanup(func() { al.activeTurnStates.Delete("subturn-live") })

	info, ok := al.GetSubagentConversation("subturn-live", "pico:session-1")
	if !ok {
		t.Fatal("GetSubagentConversation() = not found, want live subagent")
	}
	if len(info.Messages) != 2 {
		t.Fatalf("messages = %+v, want non-system live transcript", info.Messages)
	}
	if info.Messages[0].Role != "user" || info.Messages[1].Content != "working on it" {
		t.Fatalf("live transcript = %+v", info.Messages)
	}
}

func TestGetSubagentConversationReadsRecentTurnHistory(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	store := newEphemeralSession()
	if err := store.AddMessage(context.Background(), "subturn-2", "user", "verify the spec"); err != nil {
		t.Fatal(err)
	}
	if err := store.AddMessage(context.Background(), "subturn-2", "assistant", "spec verified"); err != nil {
		t.Fatal(err)
	}
	started := time.Now().Add(-10 * time.Second)
	finished := time.Now().Add(-time.Second)
	al.recentSubTurns.remember("session-1", &recentSubTurn{
		childID:       "subturn-2",
		agentID:       "helper",
		label:         "Spec",
		goal:          "verify the spec",
		model:         "provider/model",
		thinkingLevel: "high",
		totalTokens:   340,
		chatID:        "pico:session-1",
		status:        tools.SubTurnStatusFailed,
		reason:        "timeout",
		depth:         1,
		startedAt:     started,
		finishedAt:    finished,
		duration:      9 * time.Second,
		resultSummary: "partial",
		session:       store,
	})

	info, ok := al.GetSubagentConversation("subturn-2", "pico:session-1")
	if !ok {
		t.Fatal("GetSubagentConversation() = not found, want recent subagent")
	}
	if info.Status != tools.SubTurnStatusFailed || info.Reason != "timeout" ||
		info.ResultSummary != "partial" || info.Model != "provider/model" ||
		info.TotalTokens != 340 || !info.FinishedAt.Equal(finished) ||
		info.Duration != 9*time.Second {
		t.Fatalf("recent conversation metadata = %+v", info)
	}
	if len(info.Messages) != 2 || info.Messages[1].Content != "spec verified" {
		t.Fatalf("recent conversation messages = %+v", info.Messages)
	}

	if _, found := al.GetSubagentConversation("subturn-2", "pico:other"); found {
		t.Fatal("recent conversation leaked across chat scopes")
	}
}

type liveTranscriptProvider struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *liveTranscriptProvider) Chat(
	ctx context.Context,
	_ []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.once.Do(func() { close(p.started) })
	select {
	case <-p.release:
		return &providers.LLMResponse{Content: "done"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *liveTranscriptProvider) GetDefaultModel() string { return "live-model" }

func TestSpawnSubTurnLiveConversationUpdatesWhileRunning(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	provider := &liveTranscriptProvider{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	defaultAgent := al.registry.GetDefaultAgent()
	if defaultAgent == nil {
		t.Fatal("default agent missing")
	}
	defaultAgent.Provider = provider

	parent := newContractParent(t, al)
	type spawnResult struct {
		result *toolshared.ToolResult
		err    error
	}
	done := make(chan spawnResult, 1)
	go func() {
		result, err := spawnSubTurn(context.Background(), al, parent, tools.SubTurnConfig{
			Goal:    "inspect the logs",
			Label:   "Logs",
			ChildID: "subturn-live-run",
			Outcome: &tools.SubTurnOutcome{},
		})
		done <- spawnResult{result: result, err: err}
	}()

	select {
	case <-provider.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subagent provider call")
	}

	info, ok := al.GetSubagentConversation("subturn-live-run", "")
	if !ok {
		t.Fatal("GetSubagentConversation() = not found while subagent is running")
	}
	if info.Status != "running" {
		t.Fatalf("status = %q, want running", info.Status)
	}
	foundGoal := false
	for _, message := range info.Messages {
		if message.Role == "user" && strings.Contains(message.Content, "inspect the logs") {
			foundGoal = true
			break
		}
	}
	if !foundGoal {
		t.Fatalf("live transcript missing delegated goal: %+v", info.Messages)
	}

	close(provider.release)
	select {
	case outcome := <-done:
		if outcome.err != nil {
			t.Fatalf("spawnSubTurn() error = %v", outcome.err)
		}
		if outcome.result == nil || outcome.result.ForLLM != "done" {
			t.Fatalf("spawnSubTurn() result = %+v", outcome.result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subagent completion")
	}

	finished, ok := al.GetSubagentConversation("subturn-live-run", "")
	if !ok {
		t.Fatal("finished subagent conversation not found")
	}
	if finished.Status != tools.SubTurnStatusCompleted {
		t.Fatalf("finished status = %q, want completed", finished.Status)
	}
	foundFinal := false
	for _, message := range finished.Messages {
		if message.Role == "assistant" && message.Content == "done" {
			foundFinal = true
			break
		}
	}
	if !foundFinal {
		t.Fatalf("finished transcript missing final reply: %+v", finished.Messages)
	}
}
