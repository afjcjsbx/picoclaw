package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestToolDescribeToolReturnsDeferredSchema(t *testing.T) {
	reg := NewToolRegistry()
	reg.RegisterHidden(&mockRegistryTool{
		name: "mcp_echo",
		desc: "Echo text",
		params: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text": map[string]any{"type": "string", "description": strings.Repeat("x", 300)},
			},
			"required": []string{"text"},
		},
		result: toolshared.NewToolResult("ok"),
	})
	reg.Register(&mockRegistryTool{
		name:   "core_tool",
		desc:   "direct",
		params: map[string]any{"type": "object"},
		result: toolshared.NewToolResult("core"),
	})

	res := NewToolDescribeTool(reg).Execute(context.Background(), map[string]any{
		"names": []any{" mcp_echo ", "core_tool", "missing", "mcp_echo"},
	})
	if res == nil || res.IsError {
		t.Fatalf("tool_describe result = %+v, want success", res)
	}
	if !res.NoSpill {
		t.Fatal("tool_describe must keep the schema inline")
	}

	var payload struct {
		Tools map[string]struct {
			Description string         `json:"description"`
			Parameters  map[string]any `json:"parameters"`
		} `json:"tools"`
		NotFound []string          `json:"not_found"`
		Errors   map[string]string `json:"errors"`
		Hint     string            `json:"hint"`
	}
	if err := json.Unmarshal([]byte(res.ForLLM), &payload); err != nil {
		t.Fatalf("tool_describe payload is not JSON: %v\n%s", err, res.ForLLM)
	}

	entry, ok := payload.Tools["mcp_echo"]
	if !ok {
		t.Fatalf("mcp_echo missing from tools: %s", res.ForLLM)
	}
	if entry.Description != "Echo text" {
		t.Fatalf("description = %q, want Echo text", entry.Description)
	}
	props, _ := entry.Parameters["properties"].(map[string]any)
	textProp, _ := props["text"].(map[string]any)
	if textProp == nil {
		t.Fatalf("schema lost the text property: %#v", entry.Parameters)
	}
	if _, ok := textProp["description"]; ok {
		t.Fatalf("compact schema kept a vendor description: %#v", textProp)
	}
	if len(payload.NotFound) != 1 || payload.NotFound[0] != "missing" {
		t.Fatalf("not_found = %v, want [missing]", payload.NotFound)
	}
	if !strings.Contains(payload.Errors["core_tool"], "directly listed") {
		t.Fatalf("core_tool error = %q", payload.Errors["core_tool"])
	}
	if payload.Hint == "" {
		t.Fatal("missing not_found hint")
	}
}

func TestToolDescribeToolAcceptsSingleName(t *testing.T) {
	reg := NewToolRegistry()
	reg.RegisterHidden(&mockRegistryTool{
		name:   "mcp_echo",
		desc:   "Echo text",
		params: map[string]any{"type": "object"},
		result: toolshared.NewToolResult("ok"),
	})
	reg.Register(NewToolDescribeTool(reg))

	res := reg.ExecuteWithContext(
		context.Background(),
		ToolDescribeName,
		map[string]any{"names": "mcp_echo"},
		"",
		"",
		nil,
	)
	if res == nil || res.IsError {
		t.Fatalf("tool_describe result = %+v, want success", res)
	}
	if !strings.Contains(res.ForLLM, "mcp_echo") {
		t.Fatalf("tool_describe payload = %q, want mcp_echo", res.ForLLM)
	}
}

func TestToolDescribeToolRejectsBadNames(t *testing.T) {
	tool := NewToolDescribeTool(NewToolRegistry())
	for _, args := range []map[string]any{
		{},
		{"names": nil},
		{"names": []any{}},
		{"names": 42},
		{"names": []any{"a", "b", "c", "d", "e", "f", "g", "h", "i"}},
	} {
		if res := tool.Execute(context.Background(), args); res == nil || !res.IsError {
			t.Fatalf("args %#v = %+v, want error", args, res)
		}
	}
}

func TestValidationErrorPointsAtDescribeOnlyForDeferredTools(t *testing.T) {
	params := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{"type": "string"},
		},
	}
	reg := NewToolRegistry()
	reg.Register(&mockRegistryTool{
		name: "core_tool", desc: "core", params: params, result: toolshared.NewToolResult("ok"),
	})
	reg.RegisterHidden(&mockRegistryTool{
		name: "mcp_hidden", desc: "hidden", params: params, result: toolshared.NewToolResult("ok"),
	})

	coreRes := reg.ExecuteWithContext(
		context.Background(), "core_tool", map[string]any{"limit": 1}, "", "", nil,
	)
	if coreRes == nil || !coreRes.IsError {
		t.Fatalf("core result = %+v, want validation error", coreRes)
	}
	if strings.Contains(coreRes.ForLLM, "tool_describe") {
		t.Fatalf("core validation error points at tool_describe: %q", coreRes.ForLLM)
	}
	if !strings.Contains(coreRes.ForLLM, "accepted: path") {
		t.Fatalf("core validation error omits accepted names: %q", coreRes.ForLLM)
	}

	hiddenRes := reg.ExecuteDeferredWithContext(
		context.Background(), "mcp_hidden", map[string]any{"limit": 1}, "", "", nil,
	)
	if hiddenRes == nil || !hiddenRes.IsError {
		t.Fatalf("hidden result = %+v, want validation error", hiddenRes)
	}
	if !strings.Contains(hiddenRes.ForLLM, "tool_describe") {
		t.Fatalf("deferred validation error omits tool_describe: %q", hiddenRes.ForLLM)
	}
}

func TestToolDescribeLargeSchemaIsExemptFromSpill(t *testing.T) {
	reg := NewToolRegistry()
	reg.SetWorkspace(t.TempDir())
	reg.SetMaxInlineResultRunes(512)

	props := map[string]any{}
	for i := 0; i < 200; i++ {
		props[fmt.Sprintf("field_%03d", i)] = map[string]any{
			"type":        "string",
			"description": strings.Repeat("x", 80),
		}
	}
	reg.RegisterHidden(&mockRegistryTool{
		name: "mcp_huge_schema",
		desc: "A deferred tool with a schema larger than the inline budget",
		params: map[string]any{
			"type":       "object",
			"properties": props,
			"required":   []string{"field_000"},
		},
		result: toolshared.NewToolResult("ok"),
	})
	reg.Register(NewToolDescribeTool(reg))

	res := reg.ExecuteWithContext(
		context.Background(),
		ToolDescribeName,
		map[string]any{"names": []any{"mcp_huge_schema"}},
		"",
		"",
		nil,
	)
	if res == nil || res.IsError {
		t.Fatalf("tool_describe result = %+v", res)
	}
	if res.LargeResultSpilled {
		t.Fatal("tool_describe discovery payload must not be spilled")
	}
	if !strings.Contains(res.ForLLM, "field_000") {
		t.Fatalf("tool_describe schema lost the required field inline: len=%d", len(res.ForLLM))
	}
	if len(res.ForLLM) > 8*1024 {
		t.Fatalf("tool_describe schema payload = %d bytes, want bounded", len(res.ForLLM))
	}
	if len(res.ArtifactTags) != 0 {
		t.Fatalf("tool_describe unexpectedly produced artifacts: %v", res.ArtifactTags)
	}
}
