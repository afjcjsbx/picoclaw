package tools

import (
	"context"
	"strings"
	"testing"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestResolveToolCallArgs(t *testing.T) {
	tests := []struct {
		name    string
		args    map[string]any
		want    string
		wantArg map[string]any
		wantErr string
	}{
		{
			name:    "object arguments",
			args:    map[string]any{"name": "mcp_echo", "arguments": map[string]any{"text": "hi"}},
			want:    "mcp_echo",
			wantArg: map[string]any{"text": "hi"},
		},
		{
			name:    "missing arguments",
			args:    map[string]any{"name": "mcp_echo"},
			want:    "mcp_echo",
			wantArg: map[string]any{},
		},
		{
			name:    "json string arguments",
			args:    map[string]any{"name": "mcp_echo", "arguments": `{"text":"hi"}`},
			want:    "mcp_echo",
			wantArg: map[string]any{"text": "hi"},
		},
		{
			name:    "blank json string arguments",
			args:    map[string]any{"name": "mcp_echo", "arguments": "  "},
			want:    "mcp_echo",
			wantArg: map[string]any{},
		},
		{
			name:    "invalid json string arguments",
			args:    map[string]any{"name": "mcp_echo", "arguments": `{bad`},
			wantErr: "not valid JSON",
		},
		{
			name:    "non-object arguments",
			args:    map[string]any{"name": "mcp_echo", "arguments": []any{"x"}},
			wantErr: "must be an object",
		},
		{
			name:    "missing name",
			args:    map[string]any{"arguments": map[string]any{}},
			wantErr: "non-empty 'name'",
		},
		{
			name:    "blank name",
			args:    map[string]any{"name": "   "},
			wantErr: "non-empty 'name'",
		},
		{
			name:    "cannot invoke bridge",
			args:    map[string]any{"name": ToolCallName},
			wantErr: "discovery bridge",
		},
		{
			name:    "cannot invoke search bridge",
			args:    map[string]any{"name": ToolSearchName},
			wantErr: "discovery bridge",
		},
		{
			name:    "cannot invoke describe bridge",
			args:    map[string]any{"name": ToolDescribeName},
			wantErr: "discovery bridge",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, gotArg, err := ResolveToolCallArgs(tc.args)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want contains %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("name = %q, want %q", got, tc.want)
			}
			if len(gotArg) != len(tc.wantArg) {
				t.Fatalf("args = %#v, want %#v", gotArg, tc.wantArg)
			}
			for key, want := range tc.wantArg {
				if gotArg[key] != want {
					t.Fatalf("args[%q] = %#v, want %#v", key, gotArg[key], want)
				}
			}
		})
	}
}

func TestToolCallToolExecutesDeferredTool(t *testing.T) {
	reg := NewToolRegistry()
	tool := &mockRegistryTool{
		name: "mcp_echo",
		desc: "echo",
		params: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text": map[string]any{"type": "string"},
			},
		},
		result: toolshared.NewToolResult("ok"),
	}
	reg.RegisterHidden(tool)

	res := NewToolCallTool(reg).Execute(context.Background(), map[string]any{
		"name":      "mcp_echo",
		"arguments": map[string]any{"text": "hi"},
	})
	if res == nil || res.IsError {
		t.Fatalf("tool_call result = %+v, want success", res)
	}
	if res.ForLLM != "ok" {
		t.Fatalf("tool_call result = %q, want ok", res.ForLLM)
	}
	if _, ok := reg.Get("mcp_echo"); ok {
		t.Fatal("tool_call must not promote the deferred tool")
	}
}

func TestToolCallToolRejectsCoreAndUnknownNames(t *testing.T) {
	reg := NewToolRegistry()
	reg.Register(&mockRegistryTool{
		name:   "core",
		desc:   "core",
		params: map[string]any{"type": "object"},
		result: toolshared.NewToolResult("core"),
	})

	for _, name := range []string{"core", "missing"} {
		t.Run(name, func(t *testing.T) {
			res := NewToolCallTool(reg).Execute(context.Background(), map[string]any{"name": name})
			if res == nil || !res.IsError {
				t.Fatalf("tool_call(%q) = %+v, want error", name, res)
			}
			if !strings.Contains(res.ForLLM, "not a registered deferred tool") {
				t.Fatalf("tool_call(%q) error = %q", name, res.ForLLM)
			}
		})
	}
}

func TestToolCallToolRejectsDiscoveryBridges(t *testing.T) {
	reg := NewToolRegistry()
	reg.RegisterHidden(&mockRegistryTool{
		name:   "mcp_echo",
		desc:   "echo",
		params: map[string]any{"type": "object"},
		result: toolshared.NewToolResult("ok"),
	})
	for _, name := range []string{ToolCallName, ToolSearchName, ToolDescribeName} {
		res := NewToolCallTool(reg).Execute(context.Background(), map[string]any{"name": name})
		if res == nil || !res.IsError || !strings.Contains(res.ForLLM, "discovery bridge") {
			t.Fatalf("tool_call(%q) = %+v, want discovery bridge rejection", name, res)
		}
	}
}

type parallelDeferredMock struct {
	mockRegistryTool
	safety toolshared.ParallelSafety
}

func (t *parallelDeferredMock) ParallelSafety(map[string]any) toolshared.ParallelSafety {
	return t.safety
}

func TestToolCallParallelSafetyDelegates(t *testing.T) {
	reg := NewToolRegistry()
	reg.RegisterHidden(&parallelDeferredMock{
		mockRegistryTool: mockRegistryTool{
			name:   "mcp_parallel",
			desc:   "parallel deferred tool",
			params: map[string]any{"type": "object"},
			result: toolshared.NewToolResult("ok"),
		},
		safety: toolshared.ParallelSafety{
			Safe:  true,
			Paths: []toolshared.PathAccess{{Path: "/tmp/a", Write: true}},
		},
	})
	bridge := NewToolCallTool(reg)

	safety := bridge.ParallelSafety(map[string]any{
		"name":      "mcp_parallel",
		"arguments": map[string]any{},
	})
	if !safety.Safe || len(safety.Paths) != 1 || safety.Paths[0].Path != "/tmp/a" {
		t.Fatalf("delegated safety = %#v, want underlying safe/path", safety)
	}
	if got := bridge.ParallelSafety(map[string]any{"name": "missing"}); got.Safe {
		t.Fatal("unknown deferred tool must be a barrier")
	}
}
