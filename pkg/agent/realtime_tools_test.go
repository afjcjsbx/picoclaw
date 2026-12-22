package agent

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type realtimeEchoTool struct {
	calls atomic.Int32
}

func (t *realtimeEchoTool) Name() string        { return "echo_realtime" }
func (t *realtimeEchoTool) Description() string { return "Echo text back" }
func (t *realtimeEchoTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"text": map[string]any{"type": "string"},
		},
	}
}

func (t *realtimeEchoTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	t.calls.Add(1)
	text, _ := args["text"].(string)
	return toolshared.NewToolResult("echo:" + text)
}

type denyRealtimeToolHook struct{}

func (denyRealtimeToolHook) BeforeTool(
	_ context.Context,
	call *ToolCallHookRequest,
) (*ToolCallHookRequest, HookDecision, error) {
	return call, HookDecision{Action: HookActionDenyTool, Reason: "blocked by test"}, nil
}

func (denyRealtimeToolHook) AfterTool(
	_ context.Context,
	result *ToolResultHookResponse,
) (*ToolResultHookResponse, HookDecision, error) {
	return result, HookDecision{Action: HookActionContinue}, nil
}

func newRealtimeTestAgentLoop(t *testing.T) (*AgentLoop, func()) {
	t.Helper()
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled // only the agent loop and cleanup are needed
	return al, cleanup
}

func TestRealtimeToolDefinitionsAndExecution(t *testing.T) {
	al, cleanup := newRealtimeTestAgentLoop(t)
	defer cleanup()

	tool := &realtimeEchoTool{}
	al.RegisterTool(tool)

	defs := al.RealtimeToolDefinitions("")
	found := false
	for _, def := range defs {
		if def.Function.Name == "echo_realtime" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("RealtimeToolDefinitions() missing echo_realtime")
	}

	result := al.ExecuteRealtimeTool(
		context.Background(),
		"",
		"voice_realtime",
		"voice:session-1",
		"",
		"echo_realtime",
		map[string]any{"text": "hi"},
	)
	if result == nil || result.IsError {
		t.Fatalf("ExecuteRealtimeTool() = %+v", result)
	}
	if result.ForLLM != "echo:hi" {
		t.Fatalf("ForLLM = %q, want echo:hi", result.ForLLM)
	}
	if got := tool.calls.Load(); got != 1 {
		t.Fatalf("tool calls = %d, want 1", got)
	}
}

func TestRealtimeToolExecutionHonorsBeforeToolHook(t *testing.T) {
	al, cleanup := newRealtimeTestAgentLoop(t)
	defer cleanup()

	tool := &realtimeEchoTool{}
	al.RegisterTool(tool)
	if err := al.MountHook(NamedHook("deny-realtime", denyRealtimeToolHook{})); err != nil {
		t.Fatalf("MountHook() error = %v", err)
	}

	result := al.ExecuteRealtimeTool(
		context.Background(),
		"",
		"voice_realtime",
		"voice:session-1",
		"",
		"echo_realtime",
		map[string]any{"text": "hi"},
	)
	if result == nil || !result.IsError {
		t.Fatalf("ExecuteRealtimeTool() = %+v, want error result", result)
	}
	if !strings.Contains(result.ForLLM, "blocked by test") {
		t.Fatalf("ForLLM = %q, want denial reason", result.ForLLM)
	}
	if got := tool.calls.Load(); got != 0 {
		t.Fatalf("tool calls = %d, want 0", got)
	}
}
