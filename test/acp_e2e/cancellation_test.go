//go:build acp

package acpe2e

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCancelActiveTurn(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		time.Sleep(10 * time.Second)
		return llmReply{Content: "too late", Finish: "stop"}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	start := time.Now()
	promptCh := client.asyncPrompt(sessionID, "slow prompt")
	deadline := time.Now().Add(10 * time.Second)
	for llm.calls.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the model was never called")
		}
		time.Sleep(20 * time.Millisecond)
	}
	client.notify("session/cancel", map[string]any{"sessionId": sessionID})

	select {
	case result := <-promptCh:
		if result.Err != nil {
			t.Fatalf("canceled prompt failed: %v", result.Err)
		}
		if reason := client.stopReason(t, result.Response); reason != stopReasonCancelled {
			t.Fatalf("stopReason = %q, want canceled", reason)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("canceled prompt did not return")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("cancellation took %s", elapsed)
	}

	// The session must accept a new turn and the canceled provider call must
	// not leak into it.
	assertNoError(t, client.prompt(sessionID, "after cancel"))
}

func TestCancelIdleSessionIsNoop(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	client.notify("session/cancel", map[string]any{"sessionId": sessionID})
	// Notifications have no response; the runtime must stay healthy.
	assertNoError(t, client.prompt(sessionID, "still works"))
}

func TestCancelUnknownSessionIsNoop(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	client.notify("session/cancel", map[string]any{"sessionId": "does-not-exist"})
	sessionID := client.newSession()
	assertNoError(t, client.prompt(sessionID, "still works"))
}

func TestCancelAfterCompletionIsNoop(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "quick"))
	client.notify("session/cancel", map[string]any{"sessionId": sessionID})
	client.notify("session/cancel", map[string]any{"sessionId": sessionID})

	assertNoError(t, client.prompt(sessionID, "next"))
}

func TestCancelWhileToolIsRunning(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		if strings.Contains(req.lastUserText(), "after tool cancel") {
			return llmReply{Content: "done", Finish: "stop"}
		}
		if req.toolRepliesSeen() {
			return llmReply{Content: "done", Finish: "stop"}
		}
		return llmReply{Finish: "tool_calls", ToolCalls: []toolCall{{
			ID: "call-sleep", Name: "exec", Arguments: map[string]any{"action": "run", "command": "sleep 30"},
		}}}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	start := time.Now()
	promptCh := client.asyncPrompt(sessionID, "run a long command")
	// Wait until the exec tool has been announced and started.
	deadline := time.Now().Add(10 * time.Second)
	for {
		running := false
		for _, update := range client.updates(sessionID) {
			if update["sessionUpdate"] == "tool_call" && update["toolCallId"] == "call-sleep" {
				running = true
			}
		}
		if running || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)

	client.notify("session/cancel", map[string]any{"sessionId": sessionID})
	select {
	case result := <-promptCh:
		if result.Err != nil {
			t.Fatalf("canceled tool turn failed: %v", result.Err)
		}
		if reason := client.stopReason(t, result.Response); reason != stopReasonCancelled {
			t.Fatalf("stopReason = %q, want canceled", reason)
		}
	case <-time.After(25 * time.Second):
		t.Fatal("cancel while a tool was running did not return")
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("cancellation of a running tool took %s", elapsed)
	}

	assertNoError(t, client.prompt(sessionID, "after tool cancel"))
}

func TestCancelDoesNotLeakOutputIntoNextTurn(t *testing.T) {
	var slow atomic.Bool
	slow.Store(true)
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		if slow.Load() {
			time.Sleep(5 * time.Second)
			return llmReply{Content: "late answer", Finish: "stop"}
		}
		return llmReply{Content: "fresh answer", Finish: "stop"}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	promptCh := client.asyncPrompt(sessionID, "slow")
	deadline := time.Now().Add(10 * time.Second)
	for llm.calls.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("model not called")
		}
		time.Sleep(20 * time.Millisecond)
	}
	client.notify("session/cancel", map[string]any{"sessionId": sessionID})
	select {
	case result := <-promptCh:
		if result.Err != nil {
			t.Fatalf("prompt failed: %v", result.Err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("prompt did not return")
	}

	slow.Store(false)
	before := client.notificationCount()
	assertNoError(t, client.prompt(sessionID, "fresh"))
	var text strings.Builder
	for _, note := range client.notificationsSince(before) {
		var payload struct {
			Update map[string]any `json:"update"`
		}
		if json.Unmarshal(note.Params, &payload) != nil {
			continue
		}
		if payload.Update["sessionUpdate"] == "agent_message_chunk" {
			text.WriteString(updateText(payload.Update))
		}
	}
	if strings.Contains(text.String(), "late answer") {
		t.Fatalf("canceled turn output leaked into the next turn: %q", text.String())
	}
	if !strings.Contains(text.String(), "fresh answer") {
		t.Fatalf("next turn answer missing: %q", text.String())
	}
}

// TestCancelImmediatelyAfterPrompt covers the window before the agent has
// registered the turn. The prompt must still resolve as canceled.
func TestCancelImmediatelyAfterPrompt(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		time.Sleep(2 * time.Second)
		return llmReply{Content: "late", Finish: "stop"}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	promptCh := client.asyncPrompt(sessionID, "cancel before start")
	client.notify("session/cancel", map[string]any{"sessionId": sessionID})
	select {
	case result := <-promptCh:
		if result.Err != nil {
			t.Fatalf("prompt failed: %v", result.Err)
		}
		if reason := client.stopReason(t, result.Response); reason != stopReasonCancelled {
			t.Fatalf("stopReason = %q, want canceled", reason)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("prompt did not return after an immediate cancel")
	}
	// A subsequent prompt must not be poisoned by the pending stop.
	llm2 := func(req llmRequest) llmReply { return llmReply{Content: "ok", Finish: "stop"} }
	_ = llm2
	assertNoError(t, client.prompt(sessionID, "after immediate cancel"))
}

func TestDoubleCancelWhileActive(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		time.Sleep(5 * time.Second)
		return llmReply{Content: "late", Finish: "stop"}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	promptCh := client.asyncPrompt(sessionID, "slow")
	deadline := time.Now().Add(10 * time.Second)
	for llm.calls.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("model not called")
		}
		time.Sleep(20 * time.Millisecond)
	}
	client.notify("session/cancel", map[string]any{"sessionId": sessionID})
	client.notify("session/cancel", map[string]any{"sessionId": sessionID})
	select {
	case result := <-promptCh:
		if result.Err != nil {
			t.Fatalf("prompt failed: %v", result.Err)
		}
		if reason := client.stopReason(t, result.Response); reason != stopReasonCancelled {
			t.Fatalf("stopReason = %q, want canceled", reason)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("prompt did not return after a double cancel")
	}
	assertNoError(t, client.prompt(sessionID, "after double cancel"))
}

// TestCancelResolvesPendingToolCall pins that a canceled turn does not leave
// the client with a tool call stuck in "pending": ACP clients keep the spinner
// until a tool_call_update settles it.
func TestCancelResolvesPendingToolCall(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		if strings.Contains(req.lastUserText(), "after cancel") {
			return llmReply{Content: "ok", Finish: "stop"}
		}
		if req.toolRepliesSeen() {
			return llmReply{Content: "done", Finish: "stop"}
		}
		return llmReply{Finish: "tool_calls", ToolCalls: []toolCall{{
			ID: "call-sleep", Name: "exec", Arguments: map[string]any{"action": "run", "command": "sleep 5"},
		}}}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	promptCh := client.asyncPrompt(sessionID, "run a long command")
	client.waitForUpdate(sessionID, "tool_call", 10*time.Second)
	time.Sleep(300 * time.Millisecond)
	client.notify("session/cancel", map[string]any{"sessionId": sessionID})
	select {
	case result := <-promptCh:
		if result.Err != nil {
			t.Fatalf("prompt failed: %v", result.Err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("prompt did not return")
	}
	time.Sleep(500 * time.Millisecond)

	settled := false
	for _, update := range client.updates(sessionID) {
		if update["sessionUpdate"] != "tool_call_update" || update["toolCallId"] != "call-sleep" {
			continue
		}
		switch update["status"] {
		case "completed", "failed":
			settled = true
		}
	}
	if !settled {
		t.Fatalf("canceled tool call is still pending in the client: %s",
			mustJSON(t, client.updates(sessionID)))
	}
}
