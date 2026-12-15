package tools

import (
	"context"
	"strings"
	"testing"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type exactNameRegistryTool struct {
	mockRegistryTool
	allowExactName bool
	calls          int
}

func (t *exactNameRegistryTool) AllowExactNameExecution() bool {
	return t.allowExactName
}

func (t *exactNameRegistryTool) Execute(context.Context, map[string]any) *toolshared.ToolResult {
	t.calls++
	return t.result
}

func newExactNameRegistryTool(name string, allowExactName bool) *exactNameRegistryTool {
	return &exactNameRegistryTool{
		mockRegistryTool: *newMockTool(name, "exact-name test tool"),
		allowExactName:   allowExactName,
	}
}

func assertToolHiddenFromProvider(t *testing.T, r *ToolRegistry, name string) {
	t.Helper()
	if _, ok := r.Get(name); ok {
		t.Fatalf("Get(%q) succeeded for a hidden tool", name)
	}
	for _, def := range r.ToProviderDefs() {
		if def.Function.Name == name {
			t.Fatalf("provider definitions still expose hidden tool %q", name)
		}
	}
}

func TestToolRegistryExecuteAuthorizedWithContextExactName(t *testing.T) {
	r := NewToolRegistry()
	tool := newExactNameRegistryTool("mcp_sharp_tv_tv_wake", true)
	tool.params = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"input": map[string]any{"type": "string"},
		},
		"required": []string{"input"},
	}
	r.RegisterHidden(tool)

	assertToolHiddenFromProvider(t, r, tool.Name())
	if !r.HasRegistered(tool.Name()) {
		t.Fatal("expected deferred tool to be registered")
	}

	legacy := r.ExecuteWithContext(
		context.Background(),
		tool.Name(),
		map[string]any{"input": "hdmi1"},
		"",
		"",
		nil,
	)
	if !legacy.IsError || !strings.Contains(legacy.ForLLM, "not found") {
		t.Fatalf("legacy execution result = %+v, want tool not found", legacy)
	}
	if tool.calls != 0 {
		t.Fatalf("legacy execution called hidden tool %d times", tool.calls)
	}

	result := r.ExecuteAuthorizedWithContext(
		context.Background(),
		tool.Name(),
		map[string]any{"input": "hdmi1"},
		"",
		"",
		nil,
	)
	if result.IsError || result.ForLLM != "ok" {
		t.Fatalf("authorized exact-name execution result = %+v, want success", result)
	}
	if tool.calls != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.calls)
	}
	assertToolHiddenFromProvider(t, r, tool.Name())

	r.mu.RLock()
	ttl := r.tools[tool.Name()].TTL
	r.mu.RUnlock()
	if ttl != 0 {
		t.Fatalf("TTL after exact-name execution = %d, want 0", ttl)
	}

	for _, name := range []string{"mcp_sharp_tv_tv_wak", strings.ToUpper(tool.Name())} {
		miss := r.ExecuteAuthorizedWithContext(
			context.Background(),
			name,
			map[string]any{"input": "hdmi1"},
			"",
			"",
			nil,
		)
		if !miss.IsError || !strings.Contains(miss.ForLLM, "not found") {
			t.Fatalf("execution of %q result = %+v, want tool not found", name, miss)
		}
	}
	if tool.calls != 1 {
		t.Fatalf("misspelled names called tool %d times, want 1 total", tool.calls)
	}

	invalid := r.ExecuteAuthorizedWithContext(
		context.Background(),
		tool.Name(),
		map[string]any{"input": 42},
		"",
		"",
		nil,
	)
	if !invalid.IsError || !strings.Contains(invalid.ForLLM, "invalid arguments") {
		t.Fatalf("invalid argument result = %+v, want validation error", invalid)
	}
	if tool.calls != 1 {
		t.Fatalf("invalid arguments called tool %d times, want 1 total", tool.calls)
	}
}

func TestToolRegistryExecuteAuthorizedWithContextAfterTTLExpiry(t *testing.T) {
	r := NewToolRegistry()
	tool := newExactNameRegistryTool("mcp_expired_probe", true)
	r.RegisterHidden(tool)
	r.PromoteTools([]string{tool.Name()}, 1)
	r.TickTTL()

	assertToolHiddenFromProvider(t, r, tool.Name())
	result := r.ExecuteAuthorizedWithContext(context.Background(), tool.Name(), nil, "", "", nil)
	if result.IsError {
		t.Fatalf("exact-name execution after TTL expiry failed: %s", result.ForLLM)
	}
	if tool.calls != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.calls)
	}
	assertToolHiddenFromProvider(t, r, tool.Name())
}

func TestToolRegistryExecuteAuthorizedWithContextRequiresOptIn(t *testing.T) {
	tests := []struct {
		name string
		tool toolshared.Tool
	}{
		{name: "unmarked hidden tool", tool: newMockTool("hidden_plugin", "hidden plugin tool")},
		{name: "explicit opt-out", tool: newExactNameRegistryTool("hidden_opt_out", false)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewToolRegistry()
			r.RegisterHidden(tt.tool)
			result := r.ExecuteAuthorizedWithContext(context.Background(), tt.tool.Name(), nil, "", "", nil)
			if !result.IsError || !strings.Contains(result.ForLLM, "not found") {
				t.Fatalf("execution result = %+v, want tool not found", result)
			}
		})
	}
}

func TestToolRegistryExecuteAuthorizedWithContextEnforcesAllowlist(t *testing.T) {
	r := NewToolRegistry()
	allowed := newExactNameRegistryTool("mcp_allowed_probe", true)
	blocked := newExactNameRegistryTool("mcp_blocked_probe", true)
	r.SetAllowlist([]string{allowed.Name()})
	r.RegisterHidden(allowed)
	r.RegisterHidden(blocked)

	if !r.HasRegistered(allowed.Name()) {
		t.Fatal("expected allowed tool to be registered")
	}
	if r.HasRegistered(blocked.Name()) {
		t.Fatal("expected blocked tool not to be registered")
	}

	result := r.ExecuteAuthorizedWithContext(context.Background(), allowed.Name(), nil, "", "", nil)
	if result.IsError {
		t.Fatalf("allowed exact-name execution failed: %s", result.ForLLM)
	}
	if allowed.calls != 1 {
		t.Fatalf("allowed tool calls = %d, want 1", allowed.calls)
	}

	blockedResult := r.ExecuteAuthorizedWithContext(context.Background(), blocked.Name(), nil, "", "", nil)
	if !blockedResult.IsError || !strings.Contains(blockedResult.ForLLM, "not found") {
		t.Fatalf("blocked execution result = %+v, want tool not found", blockedResult)
	}
	if blocked.calls != 0 {
		t.Fatalf("blocked tool calls = %d, want 0", blocked.calls)
	}

	// Recheck the current allowlist at execution time as well as registration.
	r.SetAllowlist([]string{"another_tool"})
	revoked := r.ExecuteAuthorizedWithContext(context.Background(), allowed.Name(), nil, "", "", nil)
	if !revoked.IsError || !strings.Contains(revoked.ForLLM, "not found") {
		t.Fatalf("revoked execution result = %+v, want tool not found", revoked)
	}
	if allowed.calls != 1 {
		t.Fatalf("revoked tool calls = %d, want 1 total", allowed.calls)
	}
}
