// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package agent

import (
	"context"
	"sync"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/providers/protocoltypes"
)

type captureToolCallProvider struct {
	mu        sync.Mutex
	responses []*providers.LLMResponse
	calls     int
	requests  [][]providers.Message
}

func (p *captureToolCallProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	opts map[string]any,
) (*providers.LLMResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, append([]providers.Message(nil), messages...))
	p.calls++
	if p.calls <= len(p.responses) {
		return p.responses[p.calls-1], nil
	}
	return &providers.LLMResponse{Content: "done"}, nil
}

func (p *captureToolCallProvider) GetDefaultModel() string {
	return "capture-tool-call-provider"
}

func TestAssistantToolCallsGetDeterministicIDsAndMatchingResults(t *testing.T) {
	const sessionKey = "session-tool-call-id"
	provider := &captureToolCallProvider{
		responses: []*providers.LLMResponse{
			{
				ToolCalls: []providers.ToolCall{
					{Name: "echo_text", Arguments: map[string]any{"text": "hi"}},
					{ID: "call_dup", Name: "echo_text", Arguments: map[string]any{"text": "a"}},
					{ID: "call_dup", Name: "echo_text", Arguments: map[string]any{"text": "b"}},
				},
			},
		},
	}
	al, agent, cleanup := newHookTestLoop(t, provider)
	t.Cleanup(cleanup)
	al.RegisterTool(&echoTextTool{})

	if _, err := al.runAgentLoop(context.Background(), agent, processOptions{
		Dispatch:        DispatchRequest{SessionKey: sessionKey, UserMessage: "run tools"},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	}); err != nil {
		t.Fatalf("runAgentLoop() error = %v", err)
	}

	wantFirst := protocoltypes.DeterministicCallID("echo_text", `{"text":"hi"}`, 0)
	wantIDs := []string{wantFirst, "call_dup", "call_dup_d1"}

	history, err := agent.Sessions.GetHistory(context.Background(), sessionKey)
	if err != nil {
		t.Fatalf("GetHistory() error = %v", err)
	}

	var assistant *providers.Message
	toolResults := make(map[string]bool)
	for i := range history {
		msg := &history[i]
		switch msg.Role {
		case "assistant":
			if len(msg.ToolCalls) > 0 {
				assistant = msg
			}
		case "tool":
			toolResults[msg.ToolCallID] = true
		}
	}
	if assistant == nil {
		t.Fatalf("assistant tool-call message missing from history: %+v", history)
	}
	if len(assistant.ToolCalls) != len(wantIDs) {
		t.Fatalf("assistant tool calls = %d, want %d", len(assistant.ToolCalls), len(wantIDs))
	}
	for i, want := range wantIDs {
		if got := assistant.ToolCalls[i].ID; got != want {
			t.Errorf("assistant.ToolCalls[%d].ID = %q, want %q", i, got, want)
		}
		if !toolResults[want] {
			t.Errorf("missing tool result for id %q (got results: %v)", want, toolResults)
		}
	}

	// The next LLM request replays the same ids, so provider history stays valid.
	if len(provider.requests) < 2 {
		t.Fatalf("provider requests = %d, want at least 2", len(provider.requests))
	}
	replayedIDs := make(map[string]bool)
	for _, msg := range provider.requests[1] {
		if msg.Role == "tool" {
			replayedIDs[msg.ToolCallID] = true
		}
	}
	for _, want := range wantIDs {
		if !replayedIDs[want] {
			t.Errorf("replayed request missing tool result for id %q", want)
		}
	}

	// History sanitization must keep the turn instead of dropping empty ids.
	sanitized := sanitizeHistoryForProvider(history)
	kept := false
	for _, msg := range sanitized {
		if msg.Role == "assistant" && len(msg.ToolCalls) == len(wantIDs) &&
			msg.ToolCalls[0].ID == wantFirst {
			kept = true
			break
		}
	}
	if !kept {
		t.Fatalf("sanitized history dropped the tool-call turn: %+v", sanitized)
	}
}
