package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/sipeed/picoclaw/pkg/providers"
	"github.com/sipeed/picoclaw/pkg/providers/protocoltypes"
)

func TestIsToolCallFinishReason(t *testing.T) {
	for _, reason := range []string{"tool_calls", "tool-call", "function_call", "tool_use", " TOOL_CALLS "} {
		if !isToolCallFinishReason(reason) {
			t.Fatalf("isToolCallFinishReason(%q) = false, want true", reason)
		}
	}
	for _, reason := range []string{"", "stop", "length", "truncated", "content_filter"} {
		if isToolCallFinishReason(reason) {
			t.Fatalf("isToolCallFinishReason(%q) = true, want false", reason)
		}
	}
}

func TestPipeline_CallLLM_ToolCallFinishWithoutCallsFailsLoud(t *testing.T) {
	provider := &sequenceProvider{
		responses: []*providers.LLMResponse{
			{
				Content:      "Running it now.",
				FinishReason: "tool_calls",
			},
		},
	}
	al, agent, cleanup := newTurnCoordTestLoop(t, provider)
	defer cleanup()

	pipeline := NewPipeline(al)
	ts := newTurnState(agent, makeTestProcessOpts("session-tool-markup"), turnEventScope{
		turnID:  "turn-tool-markup",
		context: newTurnContext(nil, nil, nil),
	})

	exec, err := pipeline.SetupTurn(context.Background(), ts)
	if err != nil {
		t.Fatalf("SetupTurn() error = %v", err)
	}

	_, err = pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 1)
	if !errors.Is(err, protocoltypes.ErrToolCallMarkup) {
		t.Fatalf("CallLLM() error = %v, want ErrToolCallMarkup", err)
	}
}
