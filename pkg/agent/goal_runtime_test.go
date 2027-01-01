package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/goal"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

type goalTestCall struct {
	judge    bool
	model    string
	userText string
	system   string
}

type goalTestProvider struct {
	mu           sync.Mutex
	agentReplies []string
	judgeReplies []string
	defaultAgent string
	defaultJudge string
	calls        []goalTestCall
	notify       chan goalTestCall
}

func (p *goalTestProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	options map[string]any,
) (*providers.LLMResponse, error) {
	isJudge := len(messages) > 0 && messages[0].Role == "system" &&
		strings.Contains(messages[0].Content, "strict judge for an autonomous agent")
	call := goalTestCall{judge: isJudge, model: model}
	if len(messages) > 0 {
		call.system = messages[0].Content
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			call.userText = messages[i].Content
			break
		}
	}

	p.mu.Lock()
	p.calls = append(p.calls, call)
	var reply string
	if isJudge {
		if len(p.judgeReplies) > 0 {
			reply = p.judgeReplies[0]
			p.judgeReplies = p.judgeReplies[1:]
		} else {
			reply = p.defaultJudge
		}
		if reply == "" {
			reply = `{"verdict":"continue","reason":"more work"}`
		}
	} else {
		if len(p.agentReplies) > 0 {
			reply = p.agentReplies[0]
			p.agentReplies = p.agentReplies[1:]
		} else {
			reply = p.defaultAgent
		}
		if reply == "" {
			reply = "ok"
		}
	}
	ch := p.notify
	p.mu.Unlock()

	if ch != nil {
		select {
		case ch <- call:
		default:
		}
	}
	return &providers.LLMResponse{Content: reply, ToolCalls: []providers.ToolCall{}}, nil
}

func (p *goalTestProvider) GetDefaultModel() string { return "goal-test-model" }

func (p *goalTestProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func newGoalTestConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	cfg.Agents.Defaults.ModelName = "goal-test-model"
	cfg.Agents.Defaults.MaxTokens = 4096
	cfg.Agents.Defaults.MaxToolIterations = 4
	cfg.Agents.Defaults.Goal.MaxTurns = 5
	return cfg
}

func startGoalTestLoop(t *testing.T, cfg *config.Config, provider providers.LLMProvider) (*AgentLoop, *bus.MessageBus) {
	t.Helper()
	msgBus := bus.NewMessageBus()
	al := NewAgentLoop(cfg, msgBus, provider)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- al.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		msgBus.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		al.Close()
	})
	return al, msgBus
}

func waitGoalCall(t *testing.T, ch <-chan goalTestCall, pred func(goalTestCall) bool) goalTestCall {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case c := <-ch:
			if pred(c) {
				return c
			}
		case <-deadline:
			t.Fatal("timeout waiting for provider call")
		}
	}
}

func waitGoalOutbound(t *testing.T, ch <-chan bus.OutboundMessage, substr string) bus.OutboundMessage {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case out := <-ch:
			if strings.Contains(out.Content, substr) {
				return out
			}
		case <-deadline:
			t.Fatalf("timeout waiting for outbound containing %q", substr)
		}
	}
}

func publishGoalInbound(t *testing.T, msgBus *bus.MessageBus, content string) {
	t.Helper()
	msg := bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:  "telegram",
			ChatID:   "chat-goal",
			ChatType: "direct",
			SenderID: "user-1",
			Trusted:  true,
		},
		Content: content,
	}
	if err := msgBus.PublishInbound(context.Background(), msg); err != nil {
		t.Fatalf("PublishInbound(%q) error = %v", content, err)
	}
}

func goalStateForMessage(t *testing.T, al *AgentLoop, content string) (*goal.State, string) {
	t.Helper()
	msg := bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:  "telegram",
			ChatID:   "chat-goal",
			ChatType: "direct",
			SenderID: "user-1",
		},
		Content: content,
	}
	route, agent, err := al.resolveMessageRoute(msg)
	if err != nil {
		t.Fatalf("resolveMessageRoute() error = %v", err)
	}
	alloc := al.allocateRouteSession(route, msg)
	key := canonicalGoalKey(agent, alloc.SessionKey)
	store, _, _ := al.goalStore(agent.Workspace)
	st, err := store.Load(key)
	if err != nil {
		t.Fatalf("goal store Load() error = %v", err)
	}
	return st, key
}

func TestGoalLoopContinuesThenCompletes(t *testing.T) {
	cfg := newGoalTestConfig(t)
	provider := &goalTestProvider{
		agentReplies: []string{"step one", "step two"},
		judgeReplies: []string{
			`{"verdict":"continue","reason":"more work"}`,
			`{"verdict":"done","reason":"finished"}`,
		},
		notify: make(chan goalTestCall, 32),
	}
	al, msgBus := startGoalTestLoop(t, cfg, provider)

	publishGoalInbound(t, msgBus, "/goal fix the tests")

	first := waitGoalCall(t, provider.notify, func(c goalTestCall) bool {
		return !c.judge && c.userText == "fix the tests"
	})
	if first.model == "" {
		t.Fatal("kickoff turn used an empty model")
	}
	ack := waitGoalOutbound(t, msgBus.OutboundChan(), "Goal set")
	if !strings.Contains(ack.Content, "5-turn budget") {
		t.Fatalf("ack = %q, want budget", ack.Content)
	}
	waitGoalOutbound(t, msgBus.OutboundChan(), "step one")

	judge1 := waitGoalCall(t, provider.notify, func(c goalTestCall) bool { return c.judge })
	if !strings.Contains(judge1.userText, "Goal:\nfix the tests") ||
		!strings.Contains(judge1.userText, "step one") {
		t.Fatalf("judge prompt missing goal/response: %q", judge1.userText)
	}

	cont := waitGoalCall(t, provider.notify, func(c goalTestCall) bool {
		return !c.judge && strings.HasPrefix(c.userText, goal.ContinuationPromptMarker) &&
			strings.Contains(c.userText, "Goal: fix the tests")
	})
	if cont.judge {
		t.Fatal("continuation call marked as judge")
	}
	waitGoalOutbound(t, msgBus.OutboundChan(), "step two")

	waitGoalCall(t, provider.notify, func(c goalTestCall) bool { return c.judge })
	waitGoalOutbound(t, msgBus.OutboundChan(), "Goal achieved: finished")

	st, key := goalStateForMessage(t, al, "/goal status")
	if st == nil {
		t.Fatalf("goal state missing for %s", key)
	}
	if st.Status != goal.StatusDone || st.TurnsUsed != 2 {
		t.Fatalf("goal state = %+v, want done with 2 turns", st)
	}

	// The /goal command itself is not stored in conversation history; the
	// kickoff prompt and the continuation are normal user messages.
	agent := al.GetRegistry().GetDefaultAgent()
	history, err := agent.Sessions.GetHistory(context.Background(), key)
	if err != nil {
		t.Fatalf("GetHistory() error = %v", err)
	}
	sawKickoff, sawContinuation, sawCommand := false, false, false
	for _, m := range history {
		if m.Role != "user" {
			continue
		}
		if m.Content == "fix the tests" {
			sawKickoff = true
		}
		if strings.HasPrefix(m.Content, goal.ContinuationPromptMarker) {
			sawContinuation = true
		}
		if strings.Contains(m.Content, "/goal fix the tests") {
			sawCommand = true
		}
	}
	if !sawKickoff || !sawContinuation || sawCommand {
		t.Fatalf("history kickoff=%v continuation=%v command=%v", sawKickoff, sawContinuation, sawCommand)
	}
}

func TestGoalDisabledInConfig(t *testing.T) {
	cfg := newGoalTestConfig(t)
	disabled := false
	cfg.Agents.Defaults.Goal.Enabled = &disabled
	provider := &goalTestProvider{}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	defer al.Close()

	reply, err := al.ProcessDirectWithChannel(
		context.Background(),
		"/goal fix it",
		"agent:main:test:chat",
		"cli",
		"direct",
	)
	if err != nil {
		t.Fatalf("ProcessDirectWithChannel() error = %v", err)
	}
	if !strings.Contains(reply, "Goals are disabled") {
		t.Fatalf("reply = %q", reply)
	}
	if provider.callCount() != 0 {
		t.Fatalf("provider calls = %d, want 0", provider.callCount())
	}
}

func TestGoalClearRemovesState(t *testing.T) {
	cfg := newGoalTestConfig(t)
	provider := &goalTestProvider{agentReplies: []string{"ok"}}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	defer al.Close()

	ctx := context.Background()
	if _, err := al.ProcessDirectWithChannel(
		ctx,
		"/goal ship it",
		"agent:main:test:chat",
		"cli",
		"direct",
	); err != nil {
		t.Fatalf("set goal error = %v", err)
	}
	reply, err := al.ProcessDirectWithChannel(ctx, "/goal clear", "agent:main:test:chat", "cli", "direct")
	if err != nil {
		t.Fatalf("clear error = %v", err)
	}
	if !strings.Contains(reply, "Goal cleared") {
		t.Fatalf("clear reply = %q", reply)
	}
	if st, _ := goalStateForMessage(t, al, "/goal status"); st != nil {
		t.Fatalf("state still present after clear: %+v", st)
	}
}

func TestGoalActiveTurnAllowsControlsButRejectsNewGoal(t *testing.T) {
	cfg := newGoalTestConfig(t)
	provider := &goalTestProvider{agentReplies: []string{"ok"}}
	msgBus := bus.NewMessageBus()
	al := NewAgentLoop(cfg, msgBus, provider)
	defer al.Close()

	ctx := context.Background()
	sample := bus.InboundMessage{
		Context: bus.InboundContext{Channel: "telegram", ChatID: "chat-goal", ChatType: "direct", SenderID: "user-1"},
	}
	route, _, err := al.resolveMessageRoute(sample)
	if err != nil {
		t.Fatalf("resolveMessageRoute() error = %v", err)
	}
	sessionKey := al.allocateRouteSession(route, sample).SessionKey
	opts := &processOptions{Dispatch: DispatchRequest{
		SessionKey: sessionKey,
		InboundContext: &bus.InboundContext{
			Channel:  "telegram",
			ChatID:   "chat-goal",
			ChatType: "direct",
			SenderID: "user-1",
		},
	}}
	if reply, err := al.handleGoalCommand(
		ctx,
		al.GetRegistry().GetDefaultAgent(),
		opts,
		"fix it",
	); err != nil ||
		!strings.Contains(reply, "Goal set") {
		t.Fatalf("set goal reply=%q err=%v", reply, err)
	}

	msg := bus.NormalizeInboundMessage(bus.InboundMessage{
		Context: bus.InboundContext{Channel: "telegram", ChatID: "chat-goal", ChatType: "direct", SenderID: "user-1"},
		Content: "/goal new objective",
	})
	if !al.tryHandleActiveTurnCommand(ctx, msg, sessionKey, "main") {
		t.Fatal("new goal during active turn was not consumed")
	}
	waitGoalOutbound(t, msgBus.OutboundChan(), "unavailable while a task is running")
	st, _ := goalStateForMessage(t, al, "/goal status")
	if st == nil || st.Goal != "fix it" {
		t.Fatalf("state changed after rejected new goal: %+v", st)
	}

	pauseMsg := bus.NormalizeInboundMessage(bus.InboundMessage{
		Context: bus.InboundContext{Channel: "telegram", ChatID: "chat-goal", ChatType: "direct", SenderID: "user-1"},
		Content: "/goal pause",
	})
	if !al.tryHandleActiveTurnCommand(ctx, pauseMsg, sessionKey, "main") {
		t.Fatal("safe /goal pause during active turn was not consumed")
	}
	waitGoalOutbound(t, msgBus.OutboundChan(), "Goal paused")
	st, _ = goalStateForMessage(t, al, "/goal status")
	if st == nil || st.Status != goal.StatusPaused || st.PauseKind != goal.PauseUser {
		t.Fatalf("state after pause = %+v", st)
	}
}

func TestGoalNeedsUserThenBlockerCleared(t *testing.T) {
	cfg := newGoalTestConfig(t)
	provider := &goalTestProvider{
		agentReplies: []string{"please sign in first", "I checked, sign-in works now", "finished work"},
		judgeReplies: []string{
			`{"verdict":"needs_user","reason":"sign in first"}`,
			`{"verdict":"done","reason":"blocker cleared"}`,
			`{"verdict":"done","reason":"all done"}`,
		},
		notify: make(chan goalTestCall, 32),
	}
	al, msgBus := startGoalTestLoop(t, cfg, provider)

	publishGoalInbound(t, msgBus, "/goal deploy the app")
	waitGoalCall(t, provider.notify, func(c goalTestCall) bool { return !c.judge && c.userText == "deploy the app" })
	waitGoalOutbound(t, msgBus.OutboundChan(), "Goal set")
	waitGoalOutbound(t, msgBus.OutboundChan(), "first")
	waitGoalCall(t, provider.notify, func(c goalTestCall) bool { return c.judge })
	waitGoalOutbound(t, msgBus.OutboundChan(), "Goal waiting on you")

	st, _ := goalStateForMessage(t, al, "/goal status")
	if st == nil || st.Status != goal.StatusPaused || st.PauseKind != goal.PauseNeedsUser {
		t.Fatalf("state after needs_user = %+v", st)
	}

	publishGoalInbound(t, msgBus, "I signed in")
	waitGoalCall(t, provider.notify, func(c goalTestCall) bool { return !c.judge && c.userText == "I signed in" })
	checkCall := waitGoalCall(t, provider.notify, func(c goalTestCall) bool { return c.judge })
	if !strings.Contains(checkCall.userText, "sign in first") || !strings.Contains(checkCall.userText, "I signed in") {
		t.Fatalf("blocker check prompt = %q", checkCall.userText)
	}
	waitGoalOutbound(t, msgBus.OutboundChan(), "Blocker cleared")
	waitGoalCall(t, provider.notify, func(c goalTestCall) bool {
		return !c.judge && strings.HasPrefix(c.userText, goal.ContinuationPromptMarker)
	})
	waitGoalCall(t, provider.notify, func(c goalTestCall) bool { return c.judge })
	waitGoalOutbound(t, msgBus.OutboundChan(), "Goal achieved")

	st, _ = goalStateForMessage(t, al, "/goal status")
	if st == nil || st.Status != goal.StatusDone {
		t.Fatalf("state after blocker clear = %+v", st)
	}
}

func TestGoalBudgetPausesWithoutContinuation(t *testing.T) {
	cfg := newGoalTestConfig(t)
	cfg.Agents.Defaults.Goal.MaxTurns = 1
	provider := &goalTestProvider{
		agentReplies: []string{"one step"},
		judgeReplies: []string{`{"verdict":"continue","reason":"more"}`},
		notify:       make(chan goalTestCall, 16),
	}
	al, msgBus := startGoalTestLoop(t, cfg, provider)

	publishGoalInbound(t, msgBus, "/goal port everything")
	waitGoalCall(t, provider.notify, func(c goalTestCall) bool { return !c.judge })
	waitGoalOutbound(t, msgBus.OutboundChan(), "Goal set")
	waitGoalOutbound(t, msgBus.OutboundChan(), "one step")
	waitGoalCall(t, provider.notify, func(c goalTestCall) bool { return c.judge })
	waitGoalOutbound(t, msgBus.OutboundChan(), "1/1 turns used")

	st, _ := goalStateForMessage(t, al, "/goal status")
	if st == nil || st.Status != goal.StatusPaused || st.PauseKind != goal.PauseBudget || st.TurnsUsed != 1 {
		t.Fatalf("state after budget = %+v", st)
	}
	time.Sleep(50 * time.Millisecond)
	if got := provider.callCount(); got != 2 {
		t.Fatalf("provider calls = %d, want 2 (turn + judge, no continuation)", got)
	}
}

func TestGoalClearHistoryRemovesGoal(t *testing.T) {
	cfg := newGoalTestConfig(t)
	provider := &goalTestProvider{
		agentReplies: []string{"ok"},
		judgeReplies: []string{`{"verdict":"continue","reason":"more"}`},
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	defer al.Close()

	ctx := context.Background()
	if _, err := al.ProcessDirectWithChannel(
		ctx,
		"/goal keep this",
		"agent:main:test:chat",
		"cli",
		"direct",
	); err != nil {
		t.Fatalf("set goal error = %v", err)
	}
	reply, err := al.ProcessDirectWithChannel(ctx, "/clear", "agent:main:test:chat", "cli", "direct")
	if err != nil {
		t.Fatalf("clear history error = %v", err)
	}
	if !strings.Contains(reply, "Chat history cleared") {
		t.Fatalf("clear reply = %q", reply)
	}
	agent := al.GetRegistry().GetDefaultAgent()
	key := canonicalGoalKey(agent, "agent:main:test:chat")
	store, _, _ := al.goalStore(agent.Workspace)
	if store.Has(key) {
		t.Fatal("goal file still exists after /clear")
	}
}
