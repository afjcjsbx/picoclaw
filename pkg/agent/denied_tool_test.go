package agent

import (
	"context"
	"fmt"
	"testing"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/providers"
)

// deniedToolProvider keeps asking for the same tool so the denial counter,
// not the model, has to end the turn.
type deniedToolProvider struct{ calls int }

func (p *deniedToolProvider) Chat(
	_ context.Context,
	_ []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	p.calls++
	return &providers.LLMResponse{
		ToolCalls: []providers.ToolCall{{
			ID:        fmt.Sprintf("call-%d", p.calls),
			Name:      "echo_text",
			Arguments: map[string]any{"text": fmt.Sprintf("attempt-%d", p.calls)},
		}},
		FinishReason: "tool_calls",
	}, nil
}

func (p *deniedToolProvider) GetDefaultModel() string { return "denied-tool-provider" }

func TestAgentLoop_DeniedToolStopsOnSecondDenial(t *testing.T) {
	provider := &deniedToolProvider{}
	al, agent, cleanup := newHookTestLoop(t, provider)
	defer cleanup()
	agent.LoopDetection = config.LoopDetectionConfig{Enabled: true}

	al.RegisterTool(&echoTextTool{})
	if err := al.MountHook(NamedHook("deny-approval", &denyApprovalHook{})); err != nil {
		t.Fatalf("MountHook failed: %v", err)
	}

	resp, err := al.runAgentLoop(context.Background(), agent, processOptions{
		Dispatch:        DispatchRequest{SessionKey: "session-1", UserMessage: "run tool"},
		DefaultResponse: defaultResponse,
		EnableSummary:   false,
		SendResponse:    false,
	})
	if err != nil {
		t.Fatalf("runAgentLoop failed: %v", err)
	}
	if resp != deniedToolResponse {
		t.Fatalf("response = %q, want %q", resp, deniedToolResponse)
	}
	if provider.calls != deniedToolCriticalThreshold {
		t.Fatalf("provider calls = %d, want %d", provider.calls, deniedToolCriticalThreshold)
	}
}
