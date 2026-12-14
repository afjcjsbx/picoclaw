//go:build acp

package acpe2e

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPromptTextAndUsage(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		return llmReply{Content: "reply: " + req.lastUserText(), Finish: "stop"}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase(), Context: 131072}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	resp := client.prompt(sessionID, "hello world")
	if reason := client.stopReason(t, resp); reason != "end_turn" {
		t.Fatalf("stopReason = %q, want end_turn", reason)
	}

	chunks := client.updatesOfKind(sessionID, "agent_message_chunk")
	if len(chunks) == 0 {
		t.Fatal("no agent_message_chunk")
	}
	var text strings.Builder
	for _, chunk := range chunks {
		text.WriteString(updateText(chunk))
	}
	if text.String() != "reply: hello world" {
		t.Fatalf("streamed text = %q, want the model answer", text.String())
	}

	usageUpdates := client.updatesOfKind(sessionID, "usage_update")
	if len(usageUpdates) == 0 {
		t.Fatal("no usage_update")
	}
	used, _ := usageUpdates[0]["used"].(float64)
	size, _ := usageUpdates[0]["size"].(float64)
	if size <= 0 {
		t.Fatalf("usage size = %v, want the context window", size)
	}
	if used < 0 || used > size {
		t.Fatalf("usage used = %v, must be within [0,%v]", used, size)
	}

	// The follow-up request must carry the user message.
	requests := llm.requestSnapshot()
	if len(requests) == 0 {
		t.Fatal("the model was never called")
	}
	if requests[len(requests)-1].lastUserText() != "hello world" {
		t.Fatalf("model last user message = %q", requests[len(requests)-1].lastUserText())
	}
}

func TestPromptContentBlocks(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	t.Run("multiple text blocks", func(t *testing.T) {
		resp := client.request("session/prompt", map[string]any{
			"sessionId": sessionID,
			"prompt": []any{
				map[string]any{"type": "text", "text": "first"},
				map[string]any{"type": "text", "text": "second"},
			},
		})
		if reason := client.stopReason(t, resp); reason != "end_turn" {
			t.Fatalf("stopReason = %q", reason)
		}
		requests := llm.requestSnapshot()
		if !strings.Contains(requests[len(requests)-1].lastUserText(), "first\n\nsecond") {
			t.Fatalf("blocks were not joined: %q", requests[len(requests)-1].lastUserText())
		}
	})

	t.Run("embedded resource text", func(t *testing.T) {
		resp := client.request("session/prompt", map[string]any{
			"sessionId": sessionID,
			"prompt": []any{map[string]any{
				"type":     "resource",
				"resource": map[string]any{"uri": "file:///tmp/note.txt", "text": "resource body"},
			}},
		})
		if reason := client.stopReason(t, resp); reason != "end_turn" {
			t.Fatalf("stopReason = %q", reason)
		}
		requests := llm.requestSnapshot()
		if !strings.Contains(requests[len(requests)-1].lastUserText(), "resource body") {
			t.Fatalf("resource text was not included: %q", requests[len(requests)-1].lastUserText())
		}
	})

	t.Run("resource link", func(t *testing.T) {
		resp := client.request("session/prompt", map[string]any{
			"sessionId": sessionID,
			"prompt": []any{map[string]any{
				"type": "resource_link", "uri": "file:///tmp/note.txt", "name": "note.txt",
			}},
		})
		if reason := client.stopReason(t, resp); reason != "end_turn" {
			t.Fatalf("stopReason = %q", reason)
		}
		requests := llm.requestSnapshot()
		if !strings.Contains(requests[len(requests)-1].lastUserText(), "note.txt: file:///tmp/note.txt") {
			t.Fatalf("resource link was not rendered: %q", requests[len(requests)-1].lastUserText())
		}
	})

	rejections := []struct {
		name  string
		block map[string]any
	}{
		{"image", map[string]any{"type": "image", "data": "aGk=", "mimeType": "image/png"}},
		{"audio", map[string]any{"type": "audio", "data": "aGk=", "mimeType": "audio/wav"}},
		{
			"binary resource",
			map[string]any{"type": "resource", "resource": map[string]any{"uri": "file:///x", "blob": "aGk="}},
		},
		{"resource without content", map[string]any{"type": "resource"}},
		{"resource link without uri", map[string]any{"type": "resource_link"}},
		{"unknown block", map[string]any{"type": "hologram"}},
	}
	for _, tc := range rejections {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			resp := client.request("session/prompt", map[string]any{
				"sessionId": sessionID, "prompt": []any{tc.block},
			})
			assertErrorCode(t, resp, -32602)
		})
	}

	t.Run("unknown session", func(t *testing.T) {
		resp := client.request("session/prompt", map[string]any{
			"sessionId": "nope", "prompt": []any{map[string]any{"type": "text", "text": "x"}},
		})
		assertErrorCode(t, resp, -32002)
	})
}

// TestEmptyPromptIsAccepted documents that the runtime runs a turn for an empty
// prompt instead of rejecting it. Clients always send at least one block, so
// this is an edge case, but it consumes a model call.
func TestEmptyPromptIsAccepted(t *testing.T) {
	var calls atomic.Int64
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		calls.Add(1)
		return llmReply{Content: "ok", Finish: "stop"}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	resp := client.requestTimeout("session/prompt", map[string]any{
		"sessionId": sessionID, "prompt": []any{},
	}, 15*time.Second)
	if resp.Error != nil {
		t.Fatalf("empty prompt failed: %v", resp.Error)
	}
	if calls.Load() == 0 {
		t.Log("empty prompt returned without calling the model")
	}
}

func TestSlashCommandsCompleteTurns(t *testing.T) {
	llm := newFakeLLM(t, nil)
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	for _, command := range []string{"/help", "/show", "/context", "/usage", "/subagents", "/clear", "/stop"} {
		t.Run(command, func(t *testing.T) {
			before := client.notificationCount()
			resp := client.requestTimeout("session/prompt", map[string]any{
				"sessionId": sessionID,
				"prompt":    []any{map[string]any{"type": "text", "text": command}},
			}, 20*time.Second)
			if reason := client.stopReason(t, resp); reason != "end_turn" {
				t.Fatalf("stopReason = %q", reason)
			}
			found := false
			for _, note := range client.notificationsSince(before) {
				if note.Method != "session/update" {
					continue
				}
				var payload struct {
					Update map[string]any `json:"update"`
				}
				_ = json.Unmarshal(note.Params, &payload)
				if payload.Update["sessionUpdate"] == "agent_message_chunk" {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s produced no agent message", command)
			}
		})
	}

	// The session must still accept a normal prompt after the commands.
	resp := client.prompt(sessionID, "normal prompt")
	if reason := client.stopReason(t, resp); reason != "end_turn" {
		t.Fatalf("post-command prompt stopReason = %q", reason)
	}
}

func TestSecondPromptWhileActiveRejected(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		time.Sleep(2 * time.Second)
		return llmReply{Content: "slow answer", Finish: "stop"}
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
	time.Sleep(500 * time.Millisecond)
	resp := client.requestTimeout("session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": "second"}},
	}, 10*time.Second)
	if resp.Error == nil {
		t.Fatal("second prompt was accepted while a turn was active")
	}
	if resp.Error.Code != -32000 {
		t.Fatalf("second prompt error = %v, want -32000", resp.Error)
	}

	select {
	case result := <-promptCh:
		if result.Err != nil {
			t.Fatalf("first prompt failed: %v", result.Err)
		}
		if reason := client.stopReason(t, result.Response); reason != "end_turn" {
			t.Fatalf("first prompt stopReason = %q", reason)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("first prompt did not finish")
	}
}

func TestConcurrentSessions(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		time.Sleep(300 * time.Millisecond)
		return llmReply{Content: "session answer", Finish: "stop"}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	first := client.newSession()
	second := client.newSession()

	firstCh := client.asyncPrompt(first, "one")
	secondCh := client.asyncPrompt(second, "two")

	for name, ch := range map[string]<-chan promptResult{"first": firstCh, "second": secondCh} {
		select {
		case result := <-ch:
			if result.Err != nil {
				t.Fatalf("%s prompt failed: %v", name, result.Err)
			}
			if reason := client.stopReason(t, result.Response); reason != "end_turn" {
				t.Fatalf("%s stopReason = %q", name, reason)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s prompt did not finish", name)
		}
	}
}

func TestProviderFailureReturnsErrorAndSessionRecovers(t *testing.T) {
	var failing atomic.Bool
	failing.Store(true)
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		if failing.Load() {
			return llmReply{Status: 500}
		}
		return llmReply{Content: "recovered", Finish: "stop"}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	resp := client.requestTimeout("session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": "fail please"}},
	}, 30*time.Second)
	if resp.Error == nil {
		t.Fatalf("provider failure did not surface as a JSON-RPC error: %s", resp.Result)
	}
	if resp.Error.Code != -32000 {
		t.Errorf("provider failure code = %d, want -32000", resp.Error.Code)
	}
	if strings.Contains(strings.ToLower(resp.Error.Message), "fake failure") {
		t.Errorf("provider response leaked into the ACP error: %q", resp.Error.Message)
	}

	failing.Store(false)
	assertNoError(t, client.prompt(sessionID, "retry"))
	updates := client.updatesOfKind(sessionID, "agent_message_chunk")
	if len(updates) == 0 {
		t.Fatal("session did not recover after a provider failure")
	}
}

func TestReasoningIsStreamedAsThought(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		return llmReply{Content: "final answer", Reasoning: "internal reasoning", Finish: "stop"}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{},
	)
	client := startAgent(t, ws, agentOptions{})
	client.initialize()
	sessionID := client.newSession()

	assertNoError(t, client.prompt(sessionID, "think"))
	thoughts := client.updatesOfKind(sessionID, "agent_thought_chunk")
	if len(thoughts) == 0 {
		t.Fatal("reasoning was not emitted as agent_thought_chunk")
	}
	var thought strings.Builder
	for _, update := range thoughts {
		thought.WriteString(updateText(update))
	}
	if !strings.Contains(thought.String(), "internal reasoning") {
		t.Fatalf("thought text = %q", thought.String())
	}
}

// TestMaxToolIterationsStopReason pins the ACP stopReason for a turn that hits
// the agent's request limit. ACP defines max_turn_requests for this case.
func TestMaxToolIterationsStopReason(t *testing.T) {
	llm := newFakeLLM(t, func(req llmRequest) llmReply {
		return llmReply{Finish: "tool_calls", ToolCalls: []toolCall{{
			ID: "call-loop", Name: "read_file", Arguments: map[string]any{"path": "note.txt"},
		}}}
	})
	ws := newWorkspace(
		t,
		[]modelSpec{{Name: "fake", Model: "openai/fake-model", APIBase: llm.apiBase()}},
		agentOptions{MaxToolIters: 2},
	)
	writeFile(t, filepath.Join(ws.Dir, "note.txt"), "loop\n")
	client := startAgent(t, ws, agentOptions{MaxToolIters: 2})
	client.initialize()
	sessionID := client.newSession()

	resp := client.requestTimeout("session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": "loop forever"}},
	}, 60*time.Second)
	if resp.Error != nil {
		t.Fatalf("tool limit returned an error: %v", resp.Error)
	}
	if reason := client.stopReason(t, resp); reason != "max_turn_requests" {
		t.Fatalf("stopReason = %q, want max_turn_requests for the agent request limit", reason)
	}
}
