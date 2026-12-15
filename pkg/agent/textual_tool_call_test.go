package agent

import (
	"context"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func TestLooksLikeTextToolCall(t *testing.T) {
	defs := []providers.ToolDefinition{{
		Type:     "function",
		Function: providers.ToolFunctionDefinition{Name: "exec"},
	}}
	tests := []struct {
		name    string
		content string
		defs    []providers.ToolDefinition
		want    bool
	}{
		{"plain answer", "All done, the file is updated.", defs, false},
		{"empty", "  ", defs, false},
		{"tag wrapper", `<tool_call>{"name": "exec", "arguments": {"command": "ls"}}</tool_call>`, defs, true},
		{"truncated before closing tag", `<tool_call>{"name": "exec", "arguments": {"comm`, defs, true},
		{"wrapper object", `{"tool_calls":[{"id":"1"}]}`, defs, true},
		{
			"bare json known tool",
			"```json\n{\n  \"name\": \"exec\",\n  \"arguments\": {\"command\": \"ls\"}\n}\n```",
			defs,
			true,
		},
		{"parameters spelling", `{"name":"exec","parameters":{"command":"ls"}}`, defs, true},
		{"multiple calls", `{"name":"exec","arguments":{}} {"name":"exec","arguments":{}}`, defs, true},
		{"unknown tool name", `{"name":"other","arguments":{}}`, defs, false},
		{"known name without arguments", `the "name": "exec" field is a string`, defs, false},
		{"no tools offered", `<tool_call>{"name":"exec"}</tool_call>`, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := looksLikeTextToolCall(tt.content, tt.defs); got != tt.want {
				t.Fatalf("looksLikeTextToolCall(%q) = %v, want %v", tt.content, got, tt.want)
			}
		})
	}
}

func TestPipeline_CallLLM_CorrectsTextToolCall(t *testing.T) {
	textCall := `<tool_call>{"name": "echo_text", "arguments": {"text": "hi"`
	provider := &sequenceLLMProvider{responses: []providers.LLMResponse{
		{Content: textCall, FinishReason: "stop"},
		{Content: "second reply is plain text", FinishReason: "stop"},
		{Content: "third reply is plain text", FinishReason: "stop"},
	}}
	pipeline, ts, cleanup := newSemanticRetryPipeline(t, provider, 0)
	defer cleanup()

	ts.agent.Tools.Register(&echoTextTool{})
	exec, err := pipeline.SetupTurn(context.Background(), ts)
	if err != nil {
		t.Fatalf("SetupTurn failed: %v", err)
	}
	before := len(exec.messages)

	ctrl, err := pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 1)
	if err != nil {
		t.Fatalf("CallLLM failed: %v", err)
	}
	if ctrl != ControlContinue {
		t.Fatalf("first reply: ctrl = %v, want ControlContinue", ctrl)
	}
	if got := len(exec.messages) - before; got != 2 {
		t.Fatalf("appended %d messages, want 2 (bad reply + correction)", got)
	}
	last := exec.messages[len(exec.messages)-1]
	if last.Role != "system" || last.Content != textToolCallCorrection {
		t.Fatalf("last message = %+v, want the correction", last)
	}
	if len(exec.loopWarnings) != 2 {
		t.Fatalf("loopWarnings = %d, want 2 so compaction keeps the pair", len(exec.loopWarnings))
	}

	// The model repeats the mistake: the retry budget is spent, so the text
	// is delivered instead of looping.
	provider.responses[1].Content = textCall
	ctrl, err = pipeline.CallLLM(context.Background(), context.Background(), ts, exec, 2)
	if err != nil {
		t.Fatalf("CallLLM failed: %v", err)
	}
	if ctrl != ControlBreak {
		t.Fatalf("second reply: ctrl = %v, want ControlBreak", ctrl)
	}
	if exec.finalContent != textCall {
		t.Fatalf("finalContent = %q, want the text delivered", exec.finalContent)
	}
	if got := provider.callCount(); got != 2 {
		t.Fatalf("callCount = %d, want 2", got)
	}
}
