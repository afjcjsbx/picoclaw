package agent

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func cloneCompactHookResponseForTest(resp *CompactHookResponse) *CompactHookResponse {
	if resp == nil {
		return nil
	}
	cloned := *resp
	cloned.Meta = cloneHookMeta(resp.Meta)
	cloned.Context = cloneTurnContext(resp.Context)
	if resp.Outcome != nil {
		outcome := *resp.Outcome
		cloned.Outcome = &outcome
	}
	return &cloned
}

func cloneSessionHookRequestForTest(req *SessionHookRequest) *SessionHookRequest {
	if req == nil {
		return nil
	}
	cloned := *req
	cloned.Meta = cloneHookMeta(req.Meta)
	cloned.Context = cloneTurnContext(req.Context)
	return &cloned
}

type lifecycleTestHook struct {
	mu sync.Mutex

	starts        []*SessionHookRequest
	ends          []*SessionHookRequest
	beforeCompact []*CompactHookRequest
	afterCompact  []*CompactHookResponse

	abortStart   bool
	abortCompact bool
	focus        string
	endDelay     time.Duration
	onSessionEnd func(*SessionHookRequest)
	afterModify  func(*CompactHookResponse)
}

func (h *lifecycleTestHook) SessionStart(
	_ context.Context,
	req *SessionHookRequest,
) (HookDecision, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.starts = append(h.starts, cloneSessionHookRequestForTest(req))
	decision := HookDecision{Action: HookActionContinue}
	if h.abortStart {
		decision = HookDecision{Action: HookActionAbortTurn, Reason: "start blocked"}
	}
	return decision, nil
}

func (h *lifecycleTestHook) SessionEnd(
	_ context.Context,
	req *SessionHookRequest,
) error {
	h.mu.Lock()
	h.ends = append(h.ends, cloneSessionHookRequestForTest(req))
	onEnd := h.onSessionEnd
	endDelay := h.endDelay
	h.mu.Unlock()
	if onEnd != nil {
		onEnd(req)
	}
	if endDelay > 0 {
		time.Sleep(endDelay)
	}
	return nil
}

func (h *lifecycleTestHook) BeforeCompact(
	_ context.Context,
	req *CompactHookRequest,
) (*CompactHookRequest, HookDecision, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beforeCompact = append(h.beforeCompact, req.Clone())
	decision := HookDecision{Action: HookActionContinue}
	if h.abortCompact {
		decision = HookDecision{Action: HookActionAbortTurn, Reason: "compact blocked"}
	}
	if h.focus != "" {
		next := req.Clone()
		focus := h.focus
		next.Instructions = &focus
		return next, HookDecision{Action: HookActionModify}, nil
	}
	return req, decision, nil
}

func (h *lifecycleTestHook) AfterCompact(
	_ context.Context,
	resp *CompactHookResponse,
) (*commands.CompactOutcome, error) {
	h.mu.Lock()
	h.afterCompact = append(h.afterCompact, cloneCompactHookResponseForTest(resp))
	modify := h.afterModify
	h.mu.Unlock()
	if modify != nil {
		next := cloneCompactHookResponseForTest(resp)
		modify(next)
		return next.Outcome, nil
	}
	return nil, nil
}

func (h *lifecycleTestHook) sessionStarts() []*SessionHookRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*SessionHookRequest(nil), h.starts...)
}

func (h *lifecycleTestHook) sessionEnds() []*SessionHookRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*SessionHookRequest(nil), h.ends...)
}

func (h *lifecycleTestHook) compactRequests() []*CompactHookRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*CompactHookRequest(nil), h.beforeCompact...)
}

func (h *lifecycleTestHook) compactResponses() []*CompactHookResponse {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*CompactHookResponse(nil), h.afterCompact...)
}

func TestAgentLoop_SessionLifecycleHooks(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, _, cleanup := newHookTestLoop(t, provider)
	hook := &lifecycleTestHook{}
	if err := al.MountHook(NamedHook("lifecycle", hook)); err != nil {
		t.Fatalf("MountHook: %v", err)
	}

	if _, err := al.ProcessDirect(context.Background(), "hello", "session-lifecycle"); err != nil {
		t.Fatalf("ProcessDirect: %v", err)
	}
	if _, err := al.ProcessDirect(context.Background(), "again", "session-lifecycle"); err != nil {
		t.Fatalf("ProcessDirect again: %v", err)
	}

	starts := hook.sessionStarts()
	ends := hook.sessionEnds()
	if len(starts) != 1 || starts[0].Reason != SessionStartReasonNew {
		t.Fatalf("session starts = %+v, want one %q", starts, SessionStartReasonNew)
	}
	if starts[0].SessionKey == "" || starts[0].Meta.AgentID == "" {
		t.Fatalf("session start request = %+v", starts[0])
	}
	if len(ends) != 0 {
		t.Fatalf("session ends before clear = %+v", ends)
	}

	// /clear ends the active session; the next message starts a fresh one.
	if _, err := al.ProcessDirect(context.Background(), "/clear", "session-lifecycle"); err != nil {
		t.Fatalf("ProcessDirect /clear: %v", err)
	}
	starts = hook.sessionStarts()
	ends = hook.sessionEnds()
	if len(starts) != 1 {
		t.Fatalf("session starts after /clear = %+v, want unchanged", starts)
	}
	if len(ends) != 1 || ends[0].Reason != SessionEndReasonClear {
		t.Fatalf("session ends after /clear = %+v, want one %q", ends, SessionEndReasonClear)
	}
	if _, err := al.ProcessDirect(context.Background(), "fresh", "session-lifecycle"); err != nil {
		t.Fatalf("ProcessDirect after clear: %v", err)
	}
	starts = hook.sessionStarts()
	if len(starts) != 2 || starts[1].Reason != SessionStartReasonNew {
		t.Fatalf("session starts after clear = %+v, want new session start", starts)
	}

	cleanup()
	starts = hook.sessionStarts()
	ends = hook.sessionEnds()
	if len(ends) != 2 || ends[1].Reason != SessionEndReasonShutdown {
		t.Fatalf("session ends after Close = %+v, want shutdown end", ends)
	}
	if len(starts) != 2 {
		t.Fatalf("unexpected session starts after Close: %+v", starts)
	}
}

func TestAgentLoop_SkipsSessionTrackingWithoutConsumers(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, _, cleanup := newHookTestLoop(t, provider)
	defer cleanup()
	if _, err := al.ProcessDirect(context.Background(), "hello", "session-unobserved"); err != nil {
		t.Fatalf("ProcessDirect: %v", err)
	}
	al.sessionHooksMu.Lock()
	tracked := len(al.activeSessionHooks)
	al.sessionHooksMu.Unlock()
	if tracked != 0 {
		t.Fatalf("tracked sessions without consumers = %d, want 0", tracked)
	}
}

func TestAgentLoop_TracksSessionsForRuntimeObservers(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, _, cleanup := newHookTestLoop(t, provider)
	defer cleanup()
	runtimeCh, closeRuntimeEvents := subscribeRuntimeEventsForTest(
		t,
		al,
		8,
		runtimeevents.KindAgentSessionStart,
		runtimeevents.KindAgentSessionEnd,
	)
	defer closeRuntimeEvents()
	sessionKey := "session-observed"
	if _, err := al.ProcessDirect(context.Background(), "hello", sessionKey); err != nil {
		t.Fatalf("ProcessDirect: %v", err)
	}
	al.sessionHooksMu.Lock()
	tracked := len(al.activeSessionHooks)
	al.sessionHooksMu.Unlock()
	if tracked != 1 {
		t.Fatalf("tracked sessions with runtime observer = %d, want 1", tracked)
	}
	events := collectRuntimeEventStream(runtimeCh)
	if _, ok := findRuntimeEvent(events, runtimeevents.KindAgentSessionStart); !ok {
		t.Fatal("expected agent.session.start event")
	}
}

func TestAgentLoop_ClearSessionEndHookSeesHistory(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, agent, cleanup := newHookTestLoop(t, provider)
	defer cleanup()

	hook := &lifecycleTestHook{}
	var endHistoryLen int
	hook.onSessionEnd = func(req *SessionHookRequest) {
		history, err := agent.Sessions.GetHistory(context.Background(), req.SessionKey)
		if err == nil {
			endHistoryLen = len(history)
		}
	}
	if err := al.MountHook(NamedHook("lifecycle-clear", hook)); err != nil {
		t.Fatalf("MountHook: %v", err)
	}
	sessionKey := "session-clear-history"
	if _, err := al.ProcessDirect(context.Background(), "hello", sessionKey); err != nil {
		t.Fatalf("ProcessDirect: %v", err)
	}
	if _, err := al.ProcessDirect(context.Background(), "/clear", sessionKey); err != nil {
		t.Fatalf("ProcessDirect /clear: %v", err)
	}
	if endHistoryLen == 0 {
		t.Fatal("session_end hook on /clear saw an empty session history")
	}
	history, err := agent.Sessions.GetHistory(context.Background(), sessionKey)
	if err != nil {
		t.Fatalf("GetHistory after clear: %v", err)
	}
	if len(history) != 0 {
		t.Fatalf("history after clear = %d messages, want 0", len(history))
	}
}

type failingClearContextManager struct {
	ContextManager
	err error
}

func (m *failingClearContextManager) Clear(context.Context, string) error {
	return m.err
}

func TestAgentLoop_ClearFailureKeepsSessionActive(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, _, cleanup := newHookTestLoop(t, provider)
	defer cleanup()

	hook := &lifecycleTestHook{}
	if err := al.MountHook(NamedHook("lifecycle-clear-failure", hook)); err != nil {
		t.Fatalf("MountHook: %v", err)
	}
	sessionKey := "session-clear-failure"
	if _, err := al.ProcessDirect(context.Background(), "hello", sessionKey); err != nil {
		t.Fatalf("ProcessDirect: %v", err)
	}
	al.contextManager = &failingClearContextManager{
		ContextManager: al.contextManager,
		err:            errors.New("clear failed"),
	}
	if resp, err := al.ProcessDirect(context.Background(), "/clear", sessionKey); err != nil ||
		!strings.Contains(resp, "Failed to clear chat history") {
		t.Fatalf("ProcessDirect /clear = %q, %v; want clear failure", resp, err)
	}
	if ends := hook.sessionEnds(); len(ends) != 1 {
		t.Fatalf("session ends after failed clear = %d, want 1", len(ends))
	}
	if _, err := al.ProcessDirect(context.Background(), "again", sessionKey); err != nil {
		t.Fatalf("ProcessDirect after failed clear: %v", err)
	}
	if starts := hook.sessionStarts(); len(starts) != 1 {
		t.Fatalf("session starts after failed clear = %d, want no duplicate start", len(starts))
	}
}

func TestAgentLoop_SessionStartReasonResume(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, agent, cleanup := newHookTestLoop(t, provider)
	defer cleanup()
	hook := &lifecycleTestHook{}
	if err := al.MountHook(NamedHook("lifecycle-resume", hook)); err != nil {
		t.Fatalf("MountHook: %v", err)
	}
	ctx := context.Background()
	historyKey := "session-resume-history"
	summaryKey := "session-resume-summary"
	if err := agent.Sessions.SetHistory(ctx, historyKey, []providers.Message{
		{Role: "user", Content: "older question"},
		{Role: "assistant", Content: "older answer"},
	}); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	if err := agent.Sessions.SetSummary(ctx, summaryKey, "previous summary"); err != nil {
		t.Fatalf("SetSummary: %v", err)
	}
	for _, key := range []string{historyKey, summaryKey} {
		if _, err := al.runAgentLoop(ctx, agent, processOptions{
			Dispatch:        DispatchRequest{SessionKey: key, UserMessage: "hello"},
			EnableSummary:   false,
			SendResponse:    false,
			DefaultResponse: "",
		}); err != nil {
			t.Fatalf("runAgentLoop(%s): %v", key, err)
		}
	}
	starts := hook.sessionStarts()
	if len(starts) != 2 {
		t.Fatalf("session starts = %d, want 2", len(starts))
	}
	reasons := make(map[string]string, len(starts))
	for _, start := range starts {
		reasons[start.SessionKey] = start.Reason
	}
	if reasons[historyKey] != SessionStartReasonResume {
		t.Fatalf("history session start reason = %q, want resume", reasons[historyKey])
	}
	if reasons[summaryKey] != SessionStartReasonResume {
		t.Fatalf("summary session start reason = %q, want resume", reasons[summaryKey])
	}
}

type errorCompactHook struct{}

func (h *errorCompactHook) BeforeCompact(
	_ context.Context,
	_ *CompactHookRequest,
) (*CompactHookRequest, HookDecision, error) {
	return nil, HookDecision{}, errors.New("compact hook failed")
}

func (h *errorCompactHook) AfterCompact(
	_ context.Context,
	_ *CompactHookResponse,
) (*commands.CompactOutcome, error) {
	return nil, nil
}

func TestAgentLoop_BeforeCompactHookErrorPolicy(t *testing.T) {
	compactHistory := []providers.Message{
		{Role: "user", Content: "first question"},
		{Role: "assistant", Content: "first answer"},
		{Role: "user", Content: "second question"},
		{Role: "assistant", Content: "second answer"},
	}
	t.Run("fail closed", func(t *testing.T) {
		provider := &llmHookTestProvider{}
		al, agent, cleanup := newHookTestLoop(t, provider)
		defer cleanup()
		if err := al.MountHook(NamedHook("failing-compact", &errorCompactHook{})); err != nil {
			t.Fatalf("MountHook: %v", err)
		}
		key := "session-compact-error-closed"
		if err := agent.Sessions.SetHistory(context.Background(), key, compactHistory); err != nil {
			t.Fatalf("SetHistory: %v", err)
		}
		err := al.contextManager.Compact(context.Background(), &CompactRequest{
			SessionKey: key,
			Reason:     ContextCompressReasonManual,
			Force:      true,
		})
		if !errors.Is(err, ErrCompactionAborted) {
			t.Fatalf("Compact error = %v, want ErrCompactionAborted", err)
		}
	})
	t.Run("fail open", func(t *testing.T) {
		provider := &llmHookTestProvider{}
		al, agent, cleanup := newHookTestLoop(t, provider)
		defer cleanup()
		if err := al.MountHook(HookRegistration{
			Name:     "failing-compact-open",
			Source:   HookSourceInProcess,
			FailOpen: true,
			Hook:     &errorCompactHook{},
		}); err != nil {
			t.Fatalf("MountHook: %v", err)
		}
		key := "session-compact-error-open"
		if err := agent.Sessions.SetHistory(context.Background(), key, compactHistory); err != nil {
			t.Fatalf("SetHistory: %v", err)
		}
		outcome := &commands.CompactOutcome{}
		if err := al.contextManager.Compact(context.Background(), &CompactRequest{
			SessionKey: key,
			Reason:     ContextCompressReasonManual,
			Force:      true,
			Outcome:    outcome,
		}); err != nil {
			t.Fatalf("Compact with fail_open hook: %v", err)
		}
		if !outcome.Compacted {
			t.Fatalf("fail_open compaction outcome = %+v, want compacted", outcome)
		}
	})
}

func TestAgentLoop_SeahorseCompactionHooks(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         t.TempDir(),
				ModelName:         "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
				ContextManager:    "seahorse",
			},
		},
	}
	provider := &llmHookTestProvider{}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	defer al.Close()
	mgr, ok := al.contextManager.(*seahorseContextManager)
	if !ok {
		t.Fatalf("context manager = %T, want *seahorseContextManager", al.contextManager)
	}
	hook := &lifecycleTestHook{focus: "seahorse focus"}
	if err := al.MountHook(NamedHook("seahorse-compact", hook)); err != nil {
		t.Fatalf("MountHook: %v", err)
	}
	ctx := context.Background()
	key := "seahorse-compact-hooks"
	for i := range 30 {
		for _, role := range []string{"user", "assistant"} {
			if err := mgr.Ingest(ctx, &IngestRequest{
				SessionKey: key,
				Message: providers.Message{
					Role:    role,
					Content: fmt.Sprintf("%s message %d with enough body text", role, i),
				},
			}); err != nil {
				t.Fatalf("Ingest: %v", err)
			}
		}
	}
	outcome := &commands.CompactOutcome{}
	if err := mgr.Compact(ctx, &CompactRequest{
		SessionKey: key,
		Reason:     ContextCompressReasonManual,
		Outcome:    outcome,
	}); err != nil {
		t.Fatalf("seahorse Compact: %v", err)
	}
	before := hook.compactRequests()
	after := hook.compactResponses()
	if len(before) != 1 || len(after) != 1 {
		t.Fatalf("seahorse compact hooks before=%d after=%d, want 1 each", len(before), len(after))
	}
	if after[0].Outcome == nil || !after[0].Outcome.Compacted {
		t.Fatalf("seahorse after_compact outcome = %+v", after[0].Outcome)
	}
	if after[0].Outcome.TokensBefore <= 0 || after[0].Outcome.TokensAfter <= 0 {
		t.Fatalf("seahorse outcome tokens = %+v", after[0].Outcome)
	}
	foundFocus := false
	for _, msg := range provider.lastMessagesSnapshot() {
		if strings.Contains(msg.Content, "seahorse focus") {
			foundFocus = true
			break
		}
	}
	if !foundFocus {
		t.Fatalf("seahorse summarizer prompt did not use before_compact focus: %+v",
			provider.lastMessagesSnapshot())
	}
}

func TestProcessHookBeforeCompactModify(t *testing.T) {
	cases := []struct {
		name             string
		mode             string
		wantInstructions string
	}{
		{name: "full echo", mode: "lifecycle_focus", wantInstructions: "ipc focus"},
		{name: "partial", mode: "lifecycle_partial", wantInstructions: "ipc partial focus"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := processHookOptionsFromConfig(config.ProcessHookConfig{
				Enabled: true,
				Command: processHookHelperCommand(),
				Env: map[string]string{
					"PICOCLAW_HOOK_HELPER": "1",
					"PICOCLAW_HOOK_MODE":   tc.mode,
				},
				Intercept: []string{"before_compact"},
			})
			if err != nil {
				t.Fatalf("processHookOptionsFromConfig: %v", err)
			}
			ph, err := NewProcessHook(context.Background(), "compact-"+tc.name, opts)
			if err != nil {
				t.Fatalf("NewProcessHook: %v", err)
			}
			defer func() { _ = ph.Close() }()
			hm := NewHookManager(nil)
			defer hm.Close()
			if err := hm.Mount(HookRegistration{
				Name: "compact-" + tc.name, Source: HookSourceProcess, Hook: ph,
			}); err != nil {
				t.Fatalf("Mount: %v", err)
			}
			original := &CompactRequest{
				SessionKey:         "session-ipc-compact",
				Reason:             ContextCompressReasonManual,
				Budget:             120000,
				ActiveTurnMessages: 3,
				Protection: &ContextProtection{
					ProtectFirstN:   2,
					TailTokenBudget: 2048,
				},
				Instructions: "original",
				Force:        true,
			}
			updated, decision := hm.BeforeCompact(
				context.Background(),
				original,
				HookMeta{AgentID: "agent-1", SessionKey: "session-ipc-compact"},
			)
			if decision.Action != HookActionContinue {
				t.Fatalf("decision = %+v, want continue", decision)
			}
			if updated.Instructions != tc.wantInstructions {
				t.Fatalf("instructions = %q, want %q", updated.Instructions, tc.wantInstructions)
			}
			if updated.SessionKey != "session-ipc-compact" ||
				updated.Reason != ContextCompressReasonManual ||
				updated.Budget != 120000 ||
				updated.ActiveTurnMessages != 3 ||
				!updated.Force ||
				updated.Protection == nil || updated.Protection.ProtectFirstN != 2 ||
				updated.Protection.TailTokenBudget != 2048 {
				t.Fatalf("process modify lost fields: %+v", updated)
			}
		})
	}
}

func TestAgentLoop_SessionStartAbortDoesNotEmitLifecycleEvent(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, _, cleanup := newHookTestLoop(t, provider)
	defer cleanup()
	hook := &lifecycleTestHook{abortStart: true}
	if err := al.MountHook(NamedHook("lifecycle-start-abort", hook)); err != nil {
		t.Fatalf("MountHook: %v", err)
	}
	runtimeCh, closeRuntimeEvents := subscribeRuntimeEventsForTest(
		t,
		al,
		8,
		runtimeevents.KindAgentSessionStart,
		runtimeevents.KindAgentSessionEnd,
	)
	defer closeRuntimeEvents()

	if _, err := al.ProcessDirect(context.Background(), "hello", "session-start-aborted-event"); err == nil {
		t.Fatal("expected session_start abort error")
	}
	events := collectRuntimeEventStream(runtimeCh)
	if _, ok := findRuntimeEvent(events, runtimeevents.KindAgentSessionStart); ok {
		t.Fatal("aborted session_start should not emit agent.session.start")
	}
}

func TestAgentLoop_SessionEndRequiresActiveSession(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, _, cleanup := newHookTestLoop(t, provider)
	defer cleanup()
	hook := &lifecycleTestHook{}
	if err := al.MountHook(NamedHook("lifecycle-inactive-end", hook)); err != nil {
		t.Fatalf("MountHook: %v", err)
	}
	runtimeCh, closeRuntimeEvents := subscribeRuntimeEventsForTest(
		t,
		al,
		8,
		runtimeevents.KindAgentSessionStart,
		runtimeevents.KindAgentSessionEnd,
	)
	defer closeRuntimeEvents()

	if _, err := al.ProcessDirect(context.Background(), "/clear", "session-never-started"); err != nil {
		t.Fatalf("ProcessDirect /clear: %v", err)
	}
	if ends := hook.sessionEnds(); len(ends) != 0 {
		t.Fatalf("session_end fired without an active session: %+v", ends)
	}
	events := collectRuntimeEventStream(runtimeCh)
	if _, ok := findRuntimeEvent(events, runtimeevents.KindAgentSessionEnd); ok {
		t.Fatal("session_end emitted without an active session")
	}
}

func TestAgentLoop_ShutdownSessionEndHooksAllSessions(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, _, cleanup := newHookTestLoop(t, provider)
	hook := &lifecycleTestHook{endDelay: 5 * time.Millisecond}
	if err := al.MountHook(NamedHook("lifecycle-shutdown", hook)); err != nil {
		cleanup()
		t.Fatalf("MountHook: %v", err)
	}
	const sessionCount = 4
	al.sessionHooksMu.Lock()
	al.activeSessionHooks = make(map[string]*activeSessionHookState, sessionCount)
	for i := range sessionCount {
		sessionKey := fmt.Sprintf("session-shutdown-%d", i)
		key := sessionHookKey("agent-1", sessionKey)
		state := &activeSessionHookState{
			agentID:    "agent-1",
			sessionKey: sessionKey,
		}
		al.activeSessionHooks[key] = state
		al.touchSessionHookLocked(state)
	}
	al.sessionHooksMu.Unlock()
	al.endAllSessionHooks()
	if ends := hook.sessionEnds(); len(ends) != sessionCount {
		cleanup()
		t.Fatalf("session_end calls = %d, want %d", len(ends), sessionCount)
	}
	if len(al.activeSessionHooks) != 0 {
		cleanup()
		t.Fatalf("active sessions after shutdown = %d, want 0", len(al.activeSessionHooks))
	}
	cleanup()
}

func TestAgentLoop_SessionEndHookSkippedWhenContextExpired(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, _, cleanup := newHookTestLoop(t, provider)
	defer cleanup()
	hook := &lifecycleTestHook{}
	if err := al.MountHook(NamedHook("lifecycle-expired", hook)); err != nil {
		t.Fatalf("MountHook: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	al.runSessionEndHooks(ctx, "agent-1", "session-expired", SessionEndReasonShutdown, nil)
	if ends := hook.sessionEnds(); len(ends) != 0 {
		t.Fatalf("session_end calls with expired context = %d, want 0", len(ends))
	}
}

func TestSessionHookEvictionRemovesLeastRecentlyUsed(t *testing.T) {
	al := &AgentLoop{
		activeSessionHooks: map[string]*activeSessionHookState{},
		sessionHookOrder:   list.New(),
	}
	for _, key := range []string{"old", "middle", "recent"} {
		state := &activeSessionHookState{agentID: "agent-1", sessionKey: key}
		al.activeSessionHooks[sessionHookKey("agent-1", key)] = state
		al.touchSessionHookLocked(state)
	}
	// Touch an older entry: the order should now evict "middle", not "old".
	al.touchSessionHookLocked(al.activeSessionHooks[sessionHookKey("agent-1", "old")])
	al.evictOldestSessionHookLocked()
	if _, ok := al.activeSessionHooks[sessionHookKey("agent-1", "middle")]; ok {
		t.Fatal("least recently used session was not evicted")
	}
	if len(al.activeSessionHooks) != 2 {
		t.Fatalf("tracked sessions = %d, want 2", len(al.activeSessionHooks))
	}
	if _, ok := al.activeSessionHooks[sessionHookKey("agent-1", "recent")]; !ok {
		t.Fatal("recent session was evicted")
	}
	if _, ok := al.activeSessionHooks[sessionHookKey("agent-1", "old")]; !ok {
		t.Fatal("touched session was evicted")
	}
}

func TestAgentLoop_SessionStartHookCanAbort(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, _, cleanup := newHookTestLoop(t, provider)
	defer cleanup()
	hook := &lifecycleTestHook{abortStart: true}
	if err := al.MountHook(NamedHook("lifecycle-abort", hook)); err != nil {
		t.Fatalf("MountHook: %v", err)
	}

	if _, err := al.ProcessDirect(context.Background(), "hello", "session-aborted"); err == nil {
		t.Fatal("expected session_start abort error")
	}
	starts := hook.sessionStarts()
	if len(starts) != 1 {
		t.Fatalf("session starts = %d, want 1", len(starts))
	}
	if _, err := al.ProcessDirect(context.Background(), "hello again", "session-aborted"); err == nil {
		t.Fatal("expected session_start abort error on retry")
	}
	starts = hook.sessionStarts()
	if len(starts) != 2 {
		t.Fatalf("aborted session_start should be retried, starts = %d", len(starts))
	}
}

func TestAgentLoop_CompactHooks(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, agent, cleanup := newHookTestLoop(t, provider)
	defer cleanup()
	hook := &lifecycleTestHook{focus: "lifecycle focus"}
	hook.afterModify = func(resp *CompactHookResponse) {
		if resp.Outcome != nil {
			resp.Outcome.TokensAfter = 4242
		}
	}
	if err := al.MountHook(NamedHook("compact-lifecycle", hook)); err != nil {
		t.Fatalf("MountHook: %v", err)
	}

	history := []providers.Message{
		{Role: "user", Content: "first question"},
		{Role: "assistant", Content: "first answer"},
		{Role: "user", Content: "second question"},
		{Role: "assistant", Content: "second answer"},
	}
	if err := agent.Sessions.SetHistory(context.Background(), "session-compact", history); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}

	runtimeCh, closeRuntimeEvents := subscribeRuntimeEventsForTest(
		t,
		al,
		16,
		runtimeevents.KindAgentCompactBefore,
		runtimeevents.KindAgentCompactAfter,
	)
	defer closeRuntimeEvents()

	outcome := &commands.CompactOutcome{}
	err := al.contextManager.Compact(context.Background(), &CompactRequest{
		SessionKey:   "session-compact",
		Reason:       ContextCompressReasonManual,
		Force:        true,
		Instructions: "user focus",
		Outcome:      outcome,
	})
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}

	before := hook.compactRequests()
	after := hook.compactResponses()
	if len(before) != 1 || len(after) != 1 {
		t.Fatalf("compact hooks before=%d after=%d, want 1 each", len(before), len(after))
	}
	if before[0].Reason != ContextCompressReasonManual || before[0].SessionKey != "session-compact" {
		t.Fatalf("before_compact request = %+v", before[0])
	}
	foundFocus := false
	for _, msg := range provider.lastMessagesSnapshot() {
		if strings.Contains(msg.Content, "lifecycle focus") {
			foundFocus = true
			break
		}
	}
	if !foundFocus {
		t.Fatalf("summarizer prompt did not use before_compact focus: %+v", provider.lastMessagesSnapshot())
	}
	if after[0].Reason != ContextCompressReasonManual {
		t.Fatalf("after_compact response = %+v", after[0])
	}
	if after[0].Outcome == nil {
		t.Fatal("after_compact response missing outcome")
	}
	if after[0].Outcome.TokensBefore <= 0 || after[0].Outcome.TokensAfter <= 0 {
		t.Fatalf("after_compact outcome tokens = before %d after %d, want both > 0",
			after[0].Outcome.TokensBefore, after[0].Outcome.TokensAfter)
	}
	if outcome.TokensBefore != after[0].Outcome.TokensBefore {
		t.Fatalf("caller outcome before = %+v, hook outcome = %+v", outcome, after[0].Outcome)
	}
	// TokensAfter is intentionally not written back to req.Outcome; the command
	// adapter fills it after Compact returns, while hooks/events see the copy.
	if outcome.TokensAfter != 0 {
		t.Fatalf("caller outcome after = %+v, want 0 from context manager", outcome)
	}
	events := collectRuntimeEventStream(runtimeCh)
	if _, ok := findRuntimeEvent(events, runtimeevents.KindAgentCompactBefore); !ok {
		t.Fatal("expected agent.compact.before event")
	}
	afterEvent, ok := findRuntimeEvent(events, runtimeevents.KindAgentCompactAfter)
	if !ok {
		t.Fatal("expected agent.compact.after event")
	}
	afterPayload, ok := afterEvent.Payload.(CompactAfterPayload)
	if !ok {
		t.Fatalf("compact.after payload = %T", afterEvent.Payload)
	}
	if afterPayload.TokensBefore <= 0 || afterPayload.TokensAfter != 4242 || !afterPayload.Compacted {
		t.Fatalf("compact.after payload = %+v, want populated tokens and modified after_compact outcome", afterPayload)
	}
}

type countingAssembleContextManager struct {
	ContextManager
	calls int
}

func (m *countingAssembleContextManager) Assemble(
	ctx context.Context,
	req *AssembleRequest,
) (*AssembleResponse, error) {
	m.calls++
	return m.ContextManager.Assemble(ctx, req)
}

func TestAgentLoop_CompactionSkipsTokenAssemblyWithoutObservers(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, agent, cleanup := newHookTestLoop(t, provider)
	defer cleanup()

	counting := &countingAssembleContextManager{ContextManager: al.contextManager}
	al.contextManager = counting
	history := []providers.Message{
		{Role: "user", Content: "first question"},
		{Role: "assistant", Content: "first answer"},
		{Role: "user", Content: "second question"},
		{Role: "assistant", Content: "second answer"},
	}
	if err := agent.Sessions.SetHistory(context.Background(), "session-no-observer", history); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	if err := al.contextManager.Compact(context.Background(), &CompactRequest{
		SessionKey: "session-no-observer",
		Reason:     ContextCompressReasonManual,
		Force:      true,
	}); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if counting.calls != 0 {
		t.Fatalf("token assembly calls without compact observers = %d, want 0", counting.calls)
	}
}

func TestAgentLoop_BeforeCompactHookCanBlockCompaction(t *testing.T) {
	provider := &llmHookTestProvider{}
	al, agent, cleanup := newHookTestLoop(t, provider)
	defer cleanup()
	hook := &lifecycleTestHook{abortCompact: true}
	if err := al.MountHook(NamedHook("compact-abort", hook)); err != nil {
		t.Fatalf("MountHook: %v", err)
	}

	history := []providers.Message{
		{Role: "user", Content: "first question"},
		{Role: "assistant", Content: "first answer"},
	}
	if err := agent.Sessions.SetHistory(context.Background(), "session-compact-blocked", history); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	err := al.contextManager.Compact(context.Background(), &CompactRequest{
		SessionKey: "session-compact-blocked",
		Reason:     ContextCompressReasonManual,
		Force:      true,
	})
	if !errors.Is(err, ErrCompactionAborted) {
		t.Fatalf("Compact error = %v, want ErrCompactionAborted", err)
	}
	before := hook.compactRequests()
	after := hook.compactResponses()
	if len(before) != 1 || len(after) != 0 {
		t.Fatalf("compact hooks before=%d after=%d, want 1 and 0", len(before), len(after))
	}
	got, err := agent.Sessions.GetHistory(context.Background(), "session-compact-blocked")
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	if len(got) != len(history) {
		t.Fatalf("history changed after blocked compaction: %d -> %d", len(history), len(got))
	}
}

type compactPartialModifyHook struct {
	focus string
	got   *CompactHookRequest
}

func (h *compactPartialModifyHook) BeforeCompact(
	_ context.Context,
	req *CompactHookRequest,
) (*CompactHookRequest, HookDecision, error) {
	h.got = req.Clone()
	focus := h.focus
	return &CompactHookRequest{Instructions: &focus}, HookDecision{Action: HookActionModify}, nil
}

func (h *compactPartialModifyHook) AfterCompact(
	_ context.Context,
	_ *CompactHookResponse,
) (*commands.CompactOutcome, error) {
	return nil, nil
}

func TestCompactHookPartialModifyPreservesUnsetFields(t *testing.T) {
	hm := NewHookManager(nil)
	defer hm.Close()

	partial := &compactPartialModifyHook{focus: "hook focus"}
	observer := &lifecycleTestHook{}
	if err := hm.Mount(HookRegistration{
		Name: "partial", Priority: 1, Source: HookSourceInProcess, Hook: partial,
	}); err != nil {
		t.Fatalf("Mount partial: %v", err)
	}
	if err := hm.Mount(HookRegistration{
		Name: "observer", Priority: 2, Source: HookSourceInProcess, Hook: observer,
	}); err != nil {
		t.Fatalf("Mount observer: %v", err)
	}

	meta := HookMeta{AgentID: "agent-1", SessionKey: "session-1", TurnID: "turn-1"}
	original := &CompactRequest{
		SessionKey:         "session-1",
		Reason:             ContextCompressReasonManual,
		Budget:             120000,
		ActiveTurnMessages: 3,
		Protection: &ContextProtection{
			ProtectFirstN:   2,
			ProtectLastN:    1,
			TailTokenBudget: 2048,
		},
		Instructions: "original focus",
		Force:        true,
	}
	updated, decision := hm.BeforeCompact(context.Background(), original, meta)
	if decision.Action != HookActionContinue {
		t.Fatalf("decision = %+v, want continue", decision)
	}
	if partial.got == nil || partial.got.SessionKey != "session-1" ||
		partial.got.Reason != ContextCompressReasonManual {
		t.Fatalf("first hook request = %+v", partial.got)
	}
	if len(observer.beforeCompact) != 1 {
		t.Fatalf("observer saw %d requests, want 1", len(observer.beforeCompact))
	}
	seen := observer.beforeCompact[0]
	if seen.Instructions == nil || *seen.Instructions != "hook focus" {
		t.Fatalf("observer instructions = %v, want hook focus", seen.Instructions)
	}
	if seen.SessionKey != "session-1" || seen.Reason != ContextCompressReasonManual {
		t.Fatalf("observer metadata = %+v", seen)
	}
	if seen.Budget == nil || *seen.Budget != 120000 ||
		seen.ActiveTurnMessages == nil || *seen.ActiveTurnMessages != 3 ||
		seen.Protection == nil || seen.Protection.ProtectFirstN != 2 ||
		seen.Protection.TailTokenBudget != 2048 ||
		seen.Force == nil || !*seen.Force {
		t.Fatalf("observer request lost unset fields: %+v", seen)
	}

	if updated.Instructions != "hook focus" {
		t.Fatalf("applied instructions = %q", updated.Instructions)
	}
	if updated.Budget != 120000 || updated.ActiveTurnMessages != 3 || !updated.Force {
		t.Fatalf("applied request lost scalar fields: %+v", updated)
	}
	if updated.Protection == nil || updated.Protection.ProtectFirstN != 2 ||
		updated.Protection.TailTokenBudget != 2048 {
		t.Fatalf("applied request lost protection: %+v", updated.Protection)
	}
	directFocus := "direct focus"
	direct := *original
	applyCompactHookPatch(&direct, &CompactHookRequest{Instructions: &directFocus})
	if direct.Instructions != "direct focus" || direct.Budget != 120000 ||
		direct.ActiveTurnMessages != 3 || !direct.Force ||
		direct.Protection == nil || direct.Protection.TailTokenBudget != 2048 {
		t.Fatalf("direct partial apply lost fields: %+v", direct)
	}
}

func TestAgentLoop_ProcessLifecycleHooks(t *testing.T) {
	provider := &llmHookTestProvider{}
	callLog := filepath.Join(t.TempDir(), "calls.log")
	al := newConfiguredHookLoop(t, provider, config.HooksConfig{
		Enabled: true,
		Processes: map[string]config.ProcessHookConfig{
			"ipc-lifecycle": {
				Enabled: true,
				Command: processHookHelperCommand(),
				Env: map[string]string{
					"PICOCLAW_HOOK_HELPER":        "1",
					"PICOCLAW_HOOK_MODE":          "lifecycle",
					"PICOCLAW_HOOK_LIFECYCLE_LOG": callLog,
				},
				Intercept: []string{"session_start", "session_end", "before_compact", "after_compact"},
			},
		},
	})

	if _, err := al.ProcessDirect(context.Background(), "hello", "session-ipc"); err != nil {
		al.Close()
		t.Fatalf("ProcessDirect: %v", err)
	}
	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}
	if err := agent.Sessions.SetHistory(context.Background(), "session-ipc", []providers.Message{
		{Role: "user", Content: "first question"},
		{Role: "assistant", Content: "first answer"},
		{Role: "user", Content: "second question"},
		{Role: "assistant", Content: "second answer"},
	}); err != nil {
		t.Fatalf("SetHistory: %v", err)
	}
	if err := al.contextManager.Compact(context.Background(), &CompactRequest{
		SessionKey: "session-ipc",
		Reason:     ContextCompressReasonManual,
		Force:      true,
	}); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	data, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read call log: %v", err)
	}
	got := string(data)
	for _, method := range []string{"hook.session_start", "hook.before_compact", "hook.after_compact"} {
		if !strings.Contains(got, method) {
			t.Fatalf("call log missing %q:\n%s", method, got)
		}
	}
	if strings.Contains(got, "hook.session_end") {
		t.Fatalf("session_end fired before Close:\n%s", got)
	}

	// Closing emits session_end while the process hook is still alive.
	al.Close()
	data, err = os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read call log after Close: %v", err)
	}
	if !strings.Contains(string(data), "hook.session_end") {
		t.Fatalf("call log missing hook.session_end after Close:\n%s", data)
	}
}
