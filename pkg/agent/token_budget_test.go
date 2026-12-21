package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

type tokenBudgetUsageProvider struct {
	calls int
	usage providers.UsageInfo
	tool  bool
}

func (p *tokenBudgetUsageProvider) Chat(
	_ context.Context,
	_ []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.calls++
	usage := p.usage
	if p.tool && p.calls == 1 {
		return &providers.LLMResponse{
			ToolCalls: []providers.ToolCall{{
				ID:        "call_1",
				Type:      "function",
				Name:      "tool_limit_test_tool",
				Arguments: map[string]any{"value": "x"},
			}},
			Usage: &usage,
		}, nil
	}
	return &providers.LLMResponse{Content: "answer", Usage: &usage}, nil
}

func (p *tokenBudgetUsageProvider) GetDefaultModel() string { return "token-budget-model" }

func tokenBudgetTestConfig(t *testing.T, sessionBudget, senderBudget int) *config.Config {
	t.Helper()
	return &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:               t.TempDir(),
				ModelName:               "test-model",
				MaxTokens:               4096,
				MaxToolIterations:       5,
				DailySessionTokenBudget: sessionBudget,
				DailySenderTokenBudget:  senderBudget,
			},
		},
	}
}

func TestTokenBudgetBlocksNextTurn(t *testing.T) {
	provider := &tokenBudgetUsageProvider{usage: providers.UsageInfo{TotalTokens: 10}}
	al := NewAgentLoop(tokenBudgetTestConfig(t, 10, 0), bus.NewMessageBus(), provider)
	defer al.Close()

	const sessionKey = "agent:test:token-budget"
	if _, err := al.ProcessDirectWithChannel(
		context.Background(),
		"hello",
		sessionKey,
		"telegram",
		"chat1",
	); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("first turn calls = %d, want 1", provider.calls)
	}

	reply, err := al.ProcessDirectWithChannel(context.Background(), "again", sessionKey, "telegram", "chat1")
	if err != nil {
		t.Fatalf("second turn: %v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("provider was called after the budget was exhausted: calls = %d", provider.calls)
	}
	if !strings.Contains(reply, "Daily token budget for this conversation reached") {
		t.Fatalf("reply = %q, want the session budget notice", reply)
	}
}

func TestTokenBudgetBlocksSenderAcrossSessions(t *testing.T) {
	provider := &tokenBudgetUsageProvider{usage: providers.UsageInfo{TotalTokens: 10}}
	al := NewAgentLoop(tokenBudgetTestConfig(t, 0, 10), bus.NewMessageBus(), provider)
	defer al.Close()

	if _, err := al.ProcessDirectWithChannel(
		context.Background(), "hello", "agent:test:sender-a", "telegram", "chat1",
	); err != nil {
		t.Fatalf("first turn: %v", err)
	}

	reply, err := al.ProcessDirectWithChannel(
		context.Background(), "hello", "agent:test:sender-b", "telegram", "chat1",
	)
	if err != nil {
		t.Fatalf("second session: %v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("provider calls = %d, want 1", provider.calls)
	}
	if !strings.Contains(reply, "Daily token budget for this sender") {
		t.Fatalf("reply = %q, want the sender budget notice", reply)
	}
}

func TestTokenBudgetBlocksSenderOnSteeringContinuation(t *testing.T) {
	provider := &tokenBudgetUsageProvider{usage: providers.UsageInfo{TotalTokens: 10}}
	al := NewAgentLoop(tokenBudgetTestConfig(t, 0, 10), bus.NewMessageBus(), provider)
	defer al.Close()

	const sessionKey = "agent:test:steering-budget"
	if _, err := al.ProcessDirectWithChannel(
		context.Background(), "hello", sessionKey, "telegram", "chat1",
	); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("first turn calls = %d, want 1", provider.calls)
	}

	// The sender budget is now exhausted. A message queued while a turn was
	// active is handled by Continue, which must not bypass the sender budget.
	if err := al.enqueueSteeringMessageFrom(sessionKey, "main", providers.Message{
		Role:    "user",
		Content: "queued while running",
	}, "direct"); err != nil {
		t.Fatalf("enqueue steering message: %v", err)
	}

	reply, err := al.Continue(context.Background(), sessionKey, "telegram", "chat1")
	if err != nil {
		t.Fatalf("Continue: %v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("provider calls after continuation = %d, want 1", provider.calls)
	}
	if !strings.Contains(reply, "Daily token budget for this sender") {
		t.Fatalf("continuation reply = %q, want the sender budget notice", reply)
	}
}

func TestSteeringQueueReturnsSenderForContinuation(t *testing.T) {
	sq := newSteeringQueue(SteeringAll)
	if err := sq.pushScopeFrom("session", providers.Message{Role: "user", Content: "one"}, "sender-1"); err != nil {
		t.Fatalf("push sender-1: %v", err)
	}
	if err := sq.pushScopeFrom("session", providers.Message{Role: "user", Content: "two"}, "sender-2"); err != nil {
		t.Fatalf("push sender-2: %v", err)
	}
	if err := sq.pushScopeFrom("session", providers.Message{Role: "user", Content: "system"}, ""); err != nil {
		t.Fatalf("push system: %v", err)
	}

	msgs, sender := sq.dequeueScopeWithFallbackSender("session")
	if len(msgs) != 3 {
		t.Fatalf("dequeued messages = %d, want 3", len(msgs))
	}
	if sender != "sender-2" {
		t.Fatalf("continuation sender = %q, want sender-2", sender)
	}
}

func TestTokenBudgetStopsTurnBeforeNextLLMCall(t *testing.T) {
	provider := &tokenBudgetUsageProvider{
		usage: providers.UsageInfo{TotalTokens: 10},
		tool:  true,
	}
	al := NewAgentLoop(tokenBudgetTestConfig(t, 10, 0), bus.NewMessageBus(), provider)
	defer al.Close()
	al.RegisterTool(&toolLimitTestTool{})

	reply, err := al.ProcessDirectWithChannel(
		context.Background(), "do work", "agent:test:midturn", "telegram", "chat1",
	)
	if err != nil {
		t.Fatalf("turn: %v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("provider calls = %d, want 1 (second call must be blocked)", provider.calls)
	}
	if !strings.Contains(reply, "Daily token budget for this conversation reached") {
		t.Fatalf("reply = %q, want the budget notice", reply)
	}
}

func TestTokenBudgetAppliesWithHistoryOffProfile(t *testing.T) {
	provider := &tokenBudgetUsageProvider{usage: providers.UsageInfo{TotalTokens: 10}}
	cfg := tokenBudgetTestConfig(t, 10, 0)
	cfg.Agents.Defaults.TurnProfile = config.TurnProfileConfig{
		Enabled: true,
		History: config.TurnProfileBlock{Mode: config.TurnProfileModeOff},
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	defer al.Close()

	const sessionKey = "agent:test:history-off-budget"
	if _, err := al.ProcessDirectWithChannel(
		context.Background(), "hello", sessionKey, "telegram", "chat1",
	); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	reply, err := al.ProcessDirectWithChannel(context.Background(), "again", sessionKey, "telegram", "chat1")
	if err != nil {
		t.Fatalf("second turn: %v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("provider calls = %d, want 1 (history-off turns must still be budgeted)", provider.calls)
	}
	if !strings.Contains(reply, "Daily token budget for this conversation reached") {
		t.Fatalf("reply = %q, want the session budget notice", reply)
	}
}

func TestTokenBudgetExemptionUsesExplicitFlag(t *testing.T) {
	noHistory := &turnState{opts: processOptions{NoHistory: true}}
	if noHistory.tokenBudgetExempt() {
		t.Fatal("NoHistory alone must not exempt a turn from token budgets")
	}

	root := &turnState{opts: processOptions{TokenBudgetExempt: true}}
	if !root.tokenBudgetExempt() {
		t.Fatal("explicitly exempt root turn was not exempt")
	}
	child := &turnState{parentTurnState: root}
	if !child.tokenBudgetExempt() {
		t.Fatal("sub-turn of an exempt root must inherit the exemption")
	}
	if (*turnState)(nil).tokenBudgetExempt() {
		t.Fatal("nil turn must not be exempt")
	}
}

func TestTokenBudgetExemptsHeartbeat(t *testing.T) {
	provider := &tokenBudgetUsageProvider{usage: providers.UsageInfo{TotalTokens: 10}}
	al := NewAgentLoop(tokenBudgetTestConfig(t, 10, 0), bus.NewMessageBus(), provider)
	defer al.Close()

	ctx := context.Background()
	if _, err := al.ProcessHeartbeat(ctx, "tick", "telegram", "chat1"); err != nil {
		t.Fatalf("first heartbeat: %v", err)
	}
	if _, err := al.ProcessHeartbeat(ctx, "tick", "telegram", "chat1"); err != nil {
		t.Fatalf("second heartbeat: %v", err)
	}
	if provider.calls != 2 {
		t.Fatalf("provider calls = %d, want 2 (heartbeats must bypass the daily budget)", provider.calls)
	}
}

func TestTokenBudgetBlocksLLMCommandsOnly(t *testing.T) {
	provider := &tokenBudgetUsageProvider{usage: providers.UsageInfo{TotalTokens: 10}}
	al := NewAgentLoop(tokenBudgetTestConfig(t, 10, 0), bus.NewMessageBus(), provider)
	defer al.Close()

	const sessionKey = "agent:test:commands"
	if _, err := al.ProcessDirectWithChannel(
		context.Background(),
		"hello",
		sessionKey,
		"telegram",
		"chat1",
	); err != nil {
		t.Fatalf("first turn: %v", err)
	}

	reply, err := al.ProcessDirectWithChannel(context.Background(), "/compact", sessionKey, "telegram", "chat1")
	if err != nil {
		t.Fatalf("/compact: %v", err)
	}
	if !strings.Contains(reply, "Daily token budget") {
		t.Fatalf("/compact reply = %q, want the budget notice", reply)
	}

	help, err := al.ProcessDirectWithChannel(context.Background(), "/help", sessionKey, "telegram", "chat1")
	if err != nil {
		t.Fatalf("/help: %v", err)
	}
	if !strings.Contains(help, "/usage") {
		t.Fatalf("/help reply = %q, want the command list even when the budget is exhausted", help)
	}
	if provider.calls != 1 {
		t.Fatalf("provider calls = %d, want 1", provider.calls)
	}
}

func TestDailyTokenBudgetSessionAndSenderCounters(t *testing.T) {
	budget := newDailyTokenBudget("")
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	budget.now = func() time.Time { return now }

	budget.record("session-1", "telegram:user-1", 7)

	status := budget.status("session-1", 10, "telegram:user-1", 10)
	if status.SessionUsed != 7 || status.SenderUsed != 7 {
		t.Fatalf("status = %+v, want 7/7", status)
	}
	if status.SessionBlocked || status.SenderBlocked {
		t.Fatalf("status = %+v, want not blocked below the limit", status)
	}

	status = budget.status("session-1", 7, "telegram:user-1", 7)
	if !status.SessionBlocked || !status.SenderBlocked {
		t.Fatalf("status = %+v, want both budgets blocked at the limit", status)
	}
}

func TestDailyTokenBudgetResetsAtDayRollover(t *testing.T) {
	budget := newDailyTokenBudget("")
	dayOne := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	budget.now = func() time.Time { return dayOne }
	budget.record("session-1", "telegram:user-1", 20)

	dayTwo := dayOne.Add(24 * time.Hour)
	budget.now = func() time.Time { return dayTwo }

	status := budget.status("session-1", 1, "telegram:user-1", 1)
	if status.SessionUsed != 0 || status.SenderUsed != 0 {
		t.Fatalf("usage after rollover = %d/%d, want 0/0", status.SessionUsed, status.SenderUsed)
	}
	if status.SessionBlocked || status.SenderBlocked {
		t.Fatalf("status after rollover = %+v, want not blocked", status)
	}
}

func TestDailyTokenBudgetPersistsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token_budget.json")
	budget := newDailyTokenBudget(path)
	budget.record("session-1", "telegram:user-1", 12)
	budget.Flush()

	reloaded := newDailyTokenBudget(path)
	status := reloaded.status("session-1", 12, "telegram:user-1", 12)
	if status.SessionUsed != 12 || status.SenderUsed != 12 {
		t.Fatalf("reloaded status = %+v, want 12/12", status)
	}
	if !status.SessionBlocked || !status.SenderBlocked {
		t.Fatalf("reloaded status = %+v, want blocked", status)
	}
}

func TestTokenBudgetSenderKey(t *testing.T) {
	if got := tokenBudgetSenderKey("telegram", " user-1 "); got != "telegram:user-1" {
		t.Fatalf("tokenBudgetSenderKey = %q", got)
	}
	if got := tokenBudgetSenderKey("", "user-1"); got != "user-1" {
		t.Fatalf("tokenBudgetSenderKey without channel = %q", got)
	}
	if got := tokenBudgetSenderKey("telegram", ""); got != "" {
		t.Fatalf("tokenBudgetSenderKey without sender = %q", got)
	}
}

func TestTokenBudgetIdentityUsesRootTurn(t *testing.T) {
	root := &turnState{
		sessionKey: "root-session",
		opts: processOptions{
			Dispatch: DispatchRequest{
				InboundContext: &bus.InboundContext{
					Channel:  "telegram",
					SenderID: "user-1",
				},
			},
		},
	}
	child := &turnState{sessionKey: "child-session", parentTurnState: root}

	sessionKey, channel, senderID := child.tokenBudgetIdentity()
	if sessionKey != "root-session" || channel != "telegram" || senderID != "user-1" {
		t.Fatalf("identity = %q/%q/%q", sessionKey, channel, senderID)
	}
}

func TestTokenBudgetNoticeIncludesBothScopes(t *testing.T) {
	notice, payloads := tokenBudgetNotice(tokenBudgetStatus{
		SessionUsed:    120,
		SessionLimit:   100,
		SessionBlocked: true,
		SenderUsed:     250,
		SenderLimit:    200,
		SenderBlocked:  true,
	}, "telegram", "user-1")

	if !strings.Contains(notice, "this conversation") || !strings.Contains(notice, "this sender") {
		t.Fatalf("notice = %q", notice)
	}
	if len(payloads) != 2 {
		t.Fatalf("payloads = %d, want 2", len(payloads))
	}
	if payloads[0].Scope != "session" || payloads[1].Scope != "sender" {
		t.Fatalf("payload scopes = %q/%q", payloads[0].Scope, payloads[1].Scope)
	}
}
