package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

type lifecycleTestHook struct {
	mu sync.Mutex

	starts        []*SessionHookRequest
	ends          []*SessionHookRequest
	beforeCompact []*CompactHookRequest
	afterCompact  []*CompactHookResponse

	abortStart   bool
	abortCompact bool
	focus        string
}

func (h *lifecycleTestHook) SessionStart(
	_ context.Context,
	req *SessionHookRequest,
) (*SessionHookRequest, HookDecision, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.starts = append(h.starts, req.Clone())
	decision := HookDecision{Action: HookActionContinue}
	if h.abortStart {
		decision = HookDecision{Action: HookActionAbortTurn, Reason: "start blocked"}
	}
	return req, decision, nil
}

func (h *lifecycleTestHook) SessionEnd(
	_ context.Context,
	req *SessionHookRequest,
) (*SessionHookRequest, HookDecision, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ends = append(h.ends, req.Clone())
	return req, HookDecision{Action: HookActionContinue}, nil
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
		next.Instructions = h.focus
		return next, HookDecision{Action: HookActionModify}, nil
	}
	return req, decision, nil
}

func (h *lifecycleTestHook) AfterCompact(
	_ context.Context,
	resp *CompactHookResponse,
) (*CompactHookResponse, HookDecision, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.afterCompact = append(h.afterCompact, resp.Clone())
	return resp, HookDecision{Action: HookActionContinue}, nil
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
	if outcome.TokensBefore != after[0].Outcome.TokensBefore ||
		outcome.TokensAfter != after[0].Outcome.TokensAfter {
		t.Fatalf("caller outcome = %+v, hook outcome = %+v", outcome, after[0].Outcome)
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
	if afterPayload.TokensBefore <= 0 || afterPayload.TokensAfter <= 0 || !afterPayload.Compacted {
		t.Fatalf("compact.after payload = %+v, want populated tokens and compacted", afterPayload)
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
