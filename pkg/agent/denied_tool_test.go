package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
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

func TestDeniedToolNoticeNamesTheUnblock(t *testing.T) {
	notice := deniedToolNotice("exec", approvalDeniedHint)
	for _, want := range []string{
		"`exec`",
		"will not succeed if retried",
		"Do not call",
		"Finish the remaining authorized work",
		approvalDeniedHint,
	} {
		if !strings.Contains(notice, want) {
			t.Fatalf("notice missing %q: %q", want, notice)
		}
	}

	if noHint := deniedToolNotice("exec", ""); strings.Contains(noHint, "unblock it:") {
		t.Fatalf("notice without a hint kept the colon: %q", noHint)
	}
}

func TestDeniedToolStopMessageNamesBlockerAndUnblock(t *testing.T) {
	msg := deniedToolStopMessage(
		"exec",
		2,
		"Tool execution denied by approval hook: blocked",
		approvalDeniedHint,
	)
	for _, want := range []string{
		"`exec`",
		"denied 2 times",
		"Last denial: Tool execution denied by approval hook: blocked.",
		"To unblock it: " + approvalDeniedHint,
		"completed before the denial",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("stop message missing %q: %q", want, msg)
		}
	}

	// A reason that already ends in a period must not gain a second one.
	terminated := deniedToolStopMessage("exec", 2, "not allowed by the active turn profile.", "")
	if strings.Contains(terminated, "profile..") {
		t.Fatalf("stop message doubled the period: %q", terminated)
	}
}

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
	want := deniedToolStopMessage(
		"echo_text",
		deniedToolCriticalThreshold,
		"Tool execution denied by approval hook: blocked",
		approvalDeniedHint,
	)
	if resp != want {
		t.Fatalf("response = %q, want %q", resp, want)
	}
	if provider.calls != deniedToolCriticalThreshold {
		t.Fatalf("provider calls = %d, want %d", provider.calls, deniedToolCriticalThreshold)
	}
}
